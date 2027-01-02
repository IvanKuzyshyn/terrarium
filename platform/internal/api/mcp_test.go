package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (e env) mcp(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   e.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{token}},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call runs a tool and returns its structured output, or the message of a tool error.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (out map[string]any, toolErr string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if res.IsError {
		return nil, res.Content[0].(*mcp.TextContent).Text
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return out, ""
}

func startArgs(name string) map[string]any {
	return map[string]any{"name": name, "harness": "claude-code", "prompt": "hi"}
}

// harnessOutput stores lines as the worker does.
func (e env) harnessOutput(t *testing.T, id uuid.UUID, lines ...string) {
	t.Helper()
	for _, line := range lines {
		payload := map[string]any{"harness": "claude-code", "event": json.RawMessage(line)}
		if err := e.st.AppendRunEvent(context.Background(), id, store.EventHarness, payload); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMCPRun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cs := e.mcp(t, alice)

	opts, _ := call(t, cs, "list_options", nil)
	g.Expect(opts["harnesses"]).To(ContainElement(And(HaveKeyWithValue("name", "codex"), HaveKeyWithValue("experimental", true))))
	g.Expect(opts["sandboxes"]).To(ContainElement(And(HaveKeyWithValue("name", "default"),
		HaveKeyWithValue("cost_limit_usd", 2.0), HaveKeyWithValue("time_limit_seconds", 1800.0))))

	args := startArgs("via mcp")
	args["repo"], args["sandbox"] = "octo/hello", "explore"
	args["repo"] = "octo/other"
	_, toolErr := call(t, cs, "start_run", args)
	g.Expect(toolErr).To(ContainSubstring("allows: octo/hello"))
	args["repo"] = "octo/hello"
	started, toolErr := call(t, cs, "start_run", args)
	g.Expect(toolErr).To(BeEmpty())
	g.Expect(started).To(And(HaveKeyWithValue("status", "queued"), HaveKeyWithValue("owner", "alice"), HaveKeyWithValue("prompt", "hi"),
		HaveKeyWithValue("repo", "octo/hello"), HaveKeyWithValue("sandbox", "explore")))
	id := uuid.MustParse(started["id"].(string))
	g.Expect(e.workflows.take()).To(Equal([]string{"start " + id.String()}))

	e.transition(t, id, run.StatusRunning)
	e.harnessOutput(t, id, testutil.ClaudeMessage)
	got, _ := call(t, cs, "get_run", map[string]any{"id": id.String()})
	g.Expect(got).NotTo(HaveKey("final_message"), "the run has not ended")
	g.Expect(got).NotTo(HaveKey("runtime"), "no sandbox yet")
	g.Expect(e.st.SetRunRuntime(t.Context(), id, "runsc")).To(Succeed())
	e.harnessOutput(t, id, `{"type":"result","subtype":"success","result":"all done"}`)
	_, err := e.st.FinishRun(t.Context(), id, run.Result{Status: run.StatusNeedsInput, Summary: "Which one?", Report: strings.Repeat("r", 50_000)}, "test")
	g.Expect(err).NotTo(HaveOccurred())
	got, _ = call(t, cs, "wait_for_run", map[string]any{"id": id.String()})
	g.Expect(got["result"]).To(And(HaveKeyWithValue("summary", "Which one?"), HaveKeyWithValue("report", HaveSuffix("r... [cut, 50000 bytes in total]"))))
	list, _ := call(t, cs, "list_runs", map[string]any{"status": []string{"needs_input"}})
	g.Expect(list["runs"]).To(ConsistOf(And(HaveKeyWithValue("id", id.String()), Not(HaveKey("result")))))
	g.Expect(got).To(And(HaveKeyWithValue("status", "needs_input"), HaveKeyWithValue("final_message", "all done"),
		HaveKeyWithValue("runtime", "runsc"), HaveKeyWithValue("snapshot", map[string]any{"status": "pending"}), HaveKey("cost_usd"), HaveKey("tokens_used"), Not(HaveKey("timed_out"))))
}

var (
	toolRow  = regexp.MustCompile("(?m)^\\| `(\\w+)` \\| (.*?) \\| ")
	inParens = regexp.MustCompile(`\([^)]*\)`)
	argument = regexp.MustCompile("`(\\w+)(?:\\[\\])?`(\\??)")
)

// The tools and their arguments are those in the table of docs/contracts/mcp.md, and a run has the same
// fields as in openapi.yaml.
func TestMCPContract(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	contract, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "contracts", "mcp.md"))
	g.Expect(err).NotTo(HaveOccurred())
	documented := map[string][]string{} // optional arguments end with "?"
	for _, row := range toolRow.FindAllStringSubmatch(string(contract), -1) {
		documented[row[1]] = []string{}
		for _, arg := range argument.FindAllStringSubmatch(inParens.ReplaceAllString(row[2], ""), -1) {
			documented[row[1]] = append(documented[row[1]], arg[1]+arg[2])
		}
		slices.Sort(documented[row[1]])
	}

	e := newEnv(t, 10*time.Millisecond)
	tools, err := e.mcp(t, alice).ListTools(t.Context(), nil)
	g.Expect(err).NotTo(HaveOccurred())
	served := map[string][]string{}
	for _, tool := range tools.Tools {
		in := tool.InputSchema.(map[string]any)
		properties, _ := in["properties"].(map[string]any)
		required, _ := in["required"].([]any)
		served[tool.Name] = []string{}
		for name := range properties {
			if !slices.Contains(required, any(name)) {
				name += "?"
			}
			served[tool.Name] = append(served[tool.Name], name)
		}
		slices.Sort(served[tool.Name])
		if tool.Name == "get_run" {
			_, err := loadSpecRouter()
			g.Expect(err).NotTo(HaveOccurred())
			fields := slices.Collect(maps.Keys(specDoc.Components.Schemas["Run"].Value.Properties))
			g.Expect(slices.Collect(maps.Keys(tool.OutputSchema.(map[string]any)["properties"].(map[string]any)))).
				To(ConsistOf(append(fields, "final_message", "timed_out")))
		}
	}
	g.Expect(served).To(Equal(documented))
}

