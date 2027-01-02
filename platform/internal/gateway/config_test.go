package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/credentials"
	"terrarium/internal/repoconfig"
	"terrarium/internal/run"
	"terrarium/internal/testutil"
)

const config = "deny: [a.example]\n# a long comment, so that the answer has more than one line of base64\n"

// newConfigEnv wires a gateway to a repository on a fake GitHub.
func newConfigEnv(t *testing.T, token string) (*githubEnv, *testutil.GitHub) {
	t.Helper()
	ge := newGitHubEnv(t, token)
	ge.repo = testutil.NewGitHub(t)
	return ge, ge.repo
}

func TestRepositoryConfig(t *testing.T) {
	g := NewWithT(t)
	ge, repo := newConfigEnv(t, realGitHubToken)
	secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
	read := func() repoconfig.File {
		r := ge.do("GET", "/github/config", basic(secret), "")
		g.Expect(r.status).To(Equal(http.StatusOK), r.body)
		assertNoSecrets(t, r, realGitHubToken)
		var f repoconfig.File
		g.Expect(json.Unmarshal([]byte(r.body), &f)).To(Succeed())
		return f
	}
	g.Expect(read()).To(Equal(repoconfig.File{}), "no commits")
	commit := repo.Commit(t, "trunk", map[string]string{"README.md": "hello", "sub/.terrarium.yaml": config})
	g.Expect(read()).To(Equal(repoconfig.File{Commit: commit}), "only the root counts")
	repo.Commit(t, "main", map[string]string{".terrarium.yaml": config})
	g.Expect(read()).To(Equal(repoconfig.File{Commit: commit}), "another branch, whatever its name")
	commit = repo.Commit(t, "trunk", map[string]string{".terrarium.yaml": config})
	g.Expect(read()).To(Equal(repoconfig.File{Commit: commit, Found: true, Content: []byte(config)}))
	for _, call := range ge.taken() {
		g.Expect(call.method + " " + call.path).To(HavePrefix("GET /api/repos/octo/hello/"))
		g.Expect(call.auth).To(Equal("Bearer " + realGitHubToken))
	}

	public, _ := newConfigEnv(t, "")
	secret, _ = public.addRun(run.StatusRunning, "octo/hello")
	r := public.do("GET", "/github/config", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusOK), "no token is needed for a public repository")
	g.Expect(public.taken()).To(HaveLen(1))
	g.Expect(public.taken()[0].auth).To(BeEmpty())
}

func TestRepositoryConfigRefused(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		says  string
	}{
		"symbolic link":   {map[string]string{"120000 .terrarium.yaml": "/etc/passwd"}, "is not a regular file"},
		"directory":       {map[string]string{".terrarium.yaml/x": config}, "is not a regular file"},
		"too large":       {map[string]string{".terrarium.yaml": strings.Repeat("#", 16<<10+1)}, "is larger than 16 KB"},
		"other extension": {map[string]string{".terrarium.yml": config}, "the file is called .terrarium.yml and must be renamed"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			ge, repo := newConfigEnv(t, realGitHubToken)
			secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
			commit := repo.Commit(t, "trunk", c.files)
			r := ge.do("GET", "/github/config", basic(secret), "")
			g.Expect(r.status).To(Equal(http.StatusUnprocessableEntity), r.body)
			g.Expect(r.body).To(ContainSubstring(".terrarium.yaml at commit " + commit + ": " + c.says))
		})
	}

	g := NewWithT(t)
	ge, repo := newConfigEnv(t, realGitHubToken)
	repo.Commit(t, "trunk", map[string]string{".terrarium.yaml": strings.Repeat("#", 16<<10)})
	secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
	g.Expect(ge.do("GET", "/github/config", basic(secret), "").status).To(Equal(http.StatusOK), "exactly the limit")
	ge.gw.GitHubRepos = append(ge.gw.GitHubRepos, "octo/gone")
	secret, _ = ge.addRun(run.StatusRunning, "octo/gone")
	r := ge.do("GET", "/github/config", basic(secret), "")
	g.Expect(r.status).To(Equal(http.StatusUnprocessableEntity))
	g.Expect(r.body).To(ContainSubstring("repository octo/gone does not exist, or this deployment cannot read it"))
}

// Only GitHub's answer decides: if there is none, nobody may take the file for missing.
func TestRepositoryConfigUnavailable(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		header string
		body   string
		says   string
	}{
		"down":       {502, "", "", "GitHub answered 502"},
		"renamed":    {301, "", "", "GitHub answered 301"},
		"rate limit": {403, "0", "", "rate limit"},
		"cut off":    {200, "", `[{"sha":"abc"`, "not readable"},
		"no commit":  {200, "", `[]`, "not readable"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			ge := newGitHubEnv(t, realGitHubToken)
			secret, _ := ge.addRun(run.StatusRunning, "octo/hello")
			ge.answer = func(w http.ResponseWriter) {
				if c.header != "" {
					w.Header().Set("X-Ratelimit-Remaining", c.header)
				}
				w.WriteHeader(c.status)
				w.Write([]byte(c.body)) //nolint:errcheck
			}
			r := ge.do("GET", "/github/config", basic(secret), "")
			g.Expect(r.status).To(Equal(http.StatusServiceUnavailable), r.body)
			g.Expect(r.body).To(ContainSubstring(c.says))
			g.Expect(ge.taken()).To(HaveLen(1))
		})
	}
}

// The route is for the worker, which uses it before the run has a sandbox.
func TestRepositoryConfigIsNotForSandboxes(t *testing.T) {
	g := NewWithT(t)
	ge, repo := newConfigEnv(t, realGitHubToken)
	repo.Commit(t, "trunk", map[string]string{".terrarium.yaml": config})
	secret, id := ge.addRun(run.StatusRunning, "octo/hello")
	ge.st.mu.Lock()
	ge.st.runs[string(credentials.Hash(secret))].Configured = true
	ge.st.mu.Unlock()
	g.Expect(ge.do("GET", "/github/config", basic(secret), "").status).To(Equal(http.StatusForbidden))
	g.Expect(ge.st.eventsFor(id)).To(ConsistOf(HaveKeyWithValue("reason", "route")))

	fresh, _ := ge.addRun(run.StatusRunning, "octo/hello")
	other, _ := ge.addRun(run.StatusRunning, "octo/other")
	none, _ := ge.addRun(run.StatusRunning, "")
	queued, _ := ge.addRun(run.StatusQueued, "octo/hello")
	for name, r := range map[string]resp{
		"no credential":      ge.do("GET", "/github/config", "", ""),
		"not on the list":    ge.do("GET", "/github/config", basic(other), ""),
		"no repository":      ge.do("GET", "/github/config", basic(none), ""),
		"not started":        ge.do("GET", "/github/config", basic(queued), ""),
		"another repository": ge.do("GET", "/github/config?repo=octo/other", basic(fresh), ""),
		"another branch":     ge.do("GET", "/github/config?ref="+uuid.NewString(), basic(fresh), ""),
		"another method":     ge.do("POST", "/github/config", basic(fresh), ""),
		"another path":       ge.do("GET", "/github/config/x", basic(fresh), ""),
	} {
		g.Expect(r.status).To(Or(Equal(http.StatusForbidden), Equal(http.StatusUnauthorized)), name)
	}
	g.Expect(ge.taken()).To(BeEmpty(), "requests reached GitHub")
}
