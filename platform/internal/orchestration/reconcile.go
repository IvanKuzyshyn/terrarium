package orchestration

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"terrarium/internal/run"
	"terrarium/internal/sandbox"
	"terrarium/internal/store"
)

// Reconciler repairs what a run's own workflow cannot: a workflow that was never started or has
// disappeared, a cancellation that did not arrive, sandboxes that outlived their run, and snapshots that
// nobody needs. Several
// workers may run it at the same time.
type Reconciler struct {
	Store     *store.Store
	Sandboxes sandbox.Provider
	Snapshots Bucket
	Runs      interface {
		Start(ctx context.Context, id uuid.UUID) error
		Cancel(ctx context.Context, id uuid.UUID) error
		Open(ctx context.Context, id uuid.UUID) (bool, error)
	}
	Log *slog.Logger
}

// Loop calls pass now and then once per interval until ctx ends.
func Loop(ctx context.Context, interval time.Duration, pass func(context.Context)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		pass(ctx)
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
	// After the active runs, so that a run which ends between the two queries is in one of them.
	pending, err := r.Store.PendingSnapshots(ctx)
	if err != nil {
		r.Log.Error("list pending snapshots", "err", err)
		return
	}
	for _, id := range pending {
		active[id] = true
		if err := r.reconcileSnapshot(ctx, id); err != nil {
			r.Log.Error("reconcile snapshot", "run", id, "err", err)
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

// reconcileSnapshot gives up a snapshot that no workflow will save anymore. The next pass then removes the
// sandbox.
func (r *Reconciler) reconcileSnapshot(ctx context.Context, id uuid.UUID) error {
	open, err := r.Runs.Open(ctx, id)
	if err != nil || open {
		return err
	}
	// A workflow settles the snapshot before it ends, so this changes nothing if it just finished.
	return r.Store.SettleSnapshot(ctx, id, missing("the run's workflow ended unexpectedly"))
}

// SweepSnapshots deletes expired snapshots, and those of attempts that were never recorded. It does not
// leave this to the bucket's own rules, which VersityGW does not have and which know nothing of the latter.
func (r *Reconciler) SweepSnapshots(ctx context.Context) {
	if err := r.Store.ExpireSnapshots(ctx); err != nil {
		r.Log.Error("expire snapshots", "err", err)
		return
	}
	for key, err := range r.Snapshots.Keys(ctx, snapshotPrefix) {
		if err != nil {
			r.Log.Error("list snapshots", "err", err)
			return
		}
		if err := r.sweepSnapshot(ctx, key); err != nil {
			r.Log.Error("sweep snapshot", "key", key, "err", err)
		}
	}
}

func (r *Reconciler) sweepSnapshot(ctx context.Context, key string) error {
	id, err := uuid.Parse(strings.Split(strings.TrimPrefix(key, snapshotPrefix), "/")[0])
	if err != nil {
		return err // not ours
	}
	rn, err := r.Store.GetRun(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	switch rn.Snapshot.Status {
	case store.SnapshotPending:
		return nil
	case store.SnapshotAvailable:
		if key == SnapshotKey(id, rn.Snapshot.SHA256) {
			return nil
		}
	}
	r.Log.Info("deleting snapshot", "key", key)
	return r.Snapshots.Delete(ctx, key)
}
