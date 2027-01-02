package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

// newApp adds a GitHub App to the gateway, whose fake GitHub also has a repository.
func newApp(t *testing.T, token string) (*githubEnv, *testutil.GitHubApp) {
	t.Helper()
	ge, repo := newConfigEnv(t, token)
	repo.Commit(t, "trunk", map[string]string{".terrarium.yaml": config})
	app := testutil.NewGitHubApp(t)
	parsed, err := ParseGitHubApp(app.ClientID, app.PEM())
	if err != nil {
		t.Fatal(err)
	}
	ge.gw.GitHubApp = parsed
	// Before the first request, which builds the app.
	files := ge.upstream.Config.Handler
	ge.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if app.Handles(r.URL.Path) {
			app.ServeHTTP(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	ge.gw.initOnce = sync.Once{}
	ge.inference.Close()
	ge.inference = httptest.NewServer(ge.gw.Handler())
	t.Cleanup(ge.inference.Close)
	return ge, app
}

func TestAppIsUsedWhereItIsInstalled(t *testing.T) {
	g := NewWithT(t)
	ge, app := newApp(t, realGitHubToken)
	secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
	fetch := func() string {
		g.Expect(ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(secret), "").status).NotTo(Equal(503))
		calls := ge.taken()
		return calls[len(calls)-1].auth
	}
	g.Expect(fetch()).To(Equal(gitBasic("installation-token-1")))
	g.Expect(fetch()).To(Equal(gitBasic("installation-token-1")))
	r := ge.do("GET", "/github/config", basic(secret), "")
	g.Expect(r.status).To(Equal(200), r.body)
	assertNoSecrets(t, r, "installation-token-1")
	g.Expect(app.GivenOut()).To(HaveLen(1))
	g.Expect(app.GivenOut()[0]).To(And(HaveField("Repositories", []string{"hello"}),
		HaveField("Permissions", map[string]string{"contents": "write", "pull_requests": "write"})))

	// Another app, or none there: the token from the settings.
	app.Do(func() { app.Installed = false })
	ge.gw.app.tokens = map[string]*appToken{}
	g.Expect(fetch()).To(Equal(gitBasic(realGitHubToken)))
	requests := 0
	app.Do(func() { requests = len(app.Requests) })
	g.Expect(fetch()).To(Equal(gitBasic(realGitHubToken)))
	app.Do(func() { g.Expect(app.Requests).To(HaveLen(requests), "GitHub is not asked again each time") })
}

// Tokens last an hour, and runs can take longer.
func TestAppRenewsItsTokenDuringARun(t *testing.T) {
	g := NewWithT(t)
	ge, app := newApp(t, "")
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	push := func() string {
		body := pushBody("refs/heads/"+run.BranchPrefix(id.String())+"x", none, newer)
		ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), body)
		calls := ge.taken()
		return calls[len(calls)-1].auth
	}
	app.Lifetime = renewBefore + time.Second
	g.Expect(push()).To(Equal(gitBasic("installation-token-1")))
	time.Sleep(2100 * time.Millisecond)
	app.Do(func() { app.Lifetime = time.Hour })
	g.Expect(push()).To(Equal(gitBasic("installation-token-2")), "renewed before it ends")
	g.Expect(push()).To(Equal(gitBasic("installation-token-2")))

	// GitHub refuses one before its time.
	ge.repo, ge.answer = nil, func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) }
	push()
	g.Expect(push()).To(Equal(gitBasic("installation-token-3")))
}

// A broken app must not look like a working one with other rights.
func TestBrokenAppIsNotReplacedByTheToken(t *testing.T) {
	g := NewWithT(t)
	ge, app := newApp(t, realGitHubToken)
	secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
	app.ClientID = "another app"
	r := ge.do("GET", "/github/config", basic(secret), "")
	g.Expect(r.status).To(Equal(503))
	g.Expect(r.body).To(ContainSubstring("GitHub App: find its installation on octo/hello: GitHub answered 401"))
	g.Expect(ge.taken()).To(BeEmpty())
}

