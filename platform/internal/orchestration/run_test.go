package orchestration

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"terrarium/internal/run"
)

var succeeded = Outcome{run.StatusSucceeded, "agent submitted its result"}

// runEnv runs RunWorkflow with mocked activities and records the order they start in.
type runEnv struct {
	*testsuite.TestWorkflowEnvironment
	calls   []string
	outcome *Outcome
}

func newRunEnv() *runEnv {
	e := &runEnv{TestWorkflowEnvironment: (&testsuite.WorkflowTestSuite{}).NewTestWorkflowEnvironment()}
	e.RegisterActivity(&Activities{})
	e.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, _ converter.EncodedValues) {
		e.calls = append(e.calls, info.ActivityType.Name)
	})
	return e
}

func (e *runEnv) mock(name string, result ...any) *testsuite.MockCallWrapper {
	args := []any{mock.Anything, mock.Anything}
	if name == "Finish" || name == "GiveUpSnapshot" {
		args = append(args, mock.Anything)
	}
	return e.OnActivity(name, args...).Run(func(args mock.Arguments) {
		if name == "Finish" {
			o := args.Get(2).(Outcome)
			e.outcome = &o
		}
	}).Return(result...)
}

func (e *runEnv) run(g *WithT, begin time.Duration) {
	e.mock("Begin", begin, nil)
	e.mock("Configure", begin, nil)
	e.mock("Setup", nil)
	e.mock("Finish", nil)
	e.mock("SaveSnapshot", nil)
	e.mock("RemoveSandbox", nil)
	e.ExecuteWorkflow(RunWorkflow, uuid.New())
	g.Expect(e.IsWorkflowCompleted()).To(BeTrue())
	g.Expect(e.GetWorkflowError()).NotTo(HaveOccurred())
}

func TestRunWorkflowOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		provision, agent error
		outcome          Outcome
		want             Outcome
		calls            []string
	}{
		"success": {outcome: succeeded, want: succeeded, calls: []string{"Begin", "Configure", "Provision", "Setup", "RunAgent", "Finish", "SaveSnapshot", "RemoveSandbox"}},
		"agent failed": {outcome: failed("boom"), want: failed("boom"),
			calls: []string{"Begin", "Configure", "Provision", "Setup", "RunAgent", "Finish", "SaveSnapshot", "RemoveSandbox"}},
		"provisioning failed": {provision: temporal.NewNonRetryableApplicationError("no such repo", "", nil),
			want: failed("provisioning failed: no such repo"), calls: []string{"Begin", "Configure", "Provision", "Finish", "SaveSnapshot", "RemoveSandbox"}},
		"provisioning keeps failing": {provision: errors.New("docker is down"),
			want: failed("provisioning failed: docker is down"), calls: []string{"Begin", "Configure", "Provision", "Provision", "Provision", "Finish", "SaveSnapshot", "RemoveSandbox"}},
		"collecting keeps failing": {agent: errors.New("sandboxd is stuck"),
			want:  failed("running the agent failed: sandboxd is stuck"),
			calls: slices.Concat([]string{"Begin", "Configure", "Provision", "Setup"}, slices.Repeat([]string{"RunAgent"}, 30), []string{"Finish", "SaveSnapshot", "RemoveSandbox"})},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			e := newRunEnv()
			e.mock("Provision", c.provision)
			e.mock("RunAgent", c.outcome, c.agent)
			e.run(g, time.Hour)
			g.Expect(*e.outcome).To(Equal(c.want))
			g.Expect(e.calls).To(Equal(c.calls))
		})
	}
}

func TestRunWorkflowDoesNothingForAnEndedRun(t *testing.T) {
	g := NewWithT(t)
	e := newRunEnv()
	e.run(g, 0)
	g.Expect(e.calls).To(Equal([]string{"Begin"}))
}

func TestRunWorkflowStopsTheAgent(t *testing.T) {
	const timeout = time.Hour
	cancelled := Outcome{run.StatusCancelled, "cancelled"}
	timedOut := failed("timed out after 1h0m0s")
	for name, c := range map[string]struct {
		cancelAfter time.Duration // 0: never
		agentTakes  time.Duration
		outcome     Outcome
		want        Outcome
		stops       bool
		endsWithin  time.Duration
	}{
		"cancelled": {time.Minute, 65 * time.Second, failed("agent exited 143 without a result"), cancelled, true, 66 * time.Second},
		"timed out": {0, timeout + 5*time.Second, failed("agent exited 143 without a result"), timedOut, true, timeout + 6*time.Second},
		// RunAgent has already ended the run with the result, so this outcome changes nothing.
		"submitted before being stopped":  {time.Minute, 61 * time.Second, succeeded, cancelled, true, 62 * time.Second},
		"output cannot be collected":      {time.Minute, 50 * time.Minute, succeeded, cancelled, true, time.Minute + drainTimeout + time.Second},
		"finished before the timer fires": {0, timeout - time.Second, succeeded, succeeded, false, timeout},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			e := newRunEnv()
			e.mock("Provision", nil)
			e.mock("RunAgent", c.outcome, nil).After(c.agentTakes)
			e.mock("StopAgent", nil)
			if c.cancelAfter > 0 {
				e.RegisterDelayedCallback(e.CancelWorkflow, c.cancelAfter)
			}
			start := e.Now()
			e.run(g, timeout)
			g.Expect(*e.outcome).To(Equal(c.want))
			want := []string{"Begin", "Configure", "Provision", "Setup", "RunAgent", "Finish", "SaveSnapshot", "RemoveSandbox"}
			if c.stops {
				want = slices.Insert(want, 5, "StopAgent")
			}
			g.Expect(e.calls).To(Equal(want))
			g.Expect(e.Now().Sub(start)).To(BeNumerically("<=", c.endsWithin))
		})
	}
}

