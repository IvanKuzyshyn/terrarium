package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

func runBody(name string) map[string]string {
	return map[string]string{"name": name, "harness": "codex", "prompt": "hi"}
}

func (e env) postRun(t *testing.T, token string, body map[string]string, keys ...string) (int, map[string]any) {
	t.Helper()
	return e.post(t, "/runs", token, body, keys...)
}

// post sends an Idempotency-Key header per key given.
func (e env) post(t *testing.T, path, token string, body map[string]string, keys ...string) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for _, k := range keys {
		req.Header.Add("Idempotency-Key", k)
	}
	resp, err := specClient(t).Do(req)
	if err != nil {
		t.Error(err)
		return 0, nil
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e env) createRun(t *testing.T, token, name string) uuid.UUID {
	t.Helper()
	code, body := e.postRun(t, token, runBody(name))
	if code != http.StatusAccepted {
		t.Fatalf("create run: %d %v", code, body)
	}
	return uuid.MustParse(body["id"].(string))
}

func (e env) transition(t *testing.T, id uuid.UUID, to string) {
	t.Helper()
	if ok, err := e.st.TransitionRun(context.Background(), id, to, "test"); err != nil || !ok {
		t.Fatalf("transition to %s: %v %v", to, ok, err)
	}
}

func TestCreateRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	with := func(k, v string) map[string]string {
		b := runBody("r")
		b[k] = v
		return b
	}
	for name, body := range map[string]any{
		"no name":         with("name", " "),
		"long name":       with("name", strings.Repeat("x", 121)),
		"bad harness":     with("harness", "gpt-shell"),
		"empty prompt":    with("prompt", " "),
		"huge prompt":     with("prompt", strings.Repeat("a", 100<<10+1)),
		"bad repo":        with("repo", "https://github.com/octo/hello"),
		"other repo":      with("repo", "octo/other"),
		"unknown sandbox": with("sandbox", "nope"),
		"unknown field":   with("image", "evil"),
		"runtime":         with("runtime", "runc"),
		"not json":        "{",
		"body too large":  `{"name":"r","harness":"codex","prompt":"hi"` + strings.Repeat(" ", 200<<10) + "}",
	} {
		t.Run(name, func(t *testing.T) {
			code, got := e.do(t, http.MethodPost, "/runs", alice, body)
			NewWithT(t).Expect(code).To(Equal(http.StatusBadRequest), "%v", got)
		})
	}

	g := NewWithT(t)
	_, got := e.do(t, http.MethodPost, "/runs", alice, with("repo", "octo/other"))
	g.Expect(got["error"]).To(And(ContainSubstring("octo/other is not on this deployment's list"), ContainSubstring("allows: octo/hello")))
	code, body := e.postRun(t, alice, map[string]string{"name": " my  run ", "harness": "codex", "prompt": "hi", "repo": "octo/hello", "sandbox": "explore", "model": "m"})
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", body)
	g.Expect(body).To(And(
		HaveKeyWithValue("status", "queued"), HaveKeyWithValue("owner", "alice"), HaveKeyWithValue("name", "my run"),
		HaveKeyWithValue("prompt", "hi"), HaveKeyWithValue("harness", "codex"), HaveKeyWithValue("sandbox", "explore"),
		HaveKeyWithValue("repo", "octo/hello"), HaveKeyWithValue("model", "m"), HaveKeyWithValue("cancel_requested", false),
	))
	code, got = e.do(t, http.MethodGet, "/runs/"+body["id"].(string), bob, nil)
	g.Expect(code).To(Equal(http.StatusOK), "every user can read every run")
	g.Expect(body).To(HaveKeyWithValue("network", map[string]any{"allowed_hosts": []any{}}), "explore has no policy")
	body["allowed_actions"] = []any{} // they depend on who asks
	g.Expect(got).To(Equal(body))
	g.Expect(got).NotTo(HaveKey("runtime"), "no sandbox yet")
	g.Expect(e.st.SetRunRuntime(t.Context(), uuid.MustParse(body["id"].(string)), "runc")).To(Succeed())
	_, got = e.do(t, http.MethodGet, "/runs/"+body["id"].(string), bob, nil)
	g.Expect(got).To(HaveKeyWithValue("runtime", "runc"))
	_, list := e.do(t, http.MethodGet, "/runs", bob, nil)
	g.Expect(list["runs"]).To(ConsistOf(And(HaveKeyWithValue("runtime", "runc"), Not(HaveKey("network")))))

	g.Expect(got).NotTo(HaveKey("snapshot"), "not ended")
	id := uuid.MustParse(body["id"].(string))
	e.transition(t, id, run.StatusRunning)
	e.transition(t, id, run.StatusFailed)
	_, got = e.do(t, http.MethodGet, "/runs/"+id.String(), bob, nil)
	g.Expect(got).To(HaveKeyWithValue("snapshot", map[string]any{"status": "pending"}))
	expires := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	g.Expect(e.st.SettleSnapshot(t.Context(), id, store.Snapshot{Status: store.SnapshotAvailable, Bytes: 42, SHA256: []byte("x"), ExpiresAt: &expires})).To(Succeed())
	_, list = e.do(t, http.MethodGet, "/runs", bob, nil)
	g.Expect(list["runs"]).To(ConsistOf(HaveKeyWithValue("snapshot",
		map[string]any{"status": "available", "size_bytes": 42.0, "expires_at": expires.Local().Format(time.RFC3339)})))
	for _, id := range []string{"not-a-uuid", uuid.NewString()} {
		code, _ = e.do(t, http.MethodGet, "/runs/"+id, alice, nil)
		g.Expect(code).To(Equal(http.StatusNotFound))
	}
}