func TestParseGitHubApp(t *testing.T) {
	g := NewWithT(t)
	app := testutil.NewGitHubApp(t)
	_, err := ParseGitHubApp("", app.PEM())
	g.Expect(err).To(MatchError(ContainSubstring("no client ID")))
	_, err = ParseGitHubApp("x", []byte("nope"))
	g.Expect(err).To(MatchError(ContainSubstring("not a PEM file")))
	_, err = ParseGitHubApp("x", []byte(strings.Replace(string(app.PEM()), "MII", "AAA", 1)))
	g.Expect(err).To(MatchError(ContainSubstring("not an RSA key")))
}

func TestConfigIsLoadedOncePerCommit(t *testing.T) {
	g := NewWithT(t)
	ge, repo := newConfigEnv(t, realGitHubToken)
	secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
	requests := func() int {
		before := len(ge.taken())
		g.Expect(ge.do("GET", "/github/config", basic(secret), "").status).To(Or(Equal(200), Equal(422)))
		return len(ge.taken()) - before
	}
	repo.Commit(t, "trunk", map[string]string{"x": "y"})
	g.Expect(requests()).To(Equal(2), "no file")
	g.Expect(requests()).To(Equal(1))
	repo.Commit(t, "trunk", map[string]string{".terrarium.yaml": config})
	g.Expect(requests()).To(Equal(3))
	g.Expect(requests()).To(Equal(1))
	g.Expect(ge.do("GET", "/github/config", basic(secret), "").body).To(ContainSubstring(`"found":true`))
	repo.Commit(t, "trunk", map[string]string{".terrarium.yml": config})
	g.Expect(requests()).To(Equal(2), "a file that is wrong")
	g.Expect(requests()).To(Equal(1))
	g.Expect(ge.do("GET", "/github/config", basic(secret), "").body).To(ContainSubstring("must be renamed"))
}

func TestPermissionChecks(t *testing.T) {
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ge, app := newApp(t, "")
	ge.gw.GitHubRepos = append(ge.gw.GitHubRepos, "octo/elsewhere")
	app.Permissions = map[string]string{"ada": "admin", "grace": "write", "reader": "read"}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { ge.gw.ServeMentions(ctx, st); close(done) }()
	defer func() { stop(); <-done }()

	ask := func(repo, login string, id int64) (bool, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		return st.CanWrite(ctx, repo, login, id)
	}
	for login, want := range map[string]bool{"ada": true, "grace": true, "reader": false, "stranger": false} {
		can, err := ask("octo/hello", login, int64(len(login)))
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(can).To(Equal(want), login)
	}
	g.Expect(ask("octo/hello", "ada", 99)).To(BeFalse(), "another person with the name")
	for _, c := range []struct{ repo, says string }{
		{"octo/secret", "octo/secret is not in TERRARIUM_GITHUB_REPOS"},
		{"octo/elsewhere", "the GitHub App is not installed on octo/elsewhere"},
	} {
		_, err := ask(c.repo, "ada", 3)
		g.Expect(err).To(MatchError(c.says))
	}
	for status, says := range map[int]string{502: "GitHub answered 502", 429: "GitHub's rate limit is reached", 404: "GitHub answered 404"} {
		app.Do(func() {
			app.Before = func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(status); return true }
		})
		can, err := ask("octo/hello", "ada", 3)
		g.Expect(err).To(MatchError(says))
		g.Expect(can).To(BeFalse())
	}
	g.Expect(app.GivenOut()).To(ContainElement(HaveField("Permissions", map[string]string{"issues": "write", "pull_requests": "write"})))
	g.Expect(count(t, st, "github_permission_checks")).To(BeZero())

	stop()
	<-done
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := st.CanWrite(ctx, "octo/hello", "ada", 3)
	g.Expect(err).To(MatchError(ContainSubstring("the gateway did not answer in time")))
	g.Expect(count(t, st, "github_permission_checks")).To(BeZero())
}

