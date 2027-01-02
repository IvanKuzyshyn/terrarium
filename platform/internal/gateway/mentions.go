package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"terrarium/internal/run"
	"terrarium/internal/store"
)

const (
	// checkEvery keeps the time short that GitHub's webhook has to wait, which is at most 10 seconds.
	checkEvery = 500 * time.Millisecond
	replyEvery = 5 * time.Second
	// Shorter than the minute after which a reply is tried again, so there are never two attempts at once.
	replyTimeout = 45 * time.Second
	// replyFor is how long after the end of its run a result is still posted.
	replyFor = 24 * time.Hour
)

// ServeMentions does what runs that are started on GitHub need from it, until ctx ends: it answers who can write to a
// repository, and posts the results. Both are asked for in the database, so there is no way to ask over the network.
func (g *Gateway) ServeMentions(ctx context.Context, st *store.Store) {
	g.init()
	for _, repo := range g.GitHubRepos {
		g.checkApp(ctx, repo)
	}
	var wg sync.WaitGroup
	every := func(interval time.Duration, what string, do func(context.Context, *store.Store) error) {
		wg.Go(func() {
			for ctx.Err() == nil {
				if err := do(ctx, st); err != nil && ctx.Err() == nil {
					slog.Error(what, "err", err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(interval):
				}
			}
		})
	}
	every(checkEvery, "answer permission checks", g.answerChecks)
	every(replyEvery, "post results", g.postReplies)
	wg.Wait()
}

// checkApp tells the operator at the start, and not with the first mention, what is wrong with the app.
func (g *Gateway) checkApp(ctx context.Context, repo string) {
	for _, permissions := range []map[string]string{forRuns, forMentions} {
		auth, err := g.app.auth(ctx, repo, permissions)
		if err != nil {
			slog.Error("GitHub App does not work", "repo", repo, "err", err)
			return
		}
		if auth.token == "" {
			slog.Info("GitHub App is not installed here, so runs use the GitHub token", "repo", repo)
			return
		}
	}
	slog.Info("GitHub App works", "repo", repo)
}

func (g *Gateway) answerChecks(ctx context.Context, st *store.Store) error {
	checks, err := st.PermissionChecks(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, c := range checks {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			can, err := g.canWrite(ctx, c)
			if err != nil {
				slog.Warn("permission check", "repo", c.Repo, "err", err)
			}
			if err := st.AnswerPermissionCheck(context.WithoutCancel(ctx), c.ID, can, err); err != nil {
				slog.Error("answer permission check", "err", err)
			}
		})
	}
	wg.Wait()
	return nil
}

func (g *Gateway) canWrite(ctx context.Context, c store.PermissionCheck) (bool, error) {
	auth, err := g.mentionAuth(ctx, c.Repo)
	if err != nil {
		return false, err
	}
	var answer struct {
		Permission string `json:"permission"`
		User       struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	path := "/repos/" + c.Repo + "/collaborators/" + url.PathEscape(c.Login) + "/permission"
	if _, err := g.getGitHub(ctx, githubReq{kind: githubOwn, upstream: g.githubURL(g.githubAPIBase, path, ""), auth: auth}, &answer); err != nil {
		return false, err
	}
	// Another id is somebody who took over a name that the sender has given up since.
	return (answer.Permission == "admin" || answer.Permission == "write") && answer.User.ID == c.UserID, nil
}

func (g *Gateway) mentionAuth(ctx context.Context, repo string) (githubAuth, error) {
	if !g.GitHubRepos.Allows(repo) {
		return githubAuth{}, fmt.Errorf("%s is not in TERRARIUM_GITHUB_REPOS", repo)
	}
	auth, err := g.app.auth(ctx, repo, forMentions)
	if err == nil && auth.token == "" {
		err = fmt.Errorf("the GitHub App is not installed on %s", repo)
	}
	return auth, err
}

func (g *Gateway) postReplies(ctx context.Context, st *store.Store) error {
	for {
		reply, err := st.ClaimReply(ctx)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		r, err := st.GetRun(ctx, reply.RunID)
		if err != nil {
			return err
		}
		err = g.postReply(ctx, r, reply)
		where := fmt.Sprintf("%s#%d", r.Spec.Repo, reply.Issue)
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			slog.Info("result posted", "run", r.ID, "on", where, "attempt", reply.Attempt)
			err = st.SettleReply(ctx, reply, true, "The result was posted as a comment on "+where+".")
		case time.Since(*r.EndedAt) > replyFor:
			slog.Error("result not posted", "run", r.ID, "on", where, "attempt", reply.Attempt, "err", err)
			err = st.SettleReply(ctx, reply, false, "The result was not posted on "+where+", and there will be no more attempts: "+err.Error())
		default:
			slog.Warn("result not posted yet", "run", r.ID, "on", where, "attempt", reply.Attempt, "err", err)
			if reply.Attempt > 1 {
				continue
			}
			err = st.AppendRunEvent(ctx, r.ID, store.EventSystem, map[string]string{
				"message": "The result was not posted on " + where + " yet, and will be tried again: " + err.Error()})
		}
		if err != nil {
			return err
		}
	}
}

