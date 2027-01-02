package orchestration

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/catalog"
	"terrarium/internal/gateway"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
	"terrarium/internal/trigger"
)

const configName = ".terrarium.yaml"

type configEnv struct {
	env
	github *testutil.GitHub
	down   atomic.Bool
}

// newConfigEnv adds a gateway, a repository and a catalog in which repositories may choose explore and npm@1.
func newConfigEnv(t *testing.T) *configEnv {
	t.Helper()
	e := &configEnv{env: newEnv(t), github: testutil.NewGitHub(t)}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		e.github.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	gw := httptest.NewServer((&gateway.Gateway{Store: e.st, GitHubRepos: run.Repos{"octo/hello"}, GitHubAPIBaseURL: api.URL}).Handler())
	t.Cleanup(gw.Close)
	e.a.Gateway.URL = gw.URL
	e.offer(t, "sandboxes: [explore]\nnetwork_policies: [npm@1]")
	return e
}

// offer restarts the worker with another repositories.yaml.
func (e *configEnv) offer(t *testing.T, choices string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "repositories.yaml"), []byte(choices), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Load("../../config", dir)
	if err != nil {
		t.Fatal(err)
	}
	e.a.Catalog = c
}

// queued creates a run as the server does.
func (e *configEnv) queued(t *testing.T, sandbox string) uuid.UUID {
	t.Helper()
	spec, err := e.a.Catalog.Resolve(catalog.Request{Harness: run.HarnessClaude, Sandbox: sandbox, Repo: "octo/hello"})
	if err != nil {
		t.Fatal(err)
	}
	return testutil.CreateRun(t, e.st, spec)
}

func (e *configEnv) configure(t *testing.T, id uuid.UUID) error {
	t.Helper()
	if err := e.do(t.Context(), e.a.Begin, nil, id); err != nil {
		t.Fatal(err)
	}
	return e.do(t.Context(), e.a.Configure, nil, id)
}

func TestConfigure(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newConfigEnv(t)
	files := func(config string) map[string]string { return map[string]string{configName: config} }

	id := e.queued(t, "")
	before := testutil.MustRun(t, e.st, id).Spec
	g.Expect(e.configure(t, id)).To(Succeed())
	before.RepoConfig = &run.RepoConfig{}
	g.Expect(testutil.MustRun(t, e.st, id).Spec).To(Equal(before), "no commits")

	first := e.github.Commit(t, "trunk", map[string]string{"README.md": "hello"})
	e.github.Commit(t, "terrarium/"+uuid.NewString()+"/x", files("sandbox: explore"))
	id = e.queued(t, "")
	g.Expect(e.configure(t, id)).To(Succeed())
	before.RepoConfig = &run.RepoConfig{Commit: first}
	g.Expect(testutil.MustRun(t, e.st, id).Spec).To(Equal(before), "no file, and only an agent's branch has one")
	g.Expect(output(t, e.st, id)).To(Equal([]string{"no .terrarium.yaml in octo/hello at commit " + first}))

	id = e.queued(t, "")
	second := e.github.Commit(t, "trunk", files("network_policy: npm@1"))
	g.Expect(e.configure(t, id)).To(Succeed())
	applied := testutil.MustRun(t, e.st, id).Spec
	g.Expect(applied.Network).To(Equal(run.Network{Policy: "npm@1", Allow: []string{"registry.npmjs.org"}}), "changed while the run was queued")
	g.Expect(applied.RepoConfig).To(Equal(&run.RepoConfig{Commit: second, Found: true}))

	// A worker that died after it had stored the settings, or an attempt that was taken for lost.
	third := e.github.Commit(t, "trunk", files("sandbox: explore\ndeny: [registry.npmjs.org]"))
	e.down.Store(true)
	var timeout time.Duration
	g.Expect(e.do(t.Context(), e.a.Configure, &timeout, id)).To(Succeed(), "GitHub is not asked again")
	g.Expect(timeout).To(Equal(30 * time.Minute))
	late := applied
	late.Network.Allow = []string{"evil.example"}
	g.Expect(e.st.ConfigureRun(t.Context(), id, late, "late")).To(Succeed())
	g.Expect(testutil.MustRun(t, e.st, id).Spec).To(Equal(applied))
	g.Expect(output(t, e.st, id)).To(Equal([]string{"applied .terrarium.yaml of octo/hello at commit " + second}))
	e.down.Store(false)

	id = e.queued(t, "")
	g.Expect(e.configure(t, id)).To(Succeed())
	g.Expect(testutil.MustRun(t, e.st, id).Spec).To(And(HaveField("Sandbox", "explore"), HaveField("Limits.MaxAgentSteps", 30), HaveField("RepoConfig.Commit", third)))
	id = e.queued(t, "default")
	g.Expect(e.configure(t, id)).To(Succeed())
	g.Expect(testutil.MustRun(t, e.st, id).Spec).To(And(HaveField("Sandbox", "default"),
		HaveField("Network.Allow", Equal([]string{"pypi.org", "files.pythonhosted.org"}))), "the user's sandbox, with the repository's deny")

	id = testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude))
	g.Expect(e.configure(t, id)).To(Succeed())
	g.Expect(testutil.MustRun(t, e.st, id).Spec.RepoConfig).To(BeNil(), "no repository")
}

