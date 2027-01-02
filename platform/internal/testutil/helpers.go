package testutil

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"terrarium/internal/run"
	"terrarium/internal/store"
)

// Harness output captured from the spikes (Claude Code 2.1.296, Codex 0.162.1), trimmed. Same
// samples as internal/harness/harness_test.go.
const (
	ClaudeSessionID = "be35dd33-1b7b-415f-865d-7ad0fe2e22ab"
	ClaudeInit      = `{"type":"system","subtype":"init","cwd":"/home/agent","session_id":"be35dd33-1b7b-415f-865d-7ad0fe2e22ab","tools":["Bash"]}`
	ClaudeMessage   = `{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]},"session_id":"be35dd33"}`
	ClaudeResult    = `{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":3,"session_id":"be35dd33-1b7b-415f-865d-7ad0fe2e22ab","usage":{"input_tokens":4,"output_tokens":272,"cache_read_input_tokens":100,"cache_creation_input_tokens":10}}`
	ClaudeMaxTurns  = `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":50,"session_id":"be35dd33-1b7b-415f-865d-7ad0fe2e22ab","usage":{}}`

	CodexThreadID = "01a12548-5ca3-7e01-b3c4-f15ef9754926"
	CodexThread   = `{"type":"thread.started","thread_id":"01a12548-5ca3-7e01-b3c4-f15ef9754926"}`
	CodexMessage  = `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"41"}}`
	CodexDone     = `{"type":"turn.completed","usage":{"input_tokens":22526,"cached_input_tokens":9600,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":0}}`
)

func Logger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// Spec returns a minimal frozen spec for harness h with generous limits.
func Spec(h string) run.Spec {
	return run.Spec{
		Harness: h,
		Sandbox: "default",
		Image:   "terrarium-agent:test",
		Limits:  run.Limits{MaxAgentSteps: 10, TokenBudget: 1_000_000, CostUSD: 2, TTLSeconds: 3600},
	}
}

// CreateRun inserts a queued run.
func CreateRun(t testing.TB, st *store.Store, spec run.Spec) uuid.UUID {
	t.Helper()
	r, err := st.CreateRun(context.Background(), store.NewRun{Owner: "alice", Name: "test run", Prompt: "say ok", Spec: spec, RequestHash: []byte("h")})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	return r.ID
}

func MustRun(t testing.TB, st *store.Store, id uuid.UUID) store.Run {
	t.Helper()
	r, err := st.GetRun(context.Background(), id)
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	return r
}

func MustEvents(t testing.TB, st *store.Store, id uuid.UUID) []store.RunEvent {
	t.Helper()
	ev, err := st.RunEvents(context.Background(), id, 0, "", 10000)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	return ev
}

// Payload decodes an event payload.
func Payload(e store.RunEvent) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(e.Payload, &m)
	return m
}