func TestCreateRunIdempotencyKey(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	_, first := e.postRun(t, alice, runBody("r"), "key-1")
	code, again := e.postRun(t, alice, runBody("r"), "key-1")
	g.Expect(code).To(Equal(http.StatusAccepted))
	g.Expect(again).To(Equal(first))
	code, _ = e.postRun(t, alice, runBody("other"), "key-1")
	g.Expect(code).To(Equal(http.StatusConflict), "same key, different request")
	_, bobs := e.postRun(t, bob, runBody("r"), "key-1")
	g.Expect(bobs["id"]).NotTo(Equal(first["id"]), "keys are per user")

	for name, keys := range map[string][]string{
		"empty": {""}, "too long": {strings.Repeat("k", 256)}, "space": {"a b"}, "repeated": {"a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _ := e.postRun(t, alice, runBody("r"), keys...)
			NewWithT(t).Expect(code).To(Equal(http.StatusBadRequest))
		})
	}

	ids := make([]any, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			_, body := e.postRun(t, alice, runBody("race"), "key-2")
			ids[i] = body["id"]
		})
	}
	wg.Wait()
	g.Expect(ids).To(HaveEach(And(Not(BeNil()), Equal(ids[0]))), "concurrent creates with one key")
}

func TestConfigEditsDoNotAffectExistingRuns(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	body := runBody("r")
	body["sandbox"] = "explore"
	_, created := e.postRun(t, alice, body, "k")
	id := uuid.MustParse(created["id"].(string))
	before, err := e.st.GetRun(context.Background(), id)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(before.Spec.Limits.TokenBudget).To(BeEquivalentTo(500000), "spec resolved from the file")
	ended := e.question(t, alice) // in the sandbox explore too

	// The server restarts with another explore sandbox.
	own := t.TempDir()
	for _, kind := range []string{"sandboxes", "network-policies"} {
		g.Expect(os.Mkdir(filepath.Join(own, kind), 0o700)).To(Succeed())
	}
	b, err := os.ReadFile(filepath.Join(configDir, "sandboxes", "explore.yaml"))
	g.Expect(err).NotTo(HaveOccurred())
	edited := strings.Replace(string(b), "token_budget: 500000", "token_budget: 7", 1) + "network_policy: mine\nsetup: [make tools]\n"
	g.Expect(os.WriteFile(filepath.Join(own, "sandboxes", "explore.yaml"), []byte(edited), 0o600)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(own, "network-policies", "mine.yaml"), []byte("extends: [npm@1]\nallow: [a.example, b.example]\ndeny: [b.example]"), 0o600)).To(Succeed())
	restart := func(dirs ...string) {
		cat, err := catalog.Load(dirs...)
		g.Expect(err).NotTo(HaveOccurred())
		srv := httptest.NewServer((&api.Server{Store: e.st, Catalog: cat, Workflows: e.workflows, Policy: authz.OwnerOrAdmin{}, DailyLimitUSD: dailyLimit,
			Repos: run.Repos{"octo/hello"}, Log: testutil.Logger()}).Handler())
		t.Cleanup(srv.Close)
		e.srv = srv
	}
	restart(configDir, own)

	after, err := e.st.GetRun(context.Background(), id)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(after).To(Equal(before))
	code, replay := e.postRun(t, alice, body, "k")
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", replay)
	g.Expect(replay).To(Equal(created))

	// New runs and follow-ups use the edit.
	_, fresh := e.postRun(t, alice, body)
	_, followUp := e.post(t, "/runs/"+ended.String()+"/follow-up", alice, map[string]string{"prompt": "go on"})
	for _, r := range []map[string]any{fresh, followUp} {
		g.Expect(r).To(HaveKeyWithValue("network", map[string]any{"policy": "mine", "allowed_hosts": []any{"registry.npmjs.org", "a.example"}}))
		created, err := e.st.GetRun(context.Background(), uuid.MustParse(r["id"].(string)))
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(created.Spec).To(And(HaveField("Sandbox", "explore"), HaveField("Limits.TokenBudget", BeEquivalentTo(7)),
			HaveField("Network.Allow", []string{"registry.npmjs.org", "a.example"}), HaveField("Setup", []string{"make tools"})))
	}

	// Without the file there are no new runs in this sandbox, but the old ones and their retries remain.
	rest := t.TempDir()
	g.Expect(os.CopyFS(rest, os.DirFS(configDir))).To(Succeed())
	g.Expect(os.Remove(filepath.Join(rest, "sandboxes", "explore.yaml"))).To(Succeed())
	restart(rest)
	code, replay = e.postRun(t, alice, body, "k")
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", replay)
	code, refused := e.post(t, "/runs/"+ended.String()+"/follow-up", alice, map[string]string{"prompt": "go on"})
	g.Expect(code).To(Equal(http.StatusBadRequest))
	g.Expect(refused["error"]).To(Equal(`unknown sandbox "explore"`))
}

