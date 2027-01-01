package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"terrarium/internal/credentials"
	"terrarium/internal/harness"
	"terrarium/internal/run"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

var sessionKey = []byte("test-session-key")

type env struct {
	a     *Activities
	st    *store.Store
	fleet *testutil.Fleet
}

func newEnv(t *testing.T) env {
	t.Helper()
	st := testutil.NewStore(t)
	fleet := testutil.NewFleet()
	return env{st: st, fleet: fleet, a: &Activities{
		Store:        st,
		Sandboxes:    fleet,
		NewClient:    func(endpoint, token string) SandboxAPI { return fleet.Client(endpoint, token) },
		Gateway:      harness.Gateway{URL: "http://gateway:8080", ProxyHost: "gateway:3128"},
		SessionKey:   sessionKey,
		PollInterval: 2 * time.Millisecond,
		StopGrace:    30 * time.Millisecond,
	}}
}

// agentRuns makes the agent command run prog; other commands exit 0.
func (e env) agentRuns(prog testutil.Program) {
	e.fleet.Program = func(_ uuid.UUID, req sandboxclient.CommandRequest) testutil.Program {
		if req.ID == agentCommand {
			return prog
		}
		return nil
	}
}

// do executes one activity attempt; cancelling ctx is what a stopping worker does to it.
func (e env) do(ctx context.Context, activity any, result any, args ...any) error {
	ae := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
	ae.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
	ae.RegisterActivity(activity)
	v, err := ae.ExecuteActivity(activity, args...)
	if err != nil || result == nil {
		return err
	}
	return v.Get(result)
}

// provisioned creates a run and takes it to the point where the agent can start.
func (e env) provisioned(t *testing.T, spec run.Spec) uuid.UUID {
	t.Helper()
	id := testutil.CreateRun(t, e.st, spec)
	for _, activity := range []any{e.a.Begin, e.a.Provision} {
		if err := e.do(t.Context(), activity, nil, id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func (e env) runAgent(t *testing.T, id uuid.UUID) Outcome {
	t.Helper()
	var o Outcome
	if err := e.do(t.Context(), e.a.RunAgent, &o, id); err != nil {
		t.Fatal(err)
	}
	return o
}

// output lists the stored agent output: the event type for harness events, otherwise the text.
func output(t *testing.T, st *store.Store, id uuid.UUID) []string {
	t.Helper()
	var out []string
	for _, e := range testutil.MustEvents(t, st, id) {
		p := testutil.Payload(e)
		switch e.Kind {
		case store.EventHarness:
			out = append(out, p["event"].(map[string]any)["type"].(string))
		case store.EventStderr:
			out = append(out, p["line"].(string))
		case store.EventSystem:
			out = append(out, p["message"].(string))
		}
	}
	return out
}

func TestBegin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude))
	begin := func(t *testing.T, id uuid.UUID) time.Duration {
		t.Helper()
		var timeout time.Duration
		if err := e.do(t.Context(), e.a.Begin, &timeout, id); err != nil {
			t.Fatal(err)
		}
		return timeout
	}
	g := NewWithT(t)
	for range 2 { // the second call is a retry after the first one committed
		g.Expect(begin(t, id)).To(Equal(time.Hour))
		g.Expect(testutil.MustRun(t, e.st, id).Status).To(Equal(run.StatusRunning))
	}
	g.Expect(testutil.MustEvents(t, e.st, id)).To(HaveLen(2), "created and running, once each")
	gr, err := e.st.GatewayRunBySecretHash(t.Context(), credentials.Hash(credentials.GatewaySecret(sessionKey, id.String())))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(gr.ID).To(Equal(id))

	cancelled := testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude))
	_, err = e.st.CancelRun(t.Context(), cancelled, "alice")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(begin(t, cancelled)).To(BeZero())
	g.Expect(e.do(t.Context(), e.a.Begin, nil, uuid.New())).NotTo(Succeed(), "unknown run")
}

func TestProvision(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	spec := testutil.Spec(run.HarnessCodex)
	spec.Repo = "octo/hello"
	e.fleet.Runtime = "runc"
	id := e.provisioned(t, spec)
	g.Expect(testutil.MustRun(t, e.st, id).Runtime).To(Equal("runc"))
	e.fleet.Runtime = "runsc" // the worker restarts with another setting
	g.Expect(e.do(t.Context(), e.a.Provision, nil, id)).To(Succeed(), "repeated")
	g.Expect(testutil.MustRun(t, e.st, id).Runtime).To(Equal("runc"), "what the sandbox really uses")
	g.Expect(e.fleet.Count()).To(Equal(1))
	g.Expect(e.fleet.Starts(id)).To(Equal(1), "clones")
	clone, _ := e.fleet.Command(id, cloneCommand)
	g.Expect(clone.Argv).To(ContainElements("https://github.com/octo/hello.git", harness.WorkDir))
	_, ok := e.fleet.File(id, harness.Home+"/.codex/config.toml")
	g.Expect(ok).To(BeTrue(), "codex config")
}

