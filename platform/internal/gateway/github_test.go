package gateway

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/testutil"
)

const realGitHubToken = "gho_real-github-token-SECRET"

type githubCall struct {
	method, path, query, auth, body string
	header                          http.Header
}

type githubEnv struct {
	*env
	upstream *httptest.Server
	// answer replaces the default answer of GitHub. Set it before the first request.
	answer func(w http.ResponseWriter)
	// repo, if set, answers instead. Set it before the first request, too.
	repo  *testutil.GitHub
	mu    sync.Mutex
	calls []githubCall
}

// newGitHubEnv wires a gateway to a fake github.com/api.github.com that records requests.
// token "" leaves the GitHub credential unconfigured.
func newGitHubEnv(t *testing.T, token string) *githubEnv {
	t.Helper()
	ge := &githubEnv{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ge.mu.Lock()
		ge.calls = append(ge.calls, githubCall{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), string(b), r.Header})
		ge.mu.Unlock()
		if ge.repo != nil {
			ge.repo.ServeHTTP(w, r)
			return
		}
		if ge.answer != nil {
			ge.answer(w)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-result")
		fmt.Fprint(w, "upstream ok")
	}))
	t.Cleanup(upstream.Close)
	ge.upstream = upstream

	st := newFakeStore()
	e := &env{t: t, st: st}
	tokenFile := filepath.Join(t.TempDir(), "github_token")
	if token != "" {
		if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.gw = &Gateway{
		Store:            st,
		GitHubTokenFile:  tokenFile,
		GitHubRepos:      run.Repos{"octo/hello"},
		GitHubBaseURL:    upstream.URL,
		GitHubAPIBaseURL: upstream.URL + "/api",
	}
	e.inference = httptest.NewServer(e.gw.Handler())
	t.Cleanup(e.inference.Close)
	ge.env = e
	return ge
}

func (ge *githubEnv) addRun(status, repo string) (string, uuid.UUID) {
	secret, id := ge.st.add(run.HarnessClaude, status, 1000, 0)
	ge.st.mu.Lock()
	defer ge.st.mu.Unlock()
	for _, s := range ge.st.runs {
		if s.ID == id {
			s.Repo = repo
		}
	}
	return secret, id
}

func (ge *githubEnv) taken() []githubCall {
	ge.mu.Lock()
	defer ge.mu.Unlock()
	return append([]githubCall(nil), ge.calls...)
}

func pktLine(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

var (
	none     = strings.Repeat("0", 40) // the ref does not exist on that side
	existing = strings.Repeat("a", 40)
	newer    = strings.Repeat("b", 40)
)

func pushBody(ref, old, newOID string) string {
	return pktLine("shallow "+strings.Repeat("c", 40)+"\n") +
		pktLine(old+" "+newOID+" "+ref+"\x00report-status side-band-64k\n") + "0000" + "PACK-binary-data"
}

func newPRBody(head string) string {
	return `{"title":"t","head":"` + head + `","base":"main","draft":true}`
}

func gitBasic(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
}

func TestGitHubFetchSwapsCredential(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, _ := ge.addRun(run.StatusRunning, "octo/Hello")

	r := ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusOK), "info/refs: %s", r.body)
	g.Expect(r.body).To(Equal("upstream ok"))
	assertNoSecrets(t, r, realGitHubToken, secret)
	r = ge.do("POST", "/github/octo/Hello/git-upload-pack", basic(secret), "0000")
	g.Expect(r.status).To(Equal(http.StatusOK), "upload-pack: %s", r.body)
	calls := ge.taken()
	g.Expect(calls).To(HaveLen(2))
	// The run's spec spelling is used upstream, whatever case the sandbox sent.
	g.Expect(calls[0].path).To(Equal("/octo/Hello.git/info/refs"))
	g.Expect(calls[0].query).To(Equal("service=git-upload-pack"))
	g.Expect(calls[1].path).To(Equal("/octo/Hello.git/git-upload-pack"))
	for _, c := range calls {
		g.Expect(c.auth).To(Equal(gitBasic(realGitHubToken)), "upstream auth")
	}
}