func TestListRuns(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	a := e.createRun(t, alice, "a")
	e.createRun(t, bob, "b")
	c := e.createRun(t, alice, "c")
	e.transition(t, a, run.StatusRunning)
	e.transition(t, c, run.StatusFailed)
	for query, want := range map[string]struct {
		names []string
		total float64
	}{
		"":                            {[]string{"c", "b", "a"}, 3},
		"?limit=2":                    {[]string{"c", "b"}, 3},
		"?limit=2&offset=2":           {[]string{"a"}, 3},
		"?offset=3":                   {nil, 3},
		"?status=queued":              {[]string{"b"}, 1},
		"?status=running,failed":      {[]string{"c", "a"}, 2},
		"?status=succeeded,cancelled": {nil, 0},
	} {
		t.Run(query, func(t *testing.T) {
			g := NewWithT(t)
			code, body := e.do(t, http.MethodGet, "/runs"+query, alice, nil)
			g.Expect(code).To(Equal(http.StatusOK), "%v", body)
			g.Expect(body).To(HaveKeyWithValue("total", want.total))
			var names []string
			for _, r := range body["runs"].([]any) {
				names = append(names, r.(map[string]any)["name"].(string))
				g.Expect(r).NotTo(HaveKey("prompt"))
			}
			g.Expect(names).To(Equal(want.names))
		})
	}
	for _, q := range []string{"status=complete", "limit=0", "limit=201", "offset=-1"} {
		code, _ := e.do(t, http.MethodGet, "/runs?"+q, alice, nil)
		g.Expect(code).To(Equal(http.StatusBadRequest), q)
	}
}

func TestCancelRun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cancel := func(id uuid.UUID, token string) (int, map[string]any) {
		return e.do(t, http.MethodPost, "/runs/"+id.String()+"/cancel", token, nil)
	}
	id := e.createRun(t, alice, "queued")
	code, _ := cancel(id, bob)
	g.Expect(code).To(Equal(http.StatusForbidden), "neither the owner nor an admin")
	for range 2 { // cancelling a finished run is a no-op
		code, body := cancel(id, alice)
		g.Expect(code).To(Equal(http.StatusOK), "%v", body)
		g.Expect(body).To(And(HaveKeyWithValue("status", "cancelled"), HaveKey("ended_at")))
	}

	id = e.createRun(t, alice, "running")
	e.transition(t, id, run.StatusRunning)
	code, body := cancel(id, alice)
	g.Expect(code).To(Equal(http.StatusOK), "%v", body)
	g.Expect(body).To(And(HaveKeyWithValue("status", "running"), HaveKeyWithValue("cancel_requested", true)))
	code, _ = cancel(uuid.New(), alice)
	g.Expect(code).To(Equal(http.StatusNotFound))
}