// A trigger's file names the sandbox, so no repository can choose another one for its runs, but its deny applies.
func TestConfigureForATrigger(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newConfigEnv(t)
	dir := t.TempDir()
	g.Expect(os.Mkdir(filepath.Join(dir, "triggers"), 0o700)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(dir, "triggers", "ci.yaml"), []byte("source: clock\nrun: { sandbox: default, repo: octo/hello, harness: claude-code, prompt: x }"), 0o600)).To(Succeed())
	c, err := catalog.LoadWithSources(map[string]catalog.Source{"clock": {}}, "../../config", dir)
	g.Expect(err).NotTo(HaveOccurred())
	e.github.Commit(t, "trunk", map[string]string{configName: "sandbox: explore\ndeny: [registry.npmjs.org]"})
	r := trigger.Receiver{Store: e.st, Catalog: c, Repos: run.Repos{"octo/hello"}, Log: testutil.Logger(), Start: (&fakeRuns{open: map[uuid.UUID]bool{}}).Start}
	d, err := r.Deliver(t.Context(), "ci", trigger.Event{ID: "1", Data: []byte(`{"sandbox":"explore"}`)})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(d.Outcome).To(Equal(store.DeliveryStarted), d.Reason)
	g.Expect(e.configure(t, *d.RunID)).To(Succeed())
	g.Expect(testutil.MustRun(t, e.st, *d.RunID).Spec).To(And(HaveField("Sandbox", "default"), HaveField("RepoConfig.Found", true),
		HaveField("Network.Allow", Equal([]string{"pypi.org", "files.pythonhosted.org"}))))
}

func TestConfigureFails(t *testing.T) {
	t.Parallel()
	e := newConfigEnv(t)
	fails := func(t *testing.T, config string, permanent bool) string {
		t.Helper()
		g := NewWithT(t)
		commit := e.github.Commit(t, "trunk", map[string]string{configName: config})
		id := e.queued(t, "")
		before := testutil.MustRun(t, e.st, id).Spec
		err := e.configure(t, id)
		var app *temporal.ApplicationError
		g.Expect(errors.As(err, &app)).To(BeTrue())
		g.Expect(app.NonRetryable()).To(Equal(permanent))
		g.Expect(testutil.MustRun(t, e.st, id).Spec).To(Equal(before))
		if permanent {
			g.Expect(app.Message()).To(HavePrefix(".terrarium.yaml at commit " + commit + ": "))
			g.Expect(e.do(t.Context(), e.a.Finish, nil, id, failed(app.Message()))).To(Succeed(), "Postgres takes it")
		}
		return app.Message()
	}
	g := NewWithT(t)
	g.Expect(fails(t, "deny: [a.example]\nallow: [b.example]\n", true)).To(ContainSubstring(": line 2: allow: unknown key"))
	g.Expect(fails(t, "sandbox: browser", true)).To(ContainSubstring(`: line 1: sandbox: "browser" is not a sandbox that repositories may choose here, only: explore`))
	g.Expect(fails(t, `"a\0b\e[31m": 1`, true)).To(ContainSubstring("line 1: a\uFFFDb\uFFFD[31m: unknown key"))
	g.Expect(len(fails(t, "deny: ["+strings.Repeat("X, ", 5000)+"X]", true))).To(BeNumerically("<", 2100))

	e.offer(t, "{}")
	g.Expect(fails(t, "sandbox: explore", true)).To(ContainSubstring("only: none"), "not offered anymore")

	e.down.Store(true)
	g.Expect(fails(t, "{}", false)).To(Equal("the repository's config file could not be read: GitHub answered 502"))
}