func TestMCPStartIsIdempotent(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cs := e.mcp(t, alice)
	args := startArgs("r")
	args["idempotency_key"] = "key-1"
	first, toolErr := call(t, cs, "start_run", args)
	g.Expect(toolErr).To(BeEmpty())
	again, _ := call(t, cs, "start_run", args)
	g.Expect(again).To(Equal(first))
	_, rest := e.postRun(t, alice, map[string]string{"name": "r", "harness": "claude-code", "prompt": "hi"}, "key-1")
	g.Expect(rest).To(HaveKeyWithValue("id", first["id"]), "the REST API shares the keys")
	args["prompt"] = "other"
	_, toolErr = call(t, cs, "start_run", args)
	g.Expect(toolErr).To(ContainSubstring("already used for a different request"))
	list, _ := call(t, cs, "list_runs", nil)
	g.Expect(list).To(HaveKeyWithValue("total", 1.0))
}

func TestMCPBadInput(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	cs := e.mcp(t, alice)
	id := e.createRun(t, alice, "r").String()
	e.workflows.take()
	with := func(k string, v any) map[string]any {
		args := startArgs("r")
		args[k] = v
		return args
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"start_run", with("name", " "), "name is required"},
		{"start_run", with("harness", "nope"), "unknown harness"},
		{"start_run", with("prompt", " "), "prompt is required"},
		{"start_run", with("prompt", strings.Repeat("a", 100<<10+1)), "prompt too large"},
		{"start_run", with("repo", "https://github.com/octo/hello"), "owner/name"},
		{"start_run", with("sandbox", "nope"), "unknown sandbox"},
		{"start_run", with("idempotency_key", "a b"), "Idempotency-Key must be"},
		{"start_run", with("image", "evil"), "image"},
		{"get_run", map[string]any{"id": "nope"}, "run not found"},
		{"get_run", map[string]any{"id": uuid.NewString()}, "run not found"},
		{"cancel_run", map[string]any{"id": uuid.NewString()}, "run not found"},
		{"wait_for_run", map[string]any{"id": uuid.NewString()}, "run not found"},
		{"wait_for_run", map[string]any{"id": id, "timeout_seconds": 51}, "between 1 and 50"},
		{"list_runs", map[string]any{"status": []string{"idle"}}, "unknown status"},
		{"list_runs", map[string]any{"limit": 51}, "between 1 and 50"},
		{"list_runs", map[string]any{"offset": -1}, "offset"},
		{"get_run_events", map[string]any{"id": uuid.NewString()}, "run not found"},
		{"get_run_events", map[string]any{"id": id, "kind": "nope"}, "unknown kind"},
		{"get_run_events", map[string]any{"id": id, "after": -1}, "after"},
		{"get_run_events", map[string]any{"id": id, "limit": -1}, "between 1 and 50"},
	} {
		t.Run(tc.tool+" "+tc.want, func(t *testing.T) {
			_, toolErr := call(t, cs, tc.tool, tc.args)
			NewWithT(t).Expect(toolErr).To(ContainSubstring(tc.want))
		})
	}
	NewWithT(t).Expect(e.workflows.take()).To(BeEmpty())
}