func TestProvisionCloneFails(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	e.fleet.Program = func(uuid.UUID, sandboxclient.CommandRequest) testutil.Program {
		return testutil.Program{testutil.Stderr("Cloning into 'work'\nfatal: repository not found\n"), testutil.Exit(128)}
	}
	spec := testutil.Spec(run.HarnessClaude)
	spec.Repo = "octo/missing"
	id := testutil.CreateRun(t, e.st, spec)
	g.Expect(e.do(t.Context(), e.a.Provision, nil, id)).To(MatchError(ContainSubstring("git clone exited 128: fatal: repository not found")))
}

// The provider reports an error although the container exists: the response was lost.
func TestRemoveSandboxAfterLostCreateResponse(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude))
	e.fleet.AddOrphan(id)
	e.fleet.CreateErr = func(int) error { return errors.New("connection reset") }
	g.Expect(e.do(t.Context(), e.a.Provision, nil, id)).NotTo(Succeed())
	g.Expect(testutil.MustRun(t, e.st, id).Runtime).To(BeEmpty())
	g.Expect(e.fleet.Exists(id)).To(BeTrue())
	for range 2 { // removing a missing sandbox is fine
		g.Expect(e.do(t.Context(), e.a.RemoveSandbox, nil, id)).To(Succeed())
	}
	g.Expect(e.fleet.Exists(id)).To(BeFalse())
}

func TestRunAgent(t *testing.T) {
	t.Parallel()
	big := `{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 600<<10) + `"}]}}`
	reported := `{"type":"result","subtype":"success","result":"No access.\nTERRARIUM_OUTCOME: failed - host is unreachable"}`
	for name, c := range map[string]struct {
		harness string
		prog    testutil.Program
		want    Outcome
		output  []string
	}{
		"claude": {run.HarnessClaude, testutil.Program{
			testutil.Line(testutil.ClaudeInit), testutil.Stderr("warning\n"), testutil.Pause(),
			testutil.Line(testutil.ClaudeMessage), testutil.Line("not json"), testutil.Pause(),
			testutil.Stdout(testutil.ClaudeResult[:40]), testutil.Pause(), testutil.Line(testutil.ClaudeResult[40:]),
		}, succeeded, []string{"system", "warning", "assistant", "not json", "result"}},
		"codex": {run.HarnessCodex, testutil.Program{
			testutil.Line(testutil.CodexThread), testutil.Line(testutil.CodexMessage), testutil.Line(testutil.CodexDone),
		}, succeeded, []string{"thread.started", "item.completed", "turn.completed"}},
		"no newline at the end": {run.HarnessClaude, testutil.Program{testutil.Stdout(testutil.ClaudeResult)}, succeeded, []string{"result"}},
		// More than one 1 MiB chunk, all of it written before the first read.
		"large output": {run.HarnessClaude, testutil.Program{testutil.Line(big), testutil.Line(big), testutil.Line(testutil.ClaudeResult)},
			succeeded, []string{"assistant", "assistant", "result"}},
		"reported failure": {run.HarnessClaude, testutil.Program{testutil.Line(reported)}, failed("agent reported failure: host is unreachable"), []string{"result"}},
		"max steps":        {run.HarnessClaude, testutil.Program{testutil.Line(testutil.ClaudeMaxTurns), testutil.Exit(1)}, failed("max agent steps reached"), []string{"result"}},
		"no result":        {run.HarnessClaude, testutil.Program{testutil.Line(testutil.ClaudeMessage), testutil.Exit(2)}, failed("agent exited 2 without a result"), []string{"assistant"}},
		"bad exit status":  {run.HarnessClaude, testutil.Program{testutil.Line(testutil.ClaudeResult), testutil.Exit(3)}, failed("agent exited 3 after reporting success"), []string{"result"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			e.agentRuns(c.prog)
			id := e.provisioned(t, testutil.Spec(c.harness))
			g.Expect(e.runAgent(t, id)).To(Equal(c.want))
			g.Expect(output(t, e.st, id)).To(ConsistOf(c.output))
			g.Expect(testutil.MustRun(t, e.st, id).Status).To(Equal(run.StatusRunning), "the workflow ends the run")
		})
	}
}