func TestGitHubChallengesWithoutCredential(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	r := ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", "", "")
	g.Expect(r.status).To(Equal(http.StatusUnauthorized))
	g.Expect(r.header.Get("WWW-Authenticate")).To(HavePrefix("Basic"))
	r = ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(strings.Repeat("f", 64)), "")
	g.Expect(r.status).To(Equal(http.StatusForbidden), "unknown secret")
	g.Expect(ge.taken()).To(BeEmpty(), "unknown secret reached GitHub")
}

func TestGitHubDenials(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	ended, _ := ge.addRun(run.StatusSucceeded, "octo/hello")
	noRepo, _ := ge.addRun(run.StatusRunning, "")

	cases := []struct {
		name, method, path, auth, body string
		want                           int
	}{
		{"other repo", "GET", "/github/octo/other.git/info/refs?service=git-upload-pack", basic(secret), "", 403},
		{"repo prefix", "GET", "/github/octo/hello-evil.git/info/refs?service=git-upload-pack", basic(secret), "", 403},
		{"extra query", "GET", "/github/octo/hello.git/info/refs?service=git-upload-pack&x=1", basic(secret), "", 403},
		{"other service", "GET", "/github/octo/hello.git/info/refs?service=git-archive", basic(secret), "", 403},
		{"encoded path", "GET", "/github/octo%2Fhello.git/info/refs?service=git-upload-pack", basic(secret), "", 403},
		{"other api", "GET", "/github/api/repos/octo/hello/pulls", basic(secret), "", 403},
		{"other repo api", "POST", "/github/api/repos/octo/other/pulls", basic(secret), `{"head":"x"}`, 403},
		{"read comments", "GET", "/github/api/repos/octo/hello/issues/5/comments", basic(secret), "", 403},
		{"comment", "POST", "/github/api/repos/octo/hello/issues/5/comments", basic(secret), `{"body":"x"}`, 403},
		{"permission", "GET", "/github/api/repos/octo/hello/collaborators/ada/permission", basic(secret), "", 403},
		{"app token", "POST", "/github/api/app/installations/7/access_tokens", basic(secret), "{}", 403},
		{"api user", "GET", "/github/api/user", basic(secret), "", 403},
		{"ended run", "GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(ended), "", 403},
		{"no repo", "GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(noRepo), "", 403},
		{"create unprefixed branch", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/heads/feature", none, newer), 403},
		{"create other run's branch", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret),
			pushBody("refs/heads/"+run.BranchPrefix(uuid.NewString())+"x", none, newer), 403},
		{"delete branch", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/heads/feature", existing, none), 403},
		{"delete own branch", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret),
			pushBody("refs/heads/"+run.BranchPrefix(id.String())+"x", existing, none), 403},
		{"push tag", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/tags/v1", none, newer), 403},
		{"update tag", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/tags/v1", existing, newer), 403},
		{"malformed push", "POST", "/github/octo/hello.git/git-receive-pack", basic(secret), "zzzz", 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := ge.do(c.method, c.path, c.auth, c.body)
			NewWithT(t).Expect(r.status).To(Equal(c.want), "body: %s", r.body)
			assertNoSecrets(t, r, realGitHubToken)
		})
	}
	g.Expect(ge.taken()).To(BeEmpty(), "requests reached GitHub")
	var denied int
	for _, ev := range ge.st.eventsFor(id) {
		if ev["via"] == "github" && ev["decision"] == "denied" {
			denied++
		}
	}
	g.Expect(denied).NotTo(BeZero(), "no denied github egress events recorded")
}

func TestGitHubPushToSessionBranch(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	ref := "refs/heads/" + run.BranchPrefix(id.String()) + "fix-readme"
	// Larger than bufio's buffer, so part of the pack is still unread when the commands are checked.
	body := pushBody(ref, none, newer) + strings.Repeat("P", 70000)

	r := ge.do("GET", "/github/octo/hello.git/info/refs?service=git-receive-pack", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusOK), "receive-pack refs: %s", r.body)
	r = ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), body)
	g.Expect(r.status).To(Equal(http.StatusOK), "push: %s", r.body)
	calls := ge.taken()
	g.Expect(calls).To(HaveLen(2))
	// Compare as a bool: printing the ~70KB body on failure is noise.
	g.Expect(calls[1].body == body).To(BeTrue(), "push not forwarded intact")
	g.Expect(calls[1].auth).To(Equal(gitBasic(realGitHubToken)))
	var allowed bool
	for _, ev := range ge.st.eventsFor(id) {
		if ev["via"] == "github" && ev["decision"] == "allowed" {
			allowed = true
		}
	}
	g.Expect(allowed).To(BeTrue(), "allowed push not recorded")
}