func TestRunWorkflowCancelledBeforeTheAgentStarts(t *testing.T) {
	g := NewWithT(t)
	e := newRunEnv()
	e.mock("Provision", nil).After(time.Minute)
	e.RegisterDelayedCallback(e.CancelWorkflow, time.Second)
	e.run(g, time.Hour)
	g.Expect(e.outcome.Status).To(Equal(run.StatusCancelled))
	g.Expect(e.calls).NotTo(ContainElement("RunAgent"))
	g.Expect(e.calls).To(ContainElements("SaveSnapshot", "RemoveSandbox"))
}

func TestRunWorkflowRetriesTheCleanup(t *testing.T) {
	g := NewWithT(t)
	e := newRunEnv()
	e.mock("Provision", nil)
	e.mock("RunAgent", succeeded, nil)
	e.mock("RemoveSandbox", errors.New("docker is down")).Times(9) // the test suite gives up after 10 attempts
	e.run(g, time.Hour)
	removals := slices.DeleteFunc(e.calls, func(s string) bool { return s != "RemoveSandbox" })
	g.Expect(removals).To(HaveLen(10))
}

// The run has visibly ended before the first attempt, and its sandbox is not kept forever.
func TestRunWorkflowGivesUpTheSnapshot(t *testing.T) {
	g := NewWithT(t)
	e := newRunEnv()
	e.mock("Provision", nil)
	e.mock("RunAgent", succeeded, nil)
	e.mock("SaveSnapshot", errors.New("storage is down"))
	var reason string
	e.OnActivity("GiveUpSnapshot", mock.Anything, mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) { reason = args.String(2) }).Return(nil)
	start := e.Now()
	e.run(g, time.Hour)
	g.Expect(*e.outcome).To(Equal(succeeded))
	g.Expect(reason).To(Equal("storage is down"))
	g.Expect(e.calls[:6]).To(Equal([]string{"Begin", "Configure", "Provision", "Setup", "RunAgent", "Finish"}))
	g.Expect(e.calls[len(e.calls)-3:]).To(Equal([]string{"SaveSnapshot", "GiveUpSnapshot", "RemoveSandbox"}))
	g.Expect(e.Now().Sub(start)).To(BeNumerically("<=", snapshotTimeout))
}

func TestRunWorkflowConfigures(t *testing.T) {
	for name, c := range map[string]struct {
		err      error
		want     Outcome
		attempts int
	}{
		"invalid file":   {temporal.NewNonRetryableApplicationError("line 1: wrong", "", nil), failed("line 1: wrong"), 1},
		"GitHub is down": {errors.New("GitHub is unreachable"), failed("GitHub is unreachable"), 10},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			e := newRunEnv()
			e.mock("Configure", time.Duration(0), c.err)
			start := e.Now()
			e.run(g, time.Hour)
			g.Expect(*e.outcome).To(Equal(c.want))
			g.Expect(e.calls).To(Equal(slices.Concat([]string{"Begin"}, slices.Repeat([]string{"Configure"}, c.attempts), []string{"Finish", "SaveSnapshot", "RemoveSandbox"})))
			g.Expect(e.Now().Sub(start)).To(BeNumerically("<", 2*time.Minute))
		})
	}

	g := NewWithT(t)
	e := newRunEnv()
	e.mock("Configure", 2*time.Minute, nil) // of the sandbox that the file chooses
	e.mock("Provision", nil)
	e.mock("RunAgent", succeeded, nil).After(time.Hour)
	e.mock("StopAgent", nil)
	e.run(g, time.Hour)
	g.Expect(*e.outcome).To(Equal(failed("timed out after 2m0s")))

	e = newRunEnv()
	e.mock("Configure", time.Hour, nil).After(20 * time.Second)
	e.RegisterDelayedCallback(e.CancelWorkflow, time.Second)
	e.run(g, time.Hour)
	g.Expect(e.outcome.Status).To(Equal(run.StatusCancelled))
	g.Expect(e.calls).NotTo(ContainElement("Provision"))
}
