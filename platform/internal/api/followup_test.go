package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/api"
	"terrarium/internal/authz"
	"terrarium/internal/catalog"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

// question creates a run that ended with a question.
func (e env) question(t *testing.T, token string) uuid.UUID {
	t.Helper()
	g := NewWithT(t)
	code, body := e.postRun(t, token, map[string]string{"name": "fix it", "harness": "codex", "prompt": "hi", "repo": "octo/hello", "sandbox": "explore", "model": "m"})
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", body)
	id := uuid.MustParse(body["id"].(string))
	e.transition(t, id, run.StatusRunning)
	g.Expect(e.st.AppendRunEvent(t.Context(), id, store.EventEgress, map[string]any{
		"via": "github", "decision": "allowed", "refs": []string{"refs/heads/" + run.BranchPrefix(id.String()) + "fix"}})).To(Succeed())
	_, err := e.st.FinishRun(t.Context(), id, run.Result{Status: run.StatusNeedsInput, Summary: "Which colour?"}, "test")
	g.Expect(err).NotTo(HaveOccurred())
	e.workflows.take()
	return id
}

func TestFollowUp(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	before := e.question(t, alice)
	path := "/runs/" + before.String() + "/follow-up"

	code, body := e.post(t, path, alice, map[string]string{"prompt": "Blue."}, "key")
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", body)
	branch := run.BranchPrefix(before.String()) + "fix"
	g.Expect(body).To(And(
		HaveKeyWithValue("status", "queued"), HaveKeyWithValue("prompt", "Blue."), HaveKeyWithValue("name", "fix it"), HaveKeyWithValue("harness", "codex"),
		HaveKeyWithValue("repo", "octo/hello"), HaveKeyWithValue("sandbox", "explore"), HaveKeyWithValue("model", "m"),
		HaveKeyWithValue("tokens_used", 0.0), Not(HaveKey("result")), Not(HaveKey("follow_ups")),
		HaveKeyWithValue("follow_up", map[string]any{"of": before.String(), "start_clean": false, "branch": branch}),
	))
	id := uuid.MustParse(body["id"].(string))
	g.Expect(e.workflows.take()).To(Equal([]string{"start " + id.String()}))
	_, again := e.post(t, path, alice, map[string]string{"prompt": "Blue."}, "key")
	g.Expect(again).To(HaveKeyWithValue("id", body["id"]), "a retry")

	code, other := e.do(t, http.MethodPost, path, alice, map[string]any{"prompt": "Red.", "name": " another  one ", "model": "n", "start_clean": true})
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", other)
	g.Expect(other).To(And(HaveKeyWithValue("name", "another one"), HaveKeyWithValue("model", "n"),
		HaveKeyWithValue("follow_up", HaveKeyWithValue("start_clean", true))))

	g.Expect(e.st.SetInherited(t.Context(), id, run.InheritedResult, "the snapshot has expired", "m")).To(Succeed())
	_, got := e.do(t, http.MethodGet, "/runs/"+id.String(), bob, nil)
	g.Expect(got["follow_up"]).To(And(HaveKeyWithValue("inherited", "result"), HaveKeyWithValue("reason", "the snapshot has expired")))
	_, got = e.do(t, http.MethodGet, "/runs/"+before.String(), bob, nil)
	g.Expect(got).To(And(HaveKeyWithValue("follow_ups", []any{body["id"], other["id"]}), Not(HaveKey("follow_up")), HaveKeyWithValue("status", "needs_input")))
	_, list := e.do(t, http.MethodGet, "/runs", bob, nil)
	g.Expect(list["runs"]).To(ContainElement(HaveKeyWithValue("follow_up", HaveKeyWithValue("of", before.String()))))
}

// A follow-up is a new run: the repository's config file chooses again, unless the user has chosen.
func TestFollowUpAfterTheRepositoryChose(t *testing.T) {
	t.Parallel()
	for sandbox, want := range map[string]string{"": "default", "browser": "browser"} {
		g := NewWithT(t)
		e := newEnv(t, 10*time.Millisecond)
		body := map[string]string{"name": "r", "harness": "codex", "prompt": "hi", "repo": "octo/hello"}
		if sandbox != "" {
			body["sandbox"] = sandbox
		}
		code, created := e.postRun(t, alice, body)
		g.Expect(code).To(Equal(http.StatusAccepted), "%v", created)
		g.Expect(created).To(And(HaveKeyWithValue("sandbox", want), Not(HaveKey("repo_config"))))
		id := uuid.MustParse(created["id"].(string))
		e.transition(t, id, run.StatusRunning)
		spec := testutil.MustRun(t, e.st, id).Spec
		if spec.SandboxOpen {
			spec.Sandbox = "explore"
		}
		spec.Network = run.Network{Policy: "npm@1", Allow: []string{"registry.npmjs.org"}}
		spec.RepoConfig = &run.RepoConfig{Commit: "abc123", Found: true}
		g.Expect(e.st.ConfigureRun(t.Context(), id, spec, "applied")).To(Succeed())
		_, got := e.do(t, http.MethodGet, "/runs/"+id.String(), alice, nil)
		g.Expect(got).To(And(HaveKeyWithValue("sandbox", spec.Sandbox), HaveKeyWithValue("repo_config", map[string]any{"commit": "abc123", "found": true}),
			HaveKeyWithValue("network", map[string]any{"policy": "npm@1", "allowed_hosts": []any{"registry.npmjs.org"}})))
		shown, _ := call(t, e.mcp(t, alice), "get_run", map[string]any{"id": id.String()})
		g.Expect(shown).To(HaveKeyWithValue("repo_config", map[string]any{"commit": "abc123", "found": true}))
		e.transition(t, id, run.StatusFailed)

		code, next := e.post(t, "/runs/"+id.String()+"/follow-up", alice, map[string]string{"prompt": "go on"})
		g.Expect(code).To(Equal(http.StatusAccepted), "%v", next)
		g.Expect(next).To(And(HaveKeyWithValue("sandbox", want), Not(HaveKey("repo_config")),
			HaveKeyWithValue("network", Not(HaveKeyWithValue("policy", "npm@1")))))
		g.Expect(testutil.MustRun(t, e.st, uuid.MustParse(next["id"].(string))).Spec.SandboxOpen).To(Equal(sandbox == ""))
	}
}

func TestFollowUpRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	ended, queued := e.question(t, alice), e.createRun(t, alice, "r")
	e.workflows.take()
	prompt := map[string]any{"prompt": "go on"}
	for name, c := range map[string]struct {
		id    string
		token string
		body  map[string]any
		code  int
		says  string
	}{
		"someone else's":    {ended.String(), bob, prompt, http.StatusForbidden, "only the run's owner (alice) or an admin can follow up on it"},
		"not ended":         {queued.String(), alice, prompt, http.StatusConflict, "has not ended"},
		"unknown":           {uuid.NewString(), alice, prompt, http.StatusNotFound, "run not found"},
		"no prompt":         {ended.String(), alice, map[string]any{"prompt": " "}, http.StatusBadRequest, "prompt is required"},
		"long name":         {ended.String(), alice, map[string]any{"prompt": "x", "name": strings.Repeat("x", 121)}, http.StatusBadRequest, "name is too long"},
		"another repo":      {ended.String(), alice, map[string]any{"prompt": "x", "repo": "octo/other"}, http.StatusBadRequest, "repo"},
		"another harness":   {ended.String(), alice, map[string]any{"prompt": "x", "harness": "claude-code"}, http.StatusBadRequest, "harness"},
		"a branch":          {ended.String(), alice, map[string]any{"prompt": "x", "branch": "main"}, http.StatusBadRequest, "branch"},
		"what it inherited": {ended.String(), alice, map[string]any{"prompt": "x", "inherited": "conversation"}, http.StatusBadRequest, "inherited"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			code, body := e.do(t, http.MethodPost, "/runs/"+c.id+"/follow-up", c.token, c.body)
			g.Expect(code).To(Equal(c.code))
			g.Expect(body["error"]).To(ContainSubstring(c.says))
		})
	}

	// The operator took the repository off the list after the first run.
	g := NewWithT(t)
	cat, err := catalog.Load(configDir)
	g.Expect(err).NotTo(HaveOccurred())
	srv := httptest.NewServer((&api.Server{Store: e.st, Catalog: cat, Workflows: e.workflows, Policy: authz.OwnerOrAdmin{}, DailyLimitUSD: dailyLimit, Repos: run.Repos{"octo/other"}, Log: testutil.Logger()}).Handler())
	t.Cleanup(srv.Close)
	e.srv = srv
	code, body := e.do(t, http.MethodPost, "/runs/"+ended.String()+"/follow-up", alice, prompt)
	g.Expect(code).To(Equal(http.StatusBadRequest))
	g.Expect(body["error"]).To(ContainSubstring("octo/hello is not on this deployment's list"))
	g.Expect(e.workflows.take()).To(BeEmpty())
	g.Expect(e.st.FollowUps(t.Context(), ended)).To(BeEmpty())
}

func TestMCPFollowUp(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	before, another := e.question(t, alice), e.question(t, alice)
	cs := e.mcp(t, alice)
	args := map[string]any{"id": before.String(), "prompt": "Blue.", "idempotency_key": "k"}
	first, toolErr := call(t, cs, "follow_up_run", args)
	g.Expect(toolErr).To(BeEmpty())
	g.Expect(first).To(HaveKeyWithValue("follow_up", HaveKeyWithValue("of", before.String())))
	again, _ := call(t, cs, "follow_up_run", args)
	g.Expect(again).To(HaveKeyWithValue("id", first["id"]), "a retry does not pay twice")
	got, _ := call(t, cs, "get_run", map[string]any{"id": before.String()})
	g.Expect(got).To(HaveKeyWithValue("follow_ups", []any{first["id"]}))

	args["id"] = another.String()
	_, toolErr = call(t, cs, "follow_up_run", args)
	g.Expect(toolErr).To(ContainSubstring("already used for a different request"), "the same answer to another run is another request")
	args["idempotency_key"] = "a b"
	_, toolErr = call(t, cs, "follow_up_run", args)
	g.Expect(toolErr).To(ContainSubstring("Idempotency-Key must be"))
	delete(args, "idempotency_key")
	_, toolErr = call(t, e.mcp(t, bob), "follow_up_run", args)
	g.Expect(toolErr).To(ContainSubstring("only the run's owner (alice) or an admin"))
}