// The workflow is told only about runs that can still change, and a failure to reach it is left to
// the worker instead of failing a request that has already been stored.
func TestRunWorkflowCalls(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cancel := func(id uuid.UUID) {
		code, body := e.do(t, http.MethodPost, "/runs/"+id.String()+"/cancel", alice, nil)
		g.Expect(code).To(Equal(http.StatusOK), "%v", body)
	}
	for _, err := range []error{nil, errors.New("temporal is down")} {
		e.workflows.err = err
		key := fmt.Sprintf("key-%t", err == nil)
		code, body := e.postRun(t, alice, runBody("r"), key)
		g.Expect(code).To(Equal(http.StatusAccepted), "%v", body)
		id := uuid.MustParse(body["id"].(string))
		e.postRun(t, alice, runBody("r"), key)
		g.Expect(e.workflows.take()).To(Equal([]string{"start " + id.String(), "start " + id.String()}), "a retry starts a queued run again")

		e.transition(t, id, run.StatusRunning)
		e.postRun(t, alice, runBody("r"), key)
		g.Expect(e.workflows.take()).To(BeEmpty(), "retry after the run started")
		cancel(id)
		g.Expect(e.workflows.take()).To(Equal([]string{"cancel " + id.String()}))
		e.transition(t, id, run.StatusCancelled)
		cancel(id)
		g.Expect(e.workflows.take()).To(BeEmpty(), "cancel after the run ended")
	}
}

func TestRunEventsPaging(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	id := e.createRun(t, alice, "r")
	for i := range 4 {
		g.Expect(e.st.AppendRunEvent(context.Background(), id, store.EventStderr, map[string]int{"n": i})).To(Succeed())
	}
	p := "/runs/" + id.String() + "/events"
	var ids []any
	after := 0.0
	for range 4 { // the last page is empty and keeps the cursor
		code, body := e.do(t, http.MethodGet, fmt.Sprintf("%s?limit=2&after=%.0f", p, after), bob, nil)
		g.Expect(code).To(Equal(http.StatusOK), "%v", body)
		for _, ev := range body["events"].([]any) {
			ids = append(ids, ev.(map[string]any)["id"])
		}
		after = body["next_after"].(float64)
	}
	g.Expect(ids).To(HaveLen(5), "created + 4 stderr")
	g.Expect(after).To(Equal(ids[4]))
	_, body := e.do(t, http.MethodGet, p+"?kind=stderr", alice, nil)
	g.Expect(body["events"]).To(HaveLen(4))
	// A bad cursor must not silently restart from the beginning.
	for _, q := range []string{"after=x", "after=-1", "limit=0", "limit=1001", "kind=nope"} {
		code, _ := e.do(t, http.MethodGet, p+"?"+q, alice, nil)
		g.Expect(code).To(Equal(http.StatusBadRequest), q)
	}
	code, _ := e.do(t, http.MethodGet, "/runs/"+uuid.NewString()+"/events", alice, nil)
	g.Expect(code).To(Equal(http.StatusNotFound))
}