func TestGitHubPullRequest(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	body := newPRBody(run.BranchPrefix(id.String()) + "fix")

	r := ge.do("POST", "/github/api/repos/octo/hello/pulls", basic(secret), body)
	g.Expect(r.status).To(Equal(http.StatusOK), "pr: %s", r.body)
	calls := ge.taken()
	g.Expect(calls).To(HaveLen(1))
	g.Expect(calls[0].path).To(Equal("/api/repos/octo/hello/pulls"))
	g.Expect(calls[0].body).To(Equal(body))
	g.Expect(calls[0].auth).To(Equal("Bearer " + realGitHubToken))
}

func TestGitHubWithoutToken(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, "")
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")

	r := ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusOK), "public fetch: %s", r.body)
	calls := ge.taken()
	g.Expect(calls).To(HaveLen(1))
	g.Expect(calls[0].auth).To(BeEmpty(), "fetch without token sent auth")
	r = ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret),
		pushBody("refs/heads/"+run.BranchPrefix(id.String())+"x", none, newer))
	g.Expect(r.status).To(Equal(http.StatusServiceUnavailable), "push without token")
	r = ge.do("POST", "/github/api/repos/octo/hello/pulls", basic(secret), newPRBody(run.BranchPrefix(id.String())+"x"))
	g.Expect(r.status).To(Equal(http.StatusServiceUnavailable), "pr without token")
	r = ge.do("GET", "/github/check/pulls/12", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusUnprocessableEntity), "check without token")
}

// The operator's list is enforced again here: it can have changed since the run was created.
func TestGitHubRepositoryAllowlist(t *testing.T) {
	for name, repos := range map[string]run.Repos{"empty": nil, "other": {"octo/other", "octo/hello2"}} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			ge := newGitHubEnv(t, realGitHubToken)
			ge.gw.GitHubRepos = repos
			secret, id := ge.addRun(run.StatusRunning, "octo/hello")
			branch := run.BranchPrefix(id.String()) + "x"
			for _, r := range []resp{
				ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(secret), ""),
				ge.do("POST", "/github/octo/hello.git/git-upload-pack", basic(secret), "0000"),
				ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/heads/"+branch, none, newer)),
				ge.do("POST", "/github/api/repos/octo/hello/pulls", basic(secret), newPRBody(branch)),
				ge.do("GET", "/github/check/pulls/12", basic(secret), ""),
			} {
				g.Expect(r.status).To(Equal(http.StatusForbidden))
				g.Expect(r.body).To(ContainSubstring("repository not allowed"))
			}
			g.Expect(ge.taken()).To(BeEmpty(), "requests reached GitHub")
			g.Expect(ge.st.eventsFor(id)).To(HaveEach(HaveKeyWithValue("reason", "repository")))
		})
	}
}

