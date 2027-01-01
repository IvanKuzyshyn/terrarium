package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"terrarium/internal/credentials"
	"terrarium/internal/gateway"
	"terrarium/internal/harness"
	"terrarium/internal/run"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

var sessionKey = []byte("test-session-key")

type env struct {
	a      *Activities
	st     *store.Store
	fleet  *testutil.Fleet
	bucket *testutil.Bucket
}

func newEnv(t *testing.T) env {
	t.Helper()
	st := testutil.NewStore(t)
	fleet := testutil.NewFleet()
	bucket := &testutil.Bucket{}
	homes := t.TempDir()
	fleet.Home = func(id uuid.UUID) string {
		home := filepath.Join(homes, id.String())
		_ = os.Mkdir(home, 0o755)
		return home
	}
	return env{st: st, fleet: fleet, bucket: bucket, a: &Activities{
		Store:        st,
		Sandboxes:    fleet,
		Snapshots:    bucket,
		NewClient:    func(endpoint, token string) SandboxAPI { return fleet.Client(endpoint, token) },
		Gateway:      harness.Gateway{URL: "http://gateway:8080", ProxyHost: "gateway:3128"},
		SessionKey:   sessionKey,
		PollInterval: 2 * time.Millisecond,
		StopGrace:    30 * time.Millisecond,

		SnapshotSlots: make(chan struct{}, 1),
		Limits:        store.Limits{MaxRuns: 100, DailyUSD: 100},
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

const answer = `{"status":"succeeded","summary":"Done.","answer":"ok"}`

// submit is what submit-result does to the sandbox.
func submit(result string) testutil.Program {
	return testutil.Program{testutil.WriteFile(run.ResultPath, result)}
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

// A run that has to wait stays queued, and its time does not start.
func TestBeginWaitsInTheQueue(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	e.a.Limits = store.Limits{MaxRuns: 1, DailyUSD: 10}
	first, second := testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude)), testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude))
	g.Expect(e.do(t.Context(), e.a.Begin, nil, first)).To(Succeed())
	err := e.do(t.Context(), e.a.Begin, nil, second)
	var app *temporal.ApplicationError
	g.Expect(errors.As(err, &app)).To(BeTrue())
	g.Expect(app.NonRetryable()).To(BeFalse())
	g.Expect(app.NextRetryDelay()).To(Equal(queueInterval))
	g.Expect(testutil.MustRun(t, e.st, second)).To(And(HaveField("Status", run.StatusQueued), HaveField("StartedAt", BeNil())))

	// A worker lost the answer for the first: the next attempt goes on with the slot it has.
	var timeout time.Duration
	g.Expect(e.do(t.Context(), e.a.Begin, &timeout, first)).To(Succeed())
	g.Expect(timeout).To(Equal(time.Hour))

	// The workflow of the first is gone, and the reconciler gives its slot to the next.
	r := &Reconciler{Store: e.st, Sandboxes: e.fleet, Runs: &fakeRuns{open: map[uuid.UUID]bool{first: false, second: true}}, Log: testutil.Logger()}
	r.Reconcile(t.Context())
	_, err = e.st.Pool().Exec(t.Context(), `UPDATE runs SET cost_usd = 10 WHERE id = $1`, first)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.do(t.Context(), e.a.Begin, &timeout, second)).To(Succeed())
	g.Expect(timeout).To(BeZero(), "the workflow ends with the run")
	g.Expect(testutil.MustRun(t, e.st, second)).To(And(HaveField("Status", run.StatusFailed), HaveField("Error", HavePrefix("daily limit of $10.00"))))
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
	g.Expect(clone.Argv).NotTo(ContainElement("--depth"), "the agent would take the last commit for the whole history")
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
			testutil.WriteFile(run.ResultPath, answer),
		}, succeeded, []string{"system", "warning", "assistant", "not json", "result"}},
		"codex": {run.HarnessCodex, testutil.Program{
			testutil.Line(testutil.CodexThread), testutil.Line(testutil.CodexMessage), testutil.Line(testutil.CodexDone),
			testutil.WriteFile(run.ResultPath, answer),
		}, succeeded, []string{"thread.started", "item.completed", "turn.completed"}},
		"no newline at the end": {run.HarnessClaude, testutil.Program{testutil.WriteFile(run.ResultPath, answer), testutil.Stdout(testutil.ClaudeResult)}, succeeded, []string{"result"}},
		// More than one 1 MiB chunk, all of it written before the first read.
		"large output": {run.HarnessClaude, testutil.Program{testutil.WriteFile(run.ResultPath, answer), testutil.Line(big), testutil.Line(big), testutil.Line(testutil.ClaudeResult)},
			succeeded, []string{"assistant", "assistant", "result"}},
		"max steps":     {run.HarnessClaude, testutil.Program{testutil.Line(testutil.ClaudeMaxTurns), testutil.Exit(1)}, failed("max agent steps reached"), []string{"result"}},
		"not submitted": {run.HarnessClaude, testutil.Program{testutil.Line(testutil.ClaudeResult)}, failed("agent exited 0 without submitting a result"), []string{"result"}},
		"crashed":       {run.HarnessClaude, testutil.Program{testutil.Line(testutil.ClaudeMessage), testutil.Exit(2)}, failed("agent exited 2 without submitting a result"), []string{"assistant"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			e.agentRuns(c.prog)
			id := e.provisioned(t, testutil.Spec(c.harness))
			g.Expect(e.runAgent(t, id)).To(Equal(c.want))
			g.Expect(output(t, e.st, id)).To(ConsistOf(c.output))
			if c.want == succeeded {
				g.Expect(testutil.MustRun(t, e.st, id)).To(And(HaveField("Status", run.StatusSucceeded), HaveField("Result.Answer", "ok")))
			} else {
				g.Expect(testutil.MustRun(t, e.st, id).Status).To(Equal(run.StatusRunning), "the workflow ends the run")
			}
		})
	}
}