// Each connection is dropped after a few events and resumed from the last id it saw.
func TestRunEventStreamResumes(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, time.Millisecond)
	id := e.createRun(t, alice, "r")
	e.transition(t, id, run.StatusRunning)
	const lines = 40
	writer := make(chan error, 1)
	go func() {
		for i := range lines {
			if err := e.st.AppendRunEvent(context.Background(), id, store.EventStderr, map[string]int{"n": i}); err != nil {
				writer <- err
				return
			}
		}
		_, err := e.st.TransitionRun(context.Background(), id, run.StatusSucceeded, "done")
		writer <- err
	}()

	var got []int64
	last := ""
	for ended := false; !ended; {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ch := e.openStream(t, ctx, "/runs/"+id.String()+"/events", last)
		for range 7 {
			ev, ok := <-ch
			if !ok {
				g.Expect(ctx.Err()).NotTo(HaveOccurred(), "stream did not end after the run did")
				ended = true
				break
			}
			got = append(got, ev.id)
			last = strconv.FormatInt(ev.id, 10)
		}
		cancel()
	}
	g.Expect(<-writer).To(Succeed())
	all, err := e.st.RunEvents(context.Background(), id, 0, "", 1000)
	g.Expect(err).NotTo(HaveOccurred())
	var want []int64
	for _, ev := range all {
		want = append(want, ev.ID)
	}
	g.Expect(want).To(HaveLen(lines + 3))
	g.Expect(got).To(Equal(want), "lost or repeated events")
}

// EventPoll 0 makes the window between reading events and checking the status as likely as possible.
func TestRunEventStreamDeliversTerminalEvent(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 0)
	for range 30 {
		id := e.createRun(t, alice, "r")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ch := e.openStream(t, ctx, "/runs/"+id.String()+"/events", "")
		next(t, ch)
		_, err := e.st.CancelRun(context.Background(), id, "x")
		g.Expect(err).NotTo(HaveOccurred())
		var last sseEvent
		for ev := range ch {
			last = ev
		}
		cancel()
		g.Expect(string(last.data.Payload)).To(ContainSubstring(run.StatusCancelled))
	}
}

func TestRunEndpointsAreProtected(t *testing.T) {
	_, sandboxNet, _ := net.ParseCIDR("172.31.250.0/24")
	h := (&api.Server{DenyNet: sandboxNet}).Handler()
	id := uuid.NewString()
	for _, target := range []string{"POST /runs", "GET /runs", "GET /runs/" + id, "POST /runs/" + id + "/cancel", "POST /runs/" + id + "/follow-up", "GET /runs/" + id + "/events", "POST /mcp"} {
		for addr, want := range map[string]int{
			"172.31.250.7:51000": http.StatusForbidden,
			"127.0.0.1:51000":    http.StatusUnauthorized,
		} {
			t.Run(target+" from "+addr, func(t *testing.T) {
				method, path, _ := strings.Cut(target, " ")
				req := httptest.NewRequest(method, path, nil)
				req.RemoteAddr = addr
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				NewWithT(t).Expect(rec.Code).To(Equal(want))
			})
		}
	}
}

func TestRunResult(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	for status, res := range map[string]run.Result{
		run.StatusSucceeded:  {Status: run.StatusSucceeded, Summary: "Opened a pull request.", PullRequest: &run.PullRequest{Number: 12}},
		run.StatusNeedsInput: {Status: run.StatusNeedsInput, Summary: "Which database?", Answer: "a"},
		run.StatusFailed:     {Status: run.StatusFailed, Summary: "No access.", Report: "# Report"},
	} {
		id := e.createRun(t, alice, "r")
		e.transition(t, id, run.StatusRunning)
		_, err := e.st.FinishRun(t.Context(), id, res, "why")
		g.Expect(err).NotTo(HaveOccurred())
		_, got := e.do(t, http.MethodGet, "/runs/"+id.String(), bob, nil)
		want, _ := json.Marshal(res)
		b, _ := json.Marshal(got["result"])
		g.Expect(b).To(MatchJSON(want))
		_, list := e.do(t, http.MethodGet, "/runs?status="+status, bob, nil)
		g.Expect(list["runs"]).To(ConsistOf(And(HaveKeyWithValue("id", id.String()), Not(HaveKey("result")))))
	}
}

// Runs from before the policy was recorded have only its hosts.
func TestOldRunShowsItsHosts(t *testing.T) {
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	rn, err := e.st.CreateRun(t.Context(), store.NewRun{Owner: "alice", Name: "old", Prompt: "hi", RequestHash: []byte("x"),
		Spec: run.Spec{Harness: run.HarnessClaude, Sandbox: "gone", Network: run.Network{Allow: []string{"a.example"}}}})
	g.Expect(err).NotTo(HaveOccurred())
	_, got := e.do(t, http.MethodGet, "/runs/"+rn.ID.String(), alice, nil)
	g.Expect(got).To(HaveKeyWithValue("network", map[string]any{"allowed_hosts": []any{"a.example"}}))
}