// Every way to publish something else than a draft PR from the run's own branch.
func TestGitHubRefusesOtherChanges(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	own := run.BranchPrefix(id.String()) + "fix"
	const api = "/github/api/repos/octo/hello"

	for _, route := range []string{
		"PUT " + api + "/pulls/12/merge",
		"PATCH " + api + "/pulls/12", // base, state, title
		"GET " + api + "/pulls/12",
		"POST " + api + "/pulls/12",
		"POST " + api + "/pulls/12/reviews",
		"POST " + api + "/pulls/12/reviews/1/events",
		"POST " + api + "/pulls/12/comments",
		"POST " + api + "/pulls/12/requested_reviewers",
		"PUT " + api + "/pulls/12/update-branch",
		"POST " + api + "/pulls/12/ready_for_review",
		"POST " + api + "/issues/12/comments",
		"POST " + api + "/merges",
		"POST " + api + "/merge-upstream",
		"POST " + api + "/git/refs",
		"PATCH " + api + "/git/refs/heads/main",
		"PUT " + api + "/contents/README.md",
		"POST " + api + "/branches/main/rename",
		"DELETE " + api + "/branches/main/protection",
		"POST " + api + "/actions/workflows/1/dispatches",
		"POST " + api + "/dispatches",
		"POST " + api + "/forks",
		"PATCH " + api,
		"POST " + api + "/pulls/",
		"POST " + api + "/pulls?_method=PATCH",
		"POST " + api + "/../../../graphql",
		"POST " + api + "/%2e%2e/hello/pulls",
		"PUT " + api + "/pulls",
		"POST /github/api/graphql", // mark as ready, enable auto-merge
		"POST /github/graphql",
		"POST /github/api/user/repos",
		"POST /github/octo/hello.git/info/lfs/objects/batch",
		"POST /github/check/pulls/12",
		"GET /github/check/pulls/12/merge",
		"GET /github/check/pulls/0",
		"GET /github/check/pulls/12?x=1",
	} {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			r := ge.do(method, path, basic(secret), newPRBody(own))
			NewWithT(t).Expect(r.status).To(Equal(http.StatusForbidden), r.body)
		})
	}

	for name, body := range map[string]string{
		"not a draft":      `{"title":"t","head":"` + own + `","base":"main","draft":false}`,
		"draft missing":    `{"title":"t","head":"` + own + `","base":"main"}`,
		"draft twice":      `{"title":"t","head":"` + own + `","base":"main","draft":false,"draft":true}`,
		"draft in capital": `{"title":"t","head":"` + own + `","base":"main","draft":false,"Draft":true}`,
		"draft as text":    `{"title":"t","head":"` + own + `","base":"main","draft":"true"}`,
		"head twice":       `{"title":"t","head":"main","head":"` + own + `","base":"main","draft":true}`,
		"head missing":     `{"title":"t","base":"main","draft":true}`,
		"head of a fork":   `{"title":"t","head":"attacker:` + own + `","base":"main","draft":true}`,
		"head_repo":        `{"title":"t","head":"` + own + `","head_repo":"octo/fork","base":"main","draft":true}`,
		"another branch":   newPRBody("feature"),
		"another run":      newPRBody(run.BranchPrefix(uuid.NewString()) + "fix"),
		"an issue":         `{"issue":3,"head":"` + own + `","base":"main","draft":true}`,
		"after the object": newPRBody(own) + `{"draft":false}`,
		"not JSON":         "draft=true&head=" + own,
	} {
		t.Run(name, func(t *testing.T) {
			r := ge.do("POST", api+"/pulls", basic(secret), body)
			NewWithT(t).Expect(r.status).To(Equal(http.StatusForbidden), r.body)
		})
	}

	for name, body := range map[string]string{
		"update main":            pushBody("refs/heads/main", existing, newer),
		"update a feature":       pushBody("refs/heads/feature", existing, newer),
		"update another run's":   pushBody("refs/heads/"+run.BranchPrefix(uuid.NewString())+"x", existing, newer),
		"prefix without the end": pushBody("refs/heads/terrarium/"+id.String()+"-x", none, newer),
		"own branch, then main": pktLine(none+" "+newer+" refs/heads/"+own+"\x00report-status\n") +
			pktLine(existing+" "+newer+" refs/heads/main\n") + "0000PACK",
		"a pull request's ref": pushBody("refs/pull/12/head", existing, newer),
	} {
		t.Run(name, func(t *testing.T) {
			r := ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), body)
			NewWithT(t).Expect(r.status).To(Equal(http.StatusForbidden), r.body)
		})
	}
	r := ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pktLine("push-cert\x00report-status\n")+"0000")
	g.Expect(r.status).To(Equal(http.StatusBadRequest), "commands in a signed push are not read, so it is refused")

	g.Expect(ge.taken()).To(BeEmpty(), "requests reached GitHub")
	g.Expect(ge.st.eventsFor(id)).To(HaveEach(HaveKeyWithValue("decision", "denied")))
}

