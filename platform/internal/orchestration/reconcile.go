package orchestration

import (
	"context"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"

	"terrarium/internal/run"
	"terrarium/internal/sandbox"
	"terrarium/internal/store"
)

// Reconciler repairs what a run's own workflow cannot: a workflow that was never started or has
// disappeared, a cancellation that did not arrive, and sandboxes that outlived their run. Several
// workers may run it at the same time.
type Reconciler struct {
	Store     *store.Store
	Sandboxes sandbox.Provider
	Runs      interface {
		Start(ctx context.Context, id uuid.UUID) error
		Cancel(ctx context.Context, id uuid.UUID) error
		Open(ctx context.Context, id uuid.UUID) (bool, error)
	}
	Log *slog.Logger
}

// Loop reconciles now and then once per interval until ctx ends.
func (r *Reconciler) Loop(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		r.Reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Reconcile logs failures instead of returning them, because the next pass tries again.
func (r *Reconciler) Reconcile(ctx context.Context) {
	// Listed before the runs: a sandbox is created only for a run that is already active, so one
	// without an active run in the later list is an orphan.
	boxes, err := r.Sandboxes.List(ctx)
	if err != nil {
		r.Log.Error("list sandboxes", "err", err)
	}
	runs, _, err := r.Store.ListRuns(ctx, []string{run.StatusQueued, run.StatusRunning}, math.MaxInt32, 0)
	if err != nil {
		r.Log.Error("list active runs", "err", err)
		return
	}
	active := map[uuid.UUID]bool{}
	for _, rn := range runs {
		active[rn.ID] = true
		if err := r.reconcileRun(ctx, rn); err != nil {
			r.Log.Error("reconcile run", "run", rn.ID, "err", err)
		}
	}
	for _, b := range boxes {
		if active[b.RunID] {
			continue
		}
		r.Log.Info("removing orphan sandbox", "run", b.RunID)
		if err := r.Sandboxes.Delete(ctx, b.RunID); err != nil {
			r.Log.Error("remove orphan sandbox", "run", b.RunID, "err", err)
		}
	}
}

func (r *Reconciler) reconcileRun(ctx context.Context, rn store.Run) error {
	if rn.Status == run.StatusQueued {
		if err := r.Runs.Start(ctx, rn.ID); err != nil {
			return err
		}
	}
	open, err := r.Runs.Open(ctx, rn.ID)
	if err != nil {
		return err
	}
	if !open {
		// A workflow records the outcome before it ends, so this changes nothing if it just finished.
		_, err := r.Store.TransitionRun(ctx, rn.ID, run.StatusFailed, "the run's workflow ended unexpectedly")
		return err
	}
	if rn.CancelRequestedAt != nil {
		return r.Runs.Cancel(ctx, rn.ID)
	}
	return nil
}