// A worker dies after storing some of the output and another one takes over. In the second case the
// first worker had already stored the agent's result.
func TestRunAgentReattaches(t *testing.T) {
	t.Parallel()
	first := int64(len(testutil.ClaudeInit) + 1)
	for name, diesAt := range map[string]int64{
		"mid-run":          first,
		"after the result": first + int64(len(testutil.ClaudeMessage)+len(testutil.ClaudeResult)+2),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			e.agentRuns(testutil.Program{
				testutil.Line(testutil.ClaudeInit), testutil.Stderr("one\n"), testutil.Pause(), testutil.Pause(),
				testutil.Line(testutil.ClaudeMessage), testutil.Stderr("two\n"), testutil.Line(testutil.ClaudeResult),
			})
			id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
			ctx, die := context.WithCancel(t.Context())
			e.fleet.OnLogs = func(_ context.Context, _ uuid.UUID, _, stream string, offset int64) {
				if stream == "stdout" && offset == diesAt {
					die()
				}
			}
			g.Expect(e.do(ctx, e.a.RunAgent, nil, id)).NotTo(Succeed(), "first worker")
			g.Expect(testutil.MustRun(t, e.st, id).Output.Stdout).To(Equal(diesAt))

			g.Expect(e.runAgent(t, id)).To(Equal(succeeded))
			g.Expect(e.fleet.Starts(id)).To(Equal(1), "processes started")
			g.Expect(output(t, e.st, id)).To(ConsistOf("system", "one", "assistant", "two", "result"))
		})
	}
}

func TestRunAgentSandboxLost(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	e.agentRuns(testutil.Program{testutil.Line(testutil.ClaudeInit), testutil.WaitSignal(false)})
	id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
	e.fleet.OnLogs = func(_ context.Context, id uuid.UUID, _, _ string, offset int64) {
		if offset > 0 {
			e.fleet.Lose(id)
		}
	}
	g.Expect(e.runAgent(t, id)).To(Equal(failed("sandbox lost")))
}

func TestRunAgentSpendingLimits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tokens int64
		cost   float64
		limit  float64
		reason string
	}{
		"tokens":                     {1_000_000, 0, 2, "token budget exhausted"},
		"cost":                       {1, 2, 2, "cost limit of $2.00 reached"},
		"created before cost limits": {0, 0, 0, "no cost limit set: created before cost limits existed, start a new run"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			e.agentRuns(testutil.Program{testutil.Line(testutil.ClaudeInit), testutil.WaitSignal(false)})
			spec := testutil.Spec(run.HarnessClaude)
			spec.Limits.CostUSD = c.limit
			id := e.provisioned(t, spec)
			_, err := e.st.AddUsage(t.Context(), id, c.tokens, c.cost, true)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(e.runAgent(t, id)).To(Equal(failed(c.reason)))
			cmd, _ := e.fleet.Command(id, agentCommand)
			g.Expect(cmd.Signals).To(Equal([]string{"TERM"}))
		})
	}
}

func TestStopAgent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ignoreTerm bool
		signals    []string
	}{
		"term":             {false, []string{"TERM"}},
		"kill after grace": {true, []string{"TERM", "KILL"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			e.agentRuns(testutil.Program{testutil.Line(testutil.ClaudeInit), testutil.WaitSignal(c.ignoreTerm)})
			id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
			outcome := make(chan Outcome, 1)
			go func() { outcome <- e.runAgent(t, id) }()
			g.Eventually(func() int { return e.fleet.Starts(id) }, 5*time.Second).Should(Equal(1))
			start := time.Now()
			g.Expect(e.do(t.Context(), e.a.StopAgent, nil, id)).To(Succeed())
			if c.ignoreTerm {
				g.Expect(time.Since(start)).To(BeNumerically(">=", e.a.StopGrace))
			}
			g.Eventually(outcome, 5*time.Second).Should(Receive(HaveField("Status", run.StatusFailed)))
			g.Expect(output(t, e.st, id)).To(ConsistOf("system"), "output before the stop is kept")
			cmd, _ := e.fleet.Command(id, agentCommand)
			g.Expect(cmd.Signals).To(Equal(c.signals))
		})
	}
}

func TestFinishKeepsTheFirstOutcome(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
	for _, o := range []Outcome{succeeded, succeeded, failed("late")} {
		g.Expect(e.do(t.Context(), e.a.Finish, nil, id, o)).To(Succeed())
	}
	g.Expect(testutil.MustRun(t, e.st, id)).To(And(HaveField("Status", run.StatusSucceeded), HaveField("Error", "")))
	var last map[string]string
	events := testutil.MustEvents(t, e.st, id)
	g.Expect(json.Unmarshal(events[len(events)-1].Payload, &last)).To(Succeed())
	g.Expect(last).To(Equal(map[string]string{"status": "succeeded", "message": "agent finished"}))
}