func count(t *testing.T, st *store.Store, table string) (n int) {
	t.Helper()
	if err := st.Pool().QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// mentioned adds a run that a comment on issue 5 started.
func mentioned(t *testing.T, st *store.Store) uuid.UUID {
	t.Helper()
	r, err := st.CreateRun(t.Context(), store.NewRun{
		Owner: "trigger:mentions", Name: "mentions", Prompt: "x", RequestHash: []byte{}, ReplyTo: 5,
		Spec: run.Spec{Harness: run.HarnessClaude, Repo: "octo/hello", Limits: run.Limits{CostUSD: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func finish(t *testing.T, st *store.Store, id uuid.UUID, res run.Result) {
	t.Helper()
	if _, err := st.TransitionRun(t.Context(), id, run.StatusRunning, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.FinishRun(t.Context(), id, res, "done"); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

// again makes the next attempt due now.
func again(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `UPDATE github_replies SET next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
}

func systemEvents(t *testing.T, st *store.Store, id uuid.UUID) string {
	t.Helper()
	events, err := st.RunEvents(t.Context(), id, 0, store.EventSystem, 100)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range events {
		b.Write(e.Payload)
	}
	return b.String()
}

var succeeded = run.Result{Status: run.StatusSucceeded, Summary: "All good.", Answer: "42"}

func TestResultIsPostedOnce(t *testing.T) {
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ge, app := newApp(t, "")
	id := mentioned(t, st)
	post := func() { g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed()) }
	post()
	g.Expect(app.Posted()).To(BeEmpty(), "the run has not ended")
	finish(t, st, id, succeeded)
	post()
	again(t, st)
	post()
	g.Expect(app.Posted()).To(HaveLen(1))
	g.Expect(app.Posted()[0]).To(And(HaveField("Issue", "5"), HaveField("Body", ContainSubstring("All good."))))
	g.Expect(systemEvents(t, st, id)).To(ContainSubstring("The result was posted as a comment on octo/hello#5."))

	other, err := st.CreateRun(t.Context(), store.NewRun{Owner: "u", Name: "x", Prompt: "x", RequestHash: []byte{}, Spec: run.Spec{Repo: "octo/hello"}})
	g.Expect(err).NotTo(HaveOccurred())
	finish(t, st, other.ID, succeeded)
	post()
	g.Expect(app.Posted()).To(HaveLen(1), "other runs are not posted")
}

// The comment is there, but the gateway does not know: it lost the answer, or died before it stored it.
func TestLostAnswerDoesNotPostTwice(t *testing.T) {
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ge, app := newApp(t, "")
	lost := mentioned(t, st)
	finish(t, st, lost, succeeded)
	app.Do(func() { app.LoseAnswers = 1 })
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	g.Expect(app.Posted()).To(HaveLen(1))
	g.Expect(systemEvents(t, st, lost)).To(ContainSubstring("will be tried again: GitHub is unreachable"))
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	g.Expect(app.Posted()).To(HaveLen(1), "not due")
	app.Do(func() {
		for range 150 { // more than a page before it
			app.Comments = append([]testutil.GitHubComment{{Issue: "5", Body: "hi", Login: "ada", Created: time.Now()}}, app.Comments...)
		}
	})
	again(t, st)
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	g.Expect(app.Posted()).To(HaveLen(151))
	g.Expect(systemEvents(t, st, lost)).To(ContainSubstring("was posted as a comment"))

	killed := mentioned(t, st)
	finish(t, st, killed, succeeded)
	reply, err := st.ClaimReply(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	r := testutil.MustRun(t, st, killed)
	g.Expect(ge.gw.postReply(t.Context(), r, reply)).To(Succeed())
	g.Expect(app.Posted()).To(HaveLen(152))
	again(t, st)
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	g.Expect(app.Posted()).To(HaveLen(152))
	g.Expect(count(t, st, "github_replies WHERE status = 'posted'")).To(Equal(2))
}

// Somebody else's comment with the marker must not keep the result away.
func TestForgedMarkerDoesNotStopTheResult(t *testing.T) {
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ge, app := newApp(t, "")
	id := mentioned(t, st)
	finish(t, st, id, succeeded)
	app.Before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	}
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	app.Do(func() { app.Before = nil })
	app.Do(func() {
		app.Comments = []testutil.GitHubComment{{Issue: "5", Body: replyMarker(store.Run{ID: id}), Login: "mallory", Created: time.Now()}}
	})
	again(t, st)
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	g.Expect(app.Posted()).To(HaveLen(2))
}

func TestPostingEndsAfterADay(t *testing.T) {
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ge, app := newApp(t, "")
	app.Before = func(w http.ResponseWriter, r *http.Request) bool {
		refuse := strings.HasSuffix(r.URL.Path, "/comments") && r.Method == http.MethodPost
		if refuse {
			w.WriteHeader(http.StatusForbidden) // a locked conversation
		}
		return refuse
	}
	id := mentioned(t, st)
	finish(t, st, id, succeeded)
	for range 3 {
		again(t, st)
		g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	}
	g.Expect(strings.Count(systemEvents(t, st, id), "will be tried again: GitHub answered 403")).To(Equal(1), "said once")
	_, err := st.Pool().Exec(t.Context(), `UPDATE runs SET ended_at = now() - interval '25 hours'`)
	g.Expect(err).NotTo(HaveOccurred())
	again(t, st)
	g.Expect(ge.gw.postReplies(t.Context(), st)).To(Succeed())
	g.Expect(systemEvents(t, st, id)).To(ContainSubstring("there will be no more attempts: GitHub answered 403"))
	g.Expect(count(t, st, "github_replies WHERE status = 'failed'")).To(Equal(1))
}

func TestReplyBody(t *testing.T) {
	g := NewWithT(t)
	r := store.Run{ID: uuid.New(), Status: run.StatusSucceeded, Error: "internal detail"}
	hostile := "@octo/everyone ![x](https://evil.example/?q=1)\r<img src=x>\r\n\n```\n</details><!-- \nFixes #1\n/deploy\n\t- [ ] x\n@dependabot merge"
	r.Result = &run.Result{Status: r.Status, Summary: hostile, Answer: strings.Repeat("word ", 50) + "end", PullRequest: &run.PullRequest{Number: 9}}
	body := replyBody(r)
	lines := strings.Split(body, "\n")
	g.Expect(lines[0]).To(Equal("The run succeeded."), "an unchecked pull request is not named")
	g.Expect(lines[1]).To(BeEmpty())
	g.Expect(lines[len(lines)-4:]).To(HaveExactElements("", "Terrarium run `"+r.ID.String()+"`", "", replyMarker(r)))
	for _, line := range lines[2 : len(lines)-4] {
		g.Expect(line).To(HavePrefix("    "))
		g.Expect(len(line)).To(BeNumerically("<=", 105))
		g.Expect(line).NotTo(MatchRegexp(`@\w`))
	}
	g.Expect(body).NotTo(ContainSubstring("\r"))
	g.Expect(body).To(ContainSubstring("    Fixes #1\n    /deploy\n"))

	r.Result.PullRequest.CheckedCommit = "abc"
	g.Expect(replyBody(r)).To(HavePrefix("The run succeeded. Draft pull request: #9\n\n    "))
	for name, report := range map[string]string{
		"lines": strings.Repeat("x\n", 50<<10), "one line": strings.Repeat("x", 100<<10), "spaces": strings.Repeat(strings.Repeat("x", 52)+" ", 1900),
	} {
		r.Result = &run.Result{Status: r.Status, Summary: "long", Report: report}
		body = replyBody(r)
		g.Expect(len(body)).To(And(BeNumerically("<", 65536), BeNumerically(">", 59000)), name)
		g.Expect(body).To(And(ContainSubstring("\nThe rest is on the run's page in Terrarium.\n"), HaveSuffix(replyMarker(r))))
	}
	for status, says := range map[string]string{run.StatusFailed: "The run failed.", run.StatusCancelled: "The run was cancelled."} {
		r.Status, r.Result = status, nil
		g.Expect(replyBody(r)).To(And(HavePrefix(fmt.Sprint(says, " It has no result.")), Not(ContainSubstring("internal detail"))))
	}
}