func TestRunAgentResult(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		prog   testutil.Program
		want   Outcome
		result *run.Result
	}{
		"failed": {submit(`{"status":"failed","summary":"No access."}`), failed("agent reported failure: No access."),
			&run.Result{Status: "failed", Summary: "No access."}},
		"needs input": {submit(`{"status":"needs_input","summary":"Which database?"}`), Outcome{run.StatusNeedsInput, "agent submitted its result"},
			&run.Result{Status: "needs_input", Summary: "Which database?"}},
		"the last submission counts": {slices.Concat(submit(`{"status":"failed","summary":"No access."}`), submit(answer)), succeeded,
			&run.Result{Status: "succeeded", Summary: "Done.", Answer: "ok"}},
		"crash afterwards": {append(submit(answer), testutil.Line(testutil.ClaudeMaxTurns), testutil.Exit(1)), succeeded,
			&run.Result{Status: "succeeded", Summary: "Done.", Answer: "ok"}},
		// The file can be written without submit-result.
		"invalid":   {submit(`{"status":"succeeded","summary":"Done.","html":"<b>"}`), failed("agent submitted an invalid result: "), nil},
		"too large": {submit(strings.Repeat(" ", run.MaxResultBytes) + answer), failed("agent submitted an invalid result: "), nil},
		"no repository": {submit(`{"status":"succeeded","summary":"Done.","pull_request":{"number":1}}`),
			failed("agent submitted an invalid result: pull_request is not possible, because this run has no repository"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			e.agentRuns(c.prog)
			id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
			got := e.runAgent(t, id)
			g.Expect(got).To(And(HaveField("Status", c.want.Status), HaveField("Reason", HavePrefix(c.want.Reason))))
			g.Expect(testutil.MustRun(t, e.st, id).Result).To(Equal(c.result))
			g.Expect(e.do(t.Context(), e.a.Finish, nil, id, failed("timed out"))).To(Succeed())
			if c.result != nil {
				g.Expect(testutil.MustRun(t, e.st, id).Status).To(Equal(c.want.Status), "a result outlives a stop")
			}
		})
	}
}