// postReply makes sure that the run's result is on GitHub. GitHub has no idempotency keys, so after an attempt that may
// have succeeded it looks for the comment first.
func (g *Gateway) postReply(ctx context.Context, r store.Run, reply store.Reply) error {
	ctx, cancel := context.WithTimeout(ctx, replyTimeout)
	defer cancel()
	auth, err := g.mentionAuth(ctx, r.Spec.Repo)
	if err != nil {
		return err
	}
	comments := func(query string) githubReq {
		path := fmt.Sprintf("/repos/%s/issues/%d/comments", r.Spec.Repo, reply.Issue)
		return githubReq{kind: githubOwn, upstream: g.githubURL(g.githubAPIBase, path, query), auth: auth}
	}
	if reply.Attempt > 1 {
		// Some minutes earlier, in case the clocks differ.
		since := r.EndedAt.Add(-5 * time.Minute).UTC().Format(time.RFC3339)
		const perPage = 100
		for page, full := 1, true; full; page++ {
			var found []struct {
				Body string `json:"body"`
				User struct {
					Login string `json:"login"`
				} `json:"user"`
			}
			if _, err := g.getGitHub(ctx, comments(fmt.Sprintf("per_page=%d&page=%d&since=%s", perPage, page, since)), &found); err != nil {
				return err
			}
			for _, c := range found {
				// Others can write the same marker, to keep the result away.
				if strings.EqualFold(c.User.Login, auth.from.slug+"[bot]") && strings.Contains(c.Body, replyMarker(r)) {
					return nil
				}
			}
			full = len(found) == perPage
		}
	}
	status, err := g.postGitHub(ctx, comments(""), map[string]string{"body": replyBody(r)}, &struct{}{})
	if status == http.StatusCreated {
		return nil
	}
	return err
}

func replyMarker(r store.Run) string { return "<!-- terrarium run " + r.ID.String() + " -->" }

// maxReply is a bit less than the 65,536 characters that GitHub takes.
const maxReply = 60_000

// replyBody is the comment about an ended run. Everyone who can read the repository can read it, so it has nothing but
// what the agent meant as its result. That is untrusted, and is shown as the text it is: in a code block, GitHub makes
// no mentions, links, images or markup, and closes no issues.
func replyBody(r store.Run) string {
	title := map[string]string{
		run.StatusSucceeded: "The run succeeded.", run.StatusFailed: "The run failed.", run.StatusCancelled: "The run was cancelled.",
		run.StatusNeedsInput: "The run needs input. Answer in a new comment that begins with the mention and has all that is needed, because it starts a new run.",
	}[r.Status]
	var b strings.Builder
	b.WriteString(title)
	if r.Result == nil {
		// Not r.Error, which can have details of the deployment.
		b.WriteString(" It has no result. Its page in Terrarium says why.\n")
	} else {
		if pr := r.Result.PullRequest; pr != nil && pr.CheckedCommit != "" {
			fmt.Fprintf(&b, " Draft pull request: #%d", pr.Number)
		}
		b.WriteString("\n\n")
		writeText(&b, strings.TrimSpace(r.Result.Summary+"\n\n"+r.Result.Answer+r.Result.Report))
	}
	fmt.Fprintf(&b, "\nTerrarium run `%s`\n\n%s", r.ID, replyMarker(r))
	return b.String()
}

// writeText adds text from the agent as a code block, as far as there is space.
func writeText(b *strings.Builder, text string) {
	// The dividing character keeps bots from taking commands like "@bot merge", because many read the raw text.
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "@", "@\u200b").Replace(text)
	for line := range strings.SplitSeq(wrap(text, 100), "\n") {
		if b.Len()+len(line) > maxReply {
			b.WriteString("\nThe rest is on the run's page in Terrarium.\n")
			return
		}
		b.WriteString("    " + line + "\n")
	}
}

// wrap breaks long lines at spaces, because a code block does not.
func wrap(text string, width int) string {
	var b strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		runes := []rune(line)
		for len(runes) > width {
			end := width
			for i := width; i > width/2; i-- {
				if runes[i] == ' ' {
					end = i + 1
					break
				}
			}
			b.WriteString(string(runes[:end]) + "\n")
			runes = runes[end:]
		}
		b.WriteString(string(runes) + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}
