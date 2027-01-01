package orchestration

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/testutil"
)

// fakeRuns is Temporal as the reconciler sees it: a set of open workflows.
type fakeRuns struct {
	open      map[uuid.UUID]bool
	cancelled []uuid.UUID
	err       error
}

func (f *fakeRuns) Start(_ context.Context, id uuid.UUID) error {
	if _, known := f.open[id]; !known && f.err == nil {
		f.open[id] = true
	}
	return f.err
}

func (f *fakeRuns) Cancel(_ context.Context, id uuid.UUID) error {
	f.cancelled = append(f.cancelled, id)
	return f.err
}

func (f *fakeRuns) Open(_ context.Context, id uuid.UUID) (bool, error) { return f.open[id], f.err }

func TestReconcile(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	spec := testutil.Spec(run.HarnessClaude)
	create := func(started bool) uuid.UUID {
		id := testutil.CreateRun(t, e.st, spec)
		if started {
			g.Expect(e.do(t.Context(), e.a.Begin, nil, id)).To(Succeed())
			e.fleet.AddOrphan(id)
		}
		return id
	}
	status := func(id uuid.UUID) string { return testutil.MustRun(t, e.st, id).Status }

	neverStarted := create(false)
	terminatedWhileQueued := create(false)
	healthy := create(true)
	cancelLost := create(true)
	_, err := e.st.CancelRun(t.Context(), cancelLost, "alice")
	g.Expect(err).NotTo(HaveOccurred())
	workflowGone := create(true)
	ended := create(true)
	_, err = e.st.TransitionRun(t.Context(), ended, run.StatusSucceeded, "done")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.st.SettleSnapshot(t.Context(), ended, missing("test"))).To(Succeed())
	saving, savingStopped := create(true), create(true)
	for _, id := range []uuid.UUID{saving, savingStopped} {
		_, err = e.st.TransitionRun(t.Context(), id, run.StatusSucceeded, "done")
		g.Expect(err).NotTo(HaveOccurred())
	}
	unknown := uuid.New()
	e.fleet.AddOrphan(unknown)

	runs := &fakeRuns{open: map[uuid.UUID]bool{terminatedWhileQueued: false, healthy: true, cancelLost: true, saving: true}, err: errors.New("temporal is down")}
	r := &Reconciler{Store: e.st, Sandboxes: e.fleet, Runs: runs, Log: testutil.Logger()}
	r.Reconcile(t.Context())
	g.Expect(status(neverStarted)).To(Equal(run.StatusQueued))
	g.Expect(status(workflowGone)).To(Equal(run.StatusRunning), "an unreachable Temporal says nothing about the workflow")
	g.Expect(e.fleet.Exists(ended)).To(BeFalse(), "sandboxes are cleaned up without Temporal")
	g.Expect(e.fleet.Exists(unknown)).To(BeFalse())
	g.Expect(e.fleet.Exists(savingStopped)).To(BeTrue(), "its workflow may still need it")

	runs.err, runs.cancelled = nil, nil
	r.Reconcile(t.Context())
	g.Expect(runs.open).To(HaveKeyWithValue(neverStarted, true))
	g.Expect(status(neverStarted)).To(Equal(run.StatusQueued))
	g.Expect(status(healthy)).To(Equal(run.StatusRunning))
	g.Expect(runs.cancelled).To(Equal([]uuid.UUID{cancelLost}))
	for _, id := range []uuid.UUID{terminatedWhileQueued, workflowGone} {
		g.Expect(testutil.MustRun(t, e.st, id)).To(And(HaveField("Status", run.StatusFailed),
			HaveField("Error", "the run's workflow ended unexpectedly")))
	}

	g.Expect(testutil.MustRun(t, e.st, savingStopped).Snapshot).To(Equal(missing("the run's workflow ended unexpectedly")))

	// One pass settles the snapshot of the failed run, the next removes its sandbox.
	r.Reconcile(t.Context())
	r.Reconcile(t.Context())
	g.Expect(e.fleet.Exists(workflowGone)).To(BeFalse(), "removed once the run has failed")
	g.Expect(e.fleet.Exists(savingStopped)).To(BeFalse())
	g.Expect(e.fleet.Exists(saving)).To(BeTrue(), "its workflow is still saving the snapshot")
	g.Expect(e.fleet.Exists(healthy)).To(BeTrue())
	g.Expect(e.fleet.Exists(cancelLost)).To(BeTrue(), "the workflow removes it after stopping the agent")
}