func TestGitHubPushUpdatesOwnBranch(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	r := ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/heads/"+run.BranchPrefix(id.String())+"x", existing, newer))
	g.Expect(r.status).To(Equal(http.StatusOK), r.body)
}

// A follow-up continues the earlier run's branch and its pull request, and nothing else of that run.
func TestGitHubInheritedBranch(t *testing.T) {
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	earlier := run.BranchPrefix(uuid.NewString()) + "fix"
	ge.st.setBranch(id, earlier)
	var prBranch string
	ge.answer = func(w http.ResponseWriter) {
		fmt.Fprintf(w, `{"state":"open","draft":true,"head":{"ref":%q,"sha":"abc","repo":{"full_name":"octo/hello"}}}`, prBranch)
	}
	for name, c := range map[string]struct {
		branch string
		want   int
	}{
		"its own":                         {run.BranchPrefix(id.String()) + "x", http.StatusOK},
		"the inherited one":               {earlier, http.StatusOK},
		"another one of the earlier":      {run.BranchPrefix(strings.Split(earlier, "/")[1]) + "other", http.StatusForbidden},
		"one that starts like it":         {earlier + "-2", http.StatusForbidden},
		"one below it":                    {earlier + "/x", http.StatusForbidden},
		"in another case":                 {strings.ToUpper(earlier[:1]) + earlier[1:], http.StatusForbidden},
		"the default branch":              {"main", http.StatusForbidden},
		"the same name in someone's fork": {"attacker:" + earlier, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			r := ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/heads/"+c.branch, existing, newer))
			g.Expect(r.status).To(Equal(c.want), r.body)
			r = ge.do("POST", "/github/api/repos/octo/hello/pulls", basic(secret), newPRBody(c.branch))
			g.Expect(r.status).To(Equal(c.want), r.body)

			prBranch = c.branch
			r = ge.do("GET", "/github/check/pulls/12", basic(secret), "")
			if c.want == http.StatusOK {
				g.Expect(r.body).To(MatchJSON(fmt.Sprintf(`{"commit":"abc","branch":%q}`, c.branch)))
			} else {
				g.Expect(r.status).To(Equal(http.StatusUnprocessableEntity))
				g.Expect(r.body).To(ContainSubstring("not from a branch of this run (terrarium/" + id.String() + "/... or " + earlier + ")"))
			}
		})
	}
	g := NewWithT(t)
	r := ge.do("POST", "/github/octo/hello.git/git-receive-pack", basic(secret), pushBody("refs/heads/"+earlier, existing, none))
	g.Expect(r.status).To(Equal(http.StatusForbidden), "it cannot be deleted")
}

func TestGitHubDropsOtherHeaders(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	r := ge.do("POST", "/github/api/repos/octo/hello/pulls", basic(secret), newPRBody(run.BranchPrefix(id.String())+"x"),
		"X-HTTP-Method-Override", "PATCH", "Cookie", "user_session=x", "X-GitHub-OTP", "1", "Accept", "application/vnd.github+json")
	g.Expect(r.status).To(Equal(http.StatusOK), r.body)
	r = ge.do("GET", "/github/octo/hello.git/info/refs?service=git-upload-pack", basic(secret), "", "Git-Protocol", "version=2")
	g.Expect(r.status).To(Equal(http.StatusOK), r.body)
	calls := ge.taken()
	g.Expect(calls[0].header).To(And(Not(HaveKey("X-Http-Method-Override")), Not(HaveKey("Cookie")), Not(HaveKey("X-Github-Otp"))))
	g.Expect(calls[0].header.Get("Accept")).To(Equal("application/vnd.github+json"))
	g.Expect(calls[1].header.Get("Git-Protocol")).To(Equal("version=2"))
}