func TestMCPCancelIsForTheOwner(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	id := e.createRun(t, alice, "r")
	e.transition(t, id, run.StatusRunning)
	e.workflows.take()
	args := map[string]any{"id": id.String()}

	bobs := e.mcp(t, bob)
	_, toolErr := call(t, bobs, "cancel_run", args)
	g.Expect(toolErr).To(ContainSubstring("only the run's owner (alice) or an admin"))
	g.Expect(e.workflows.take()).To(BeEmpty())
	got, _ := call(t, bobs, "get_run", args)
	g.Expect(got).To(And(HaveKeyWithValue("owner", "alice"), HaveKeyWithValue("cancel_requested", false)))
	events, _ := call(t, bobs, "get_run_events", args)
	g.Expect(events["events"]).NotTo(BeEmpty())

	alices := e.mcp(t, alice)
	got, toolErr = call(t, alices, "cancel_run", args)
	g.Expect(toolErr).To(BeEmpty())
	g.Expect(got).To(And(HaveKeyWithValue("status", "running"), HaveKeyWithValue("cancel_requested", true)))
	g.Expect(e.workflows.take()).To(Equal([]string{"cancel " + id.String()}))
	e.transition(t, id, run.StatusCancelled)
	got, toolErr = call(t, alices, "cancel_run", args)
	g.Expect(toolErr).To(BeEmpty(), "repeated cancel")
	g.Expect(got).To(HaveKeyWithValue("status", "cancelled"))
}

func TestMCPWaitIsBounded(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cs := e.mcp(t, alice)
	id := e.createRun(t, alice, "r")
	start := time.Now()
	got, toolErr := call(t, cs, "wait_for_run", map[string]any{"id": id.String(), "timeout_seconds": 1})
	g.Expect(toolErr).To(BeEmpty())
	g.Expect(got).To(And(HaveKeyWithValue("status", "queued"), HaveKeyWithValue("timed_out", true)))
	g.Expect(time.Since(start)).To(BeNumerically("~", time.Second, 900*time.Millisecond))

	time.AfterFunc(100*time.Millisecond, func() { _, _ = e.st.CancelRun(context.Background(), id, "alice") })
	got, _ = call(t, cs, "wait_for_run", map[string]any{"id": id.String(), "timeout_seconds": 50})
	g.Expect(got).To(HaveKeyWithValue("status", "cancelled"))
	g.Expect(time.Since(start)).To(BeNumerically("<", 20*time.Second), "must return when the run ends")
}

func TestMCPWaitEndsWhenClientLeaves(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cs := e.mcp(t, alice)
	id := e.createRun(t, alice, "r")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "wait_for_run", Arguments: map[string]any{"id": id.String(), "timeout_seconds": 50}})
	g.Expect(err).To(HaveOccurred())
	cs.Close()
	closed := make(chan struct{})
	go func() {
		e.srv.Close() // returns once every request handler has
		close(closed)
	}()
	g.Eventually(closed, 5*time.Second).Should(BeClosed())
}

func TestMCPOutputIsLimited(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	cs := e.mcp(t, alice)
	args := startArgs("r")
	args["prompt"] = strings.Repeat("p", 90_000)
	started, _ := call(t, cs, "start_run", args)
	id := uuid.MustParse(started["id"].(string))
	e.transition(t, id, run.StatusRunning)
	long := strings.Repeat("é", 200_000)
	e.harnessOutput(t, id, fmt.Sprintf(`{"type":"result","subtype":"success","result":%q}`, long))
	for range 30 {
		e.harnessOutput(t, id, fmt.Sprintf(`{"type":"user","text":%q}`, long))
	}
	if _, err := e.st.TransitionRun(context.Background(), id, run.StatusFailed, long); err != nil {
		t.Fatal(err)
	}

	got, _ := call(t, cs, "get_run", map[string]any{"id": id.String()})
	g.Expect(got["final_message"]).To(And(HavePrefix("éé"), HaveSuffix("é... [cut, 400000 bytes in total]")))
	list, _ := call(t, cs, "list_runs", nil)
	for _, out := range []map[string]any{got, list} {
		b, _ := json.Marshal(out)
		g.Expect(len(b)).To(BeNumerically("<", 25_000))
	}

	all, err := e.st.RunEvents(context.Background(), id, 0, "", 1000)
	g.Expect(err).NotTo(HaveOccurred())
	var ids []float64
	page := map[string]any{"next_after": 0, "has_more": true}
	for page["has_more"] == true {
		page, _ = call(t, cs, "get_run_events", map[string]any{"id": id.String(), "after": page["next_after"], "limit": 50})
		b, _ := json.Marshal(page)
		g.Expect(len(b)).To(BeNumerically("<", 30_000))
		for _, ev := range page["events"].([]any) {
			ids = append(ids, ev.(map[string]any)["id"].(float64))
		}
	}
	g.Expect(ids).To(HaveLen(len(all)), "lost or repeated events")
	for i, ev := range all {
		g.Expect(ids[i]).To(BeEquivalentTo(ev.ID))
	}
	page, _ = call(t, cs, "get_run_events", map[string]any{"id": id.String(), "kind": "lifecycle", "limit": 2})
	g.Expect(page["events"]).To(HaveLen(2))
	g.Expect(page).To(HaveKeyWithValue("has_more", true))
}

func TestMCPNeedsToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	for token, want := range map[string]int{"": http.StatusUnauthorized, "nope": http.StatusUnauthorized, alice: http.StatusOK} {
		t.Run(token, func(t *testing.T) {
			g := NewWithT(t)
			req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			g.Expect(err).NotTo(HaveOccurred())
			resp.Body.Close()
			g.Expect(resp.StatusCode).To(Equal(want))
		})
	}
}