// The worker asks the real gateway, which asks a fake GitHub. The result is written without submit-result,
// so nothing has checked it before.
func TestRunAgentChecksPullRequest(t *testing.T) {
	t.Parallel()
	const draft = `{"state":"open","draft":true,"head":{"ref":"terrarium/%s/fix","sha":"abc123","repo":{"full_name":"octo/hello"}}}`
	for name, c := range map[string]struct {
		status int
		pr     string
		want   Outcome
		retry  string // error of the attempt, which Temporal repeats
	}{
		"draft":   {200, draft, succeeded, ""},
		"ready":   {200, strings.Replace(draft, "true", "false", 1), failed("agent submitted an invalid result: pull request #12: it is not a draft"), ""},
		"missing": {404, "", failed("agent submitted an invalid result: pull request #12: it does not exist in this run's repository"), ""},
		"down":    {502, "", Outcome{}, "pull request #12 could not be checked: GitHub answered 502"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			spec := testutil.Spec(run.HarnessClaude)
			spec.Repo = "octo/hello"
			var id uuid.UUID
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				if c.pr != "" {
					fmt.Fprintf(w, c.pr, id)
				}
			}))
			defer github.Close()
			token := filepath.Join(t.TempDir(), "token")
			g.Expect(os.WriteFile(token, []byte("t"), 0o600)).To(Succeed())
			gw := httptest.NewServer((&gateway.Gateway{Store: e.st, GitHubTokenFile: token, GitHubAPIBaseURL: github.URL, GitHubRepos: run.Repos{"octo/hello"}}).Handler())
			defer gw.Close()
			e.a.Gateway.URL = gw.URL
			e.agentRuns(submit(`{"status":"succeeded","summary":"Done.","pull_request":{"number":12}}`))
			id = e.provisioned(t, spec)

			if c.retry != "" {
				g.Expect(e.do(t.Context(), e.a.RunAgent, nil, id)).To(MatchError(ContainSubstring(c.retry)))
				c.status, c.pr = 200, draft // GitHub is back
				g.Expect(e.runAgent(t, id)).To(Equal(succeeded))
			} else {
				g.Expect(e.runAgent(t, id)).To(Equal(c.want))
			}
			if c.want.Status != run.StatusFailed {
				g.Expect(testutil.MustRun(t, e.st, id).Result.PullRequest).To(Equal(&run.PullRequest{Number: 12, CheckedCommit: "abc123",
					CheckedBranch: run.BranchPrefix(id.String()) + "fix"}))
			}
		})
	}
}

// The worker stored the result, but died before Temporal learned about it. The next attempt must not
// depend on the sandbox.
func TestRunAgentAfterTheResultWasStored(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	e.agentRuns(submit(`{"status":"failed","summary":"No access."}`))
	id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
	first := e.runAgent(t, id)
	stored := testutil.MustRun(t, e.st, id)
	e.fleet.Lose(id)
	g.Expect(e.runAgent(t, id)).To(Equal(first))
	g.Expect(testutil.MustRun(t, e.st, id)).To(Equal(stored))
}

// A result submitted before the run is stopped counts, and the stop cannot interrupt its collection.
func TestRunAgentStoppedAfterSubmitting(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	e.agentRuns(append(submit(answer), testutil.Line(testutil.ClaudeInit), testutil.WaitSignal(false)))
	id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
	_, err := e.st.AddUsage(t.Context(), id, 1, 2, true)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.runAgent(t, id)).To(Equal(succeeded))
	cmd, _ := e.fleet.Command(id, agentCommand)
	g.Expect(cmd.Signals).To(Equal([]string{"TERM"}))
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
				testutil.WriteFile(run.ResultPath, answer),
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
	for _, o := range []Outcome{failed("boom"), failed("boom"), {run.StatusCancelled, "late"}} {
		g.Expect(e.do(t.Context(), e.a.Finish, nil, id, o)).To(Succeed())
	}
	g.Expect(testutil.MustRun(t, e.st, id)).To(And(HaveField("Status", run.StatusFailed), HaveField("Error", "boom")))
	var last map[string]string
	events := testutil.MustEvents(t, e.st, id)
	g.Expect(json.Unmarshal(events[len(events)-1].Payload, &last)).To(Succeed())
	g.Expect(last).To(Equal(map[string]string{"status": "failed", "message": "boom"}))
}
