package orchestration

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/run"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/testutil"
)

// setUpBy provisions a run with these setup commands, each of which runs its program.
func (e env) setUpBy(t *testing.T, commands []string, progs ...testutil.Program) uuid.UUID {
	t.Helper()
	e.fleet.Program = func(_ uuid.UUID, req sandboxclient.CommandRequest) testutil.Program {
		for i, c := range commands {
			if req.Argv[len(req.Argv)-1] == c {
				return progs[i]
			}
		}
		return nil
	}
	spec := testutil.Spec(run.HarnessClaude)
	spec.Setup = commands
	return e.provisioned(t, spec)
}

func TestSetup(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := e.setUpBy(t, []string{"one", "two"},
		testutil.Program{testutil.Line("out"), testutil.Pause(), testutil.Stderr("warning\n")},
		// What looks like an event of the agent must not become one.
		testutil.Program{testutil.Line(testutil.ClaudeInit)})
	g.Expect(e.do(t.Context(), e.a.Setup, nil, id)).To(Succeed())
	events := []string{"setup command 1 of 2: one", "out", "warning", "setup command 2 of 2: two", testutil.ClaudeInit}
	g.Expect(output(t, e.st, id)).To(Equal(events))
	g.Expect(testutil.MustRun(t, e.st, id).Output.Stdout).To(BeZero(), "the agent has not started")
	cmd, _ := e.fleet.Command(id, "setup-1")
	g.Expect(cmd.Argv).To(Equal([]string{"bash", "-e", "-o", "pipefail", "-c", "one"}))

	g.Expect(e.do(t.Context(), e.a.Setup, nil, id)).To(Succeed(), "the answer was lost")
	g.Expect(output(t, e.st, id)).To(Equal(events))
	g.Expect(e.fleet.Starts(id)).To(Equal(2))
}

func TestSetupFails(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		prog testutil.Program
		says string
	}{
		"with a reason": {testutil.Program{testutil.Stderr("npm notice\nnpm error 404\n"), testutil.Exit(3)}, "setup command 1 of 2 exited 3: npm error 404"},
		"silently":      {testutil.Program{testutil.Exit(1)}, "setup command 1 of 2 exited 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			id := e.setUpBy(t, []string{"one", "two"}, c.prog, nil)
			for range 2 { // the second attempt is for a lost answer
				err := e.do(t.Context(), e.a.Setup, nil, id)
				g.Expect(err).To(HaveOccurred())
				g.Expect(message(err)).To(Equal(c.says))
			}
			g.Expect(e.fleet.Starts(id)).To(Equal(1), "no other command runs")
		})
	}
}

// A worker dies while the second command runs, after storing a part of its output.
func TestSetupReattaches(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := e.setUpBy(t, []string{"one", "two", "three"}, testutil.Program{testutil.Line("a")},
		testutil.Program{testutil.Line("b"), testutil.Pause(), testutil.Pause(), testutil.Line("c")}, testutil.Program{testutil.Line("d")})
	ctx, die := context.WithCancel(t.Context())
	e.fleet.OnLogs = func(_ context.Context, _ uuid.UUID, command, stream string, offset int64) {
		if command == "setup-2" && stream == "stdout" && offset > 0 {
			die()
		}
	}
	g.Expect(e.do(ctx, e.a.Setup, nil, id)).NotTo(Succeed(), "first worker")
	g.Expect(e.do(t.Context(), e.a.Setup, nil, id)).To(Succeed())
	g.Expect(output(t, e.st, id)).To(Equal([]string{"setup command 1 of 3: one", "a", "setup command 2 of 3: two", "b", "c", "setup command 3 of 3: three", "d"}))
	g.Expect(e.fleet.Starts(id)).To(Equal(3))
}

func TestSetupSandboxLost(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := e.setUpBy(t, []string{"one"}, testutil.Program{testutil.WaitSignal(false)})
	e.fleet.OnLogs = func(_ context.Context, id uuid.UUID, _, _ string, _ int64) { e.fleet.Lose(id) }
	err := e.do(t.Context(), e.a.Setup, nil, id)
	g.Expect(err).To(HaveOccurred())
	g.Expect(message(err)).To(Equal("sandbox lost"))
}

// A follow-up runs the setup commands again, because only the workspace is restored. If they fail, the next
// follow-up still continues the conversation.
func TestSetupInFollowUps(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	spec := testutil.Spec(run.HarnessClaude)
	spec.Setup = []string{"one"}
	first := e.finished(t, spec)

	second := e.followUp(t, first, false)
	e.start(t, second)
	e.fleet.Program = func(uuid.UUID, sandboxclient.CommandRequest) testutil.Program {
		return testutil.Program{testutil.Line("out"), testutil.Exit(1)}
	}
	g.Expect(e.do(t.Context(), e.a.Setup, nil, second)).NotTo(Succeed())
	g.Expect(e.do(t.Context(), e.a.Finish, nil, second, failed("setup command 1 of 1 exited 1"))).To(Succeed())
	g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, second)).To(Succeed())

	e.fleet.Program = nil
	third := e.followUp(t, second, false)
	e.start(t, third)
	g.Expect(testutil.MustRun(t, e.st, third).FollowUp.Inherited).To(Equal(run.InheritedConversation))
	g.Expect(e.do(t.Context(), e.a.Setup, nil, third)).To(Succeed())
	_, ran := e.fleet.Command(third, "setup-1")
	g.Expect(ran).To(BeTrue())
}

func TestRunWorkflowSetup(t *testing.T) {
	for name, c := range map[string]struct {
		setup       error
		takes       time.Duration
		cancelAfter time.Duration
		want        Outcome
		endsWithin  time.Duration
	}{
		"failed":    {setup: temporal.NewNonRetryableApplicationError("setup command 1 of 1 exited 1", "", nil), want: failed("setup command 1 of 1 exited 1"), endsWithin: time.Second},
		"cancelled": {takes: 30 * time.Minute, cancelAfter: time.Minute, want: Outcome{run.StatusCancelled, "cancelled"}, endsWithin: time.Minute + time.Second},
		"timed out": {takes: 2 * time.Hour, want: failed("timed out after 1h0m0s"), endsWithin: time.Hour + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			e := newRunEnv()
			e.mock("Provision", nil)
			e.mock("Setup", c.setup).After(c.takes)
			if c.cancelAfter > 0 {
				e.RegisterDelayedCallback(e.CancelWorkflow, c.cancelAfter)
			}
			start := e.Now()
			e.run(g, time.Hour)
			g.Expect(*e.outcome).To(Equal(c.want))
			g.Expect(e.calls).To(Equal([]string{"Begin", "Configure", "Provision", "Setup", "Finish", "SaveSnapshot", "RemoveSandbox"}))
			g.Expect(e.Now().Sub(start)).To(BeNumerically("<=", c.endsWithin))
		})
	}
}