func TestGitHubCheckPullRequest(t *testing.T) {
	pr := func(state string, draft bool, repo, ref string) string {
		return fmt.Sprintf(`{"number":12,"state":%q,"draft":%t,"head":{"ref":%q,"sha":"abc123","repo":%s}}`, state, draft, ref, repo)
	}
	const here = `{"full_name":"Octo/hello"}`
	for name, c := range map[string]struct {
		status int
		header string
		body   func(own string) string
		want   int
		says   string
	}{
		"good":             {200, "", func(own string) string { return pr("open", true, here, own) }, 200, `{"commit":"abc123","branch":"terrarium/`},
		"closed or merged": {200, "", func(own string) string { return pr("closed", true, here, own) }, 422, "not open"},
		"ready for review": {200, "", func(own string) string { return pr("open", false, here, own) }, 422, "not a draft"},
		"fork":             {200, "", func(own string) string { return pr("open", true, `{"full_name":"attacker/hello"}`, own) }, 422, "not in octo/hello"},
		"deleted fork":     {200, "", func(own string) string { return pr("open", true, "null", own) }, 422, "not in octo/hello"},
		"another branch":   {200, "", func(string) string { return pr("open", true, here, "feature") }, 422, "not from a branch of this run"},
		"another run":      {200, "", func(string) string { return pr("open", true, here, run.BranchPrefix(uuid.NewString())+"x") }, 422, "not from a branch of this run"},
		"missing":          {404, "", nil, 422, "does not exist"},
		"renamed":          {301, "", nil, 503, "GitHub answered 301"},
		"bad token":        {401, "", nil, 503, "GitHub answered 401"},
		"no permission":    {403, "", nil, 503, "GitHub answered 403"},
		"rate limit":       {403, "X-Ratelimit-Remaining: 0", nil, 503, "rate limit"},
		"secondary limit":  {403, "Retry-After: 60", nil, 503, "rate limit"},
		"too many":         {429, "", nil, 503, "rate limit"},
		"down":             {502, "", nil, 503, "GitHub answered 502"},
		"cut off":          {200, "", func(string) string { return `{"state":"open"` }, 503, "not readable"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			ge := newGitHubEnv(t, realGitHubToken)
			secret, id := ge.addRun(run.StatusRunning, "octo/hello")
			ge.answer = func(w http.ResponseWriter) {
				if k, v, ok := strings.Cut(c.header, ": "); ok {
					w.Header().Set(k, v)
				}
				w.Header().Set("Location", "/elsewhere") // must not be followed
				w.WriteHeader(c.status)
				if c.body != nil {
					fmt.Fprint(w, c.body(run.BranchPrefix(id.String())+"fix"))
				}
			}
			r := ge.do("GET", "/github/check/pulls/12", basic(secret), "")
			g.Expect(r.status).To(Equal(c.want), r.body)
			g.Expect(r.body).To(ContainSubstring(c.says))
			assertNoSecrets(t, r, realGitHubToken)
			calls := ge.taken()
			g.Expect(calls).To(HaveLen(1))
			g.Expect(calls[0].method + " " + calls[0].path).To(Equal("GET /api/repos/octo/hello/pulls/12"))
			g.Expect(calls[0].auth).To(Equal("Bearer " + realGitHubToken))
		})
	}
}

func TestGitHubCheckPullRequestUnreachable(t *testing.T) {
	g := NewWithT(t)
	ge := newGitHubEnv(t, realGitHubToken)
	secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
	ge.upstream.Close()
	r := ge.do("GET", "/github/check/pulls/12", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusServiceUnavailable))
	g.Expect(r.body).To(ContainSubstring("GitHub is unreachable"))
}

func TestPushAllowedSHA256(t *testing.T) {
	zero256 := strings.Repeat("0", 64)
	msg := pushAllowed(pushCommand{strings.Repeat("b", 64), zero256, "refs/heads/terrarium/s/x"}, branches{prefix: "terrarium/s/"})
	NewWithT(t).Expect(msg).NotTo(BeEmpty(), "SHA-256 zero id not treated as a delete")
}
