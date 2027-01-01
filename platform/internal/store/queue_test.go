package store_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

var limits = store.Limits{MaxRuns: 2, DailyUSD: 10}

func queued(t *testing.T, st *store.Store, owner string) uuid.UUID {
	t.Helper()
	n := newRun(owner, "", "h")
	n.Spec.Limits.CostUSD = 2
	r, err := st.CreateRun(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func exec(t *testing.T, st *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// start returns the run's status after an attempt to start it.
func start(t *testing.T, st *store.Store, id uuid.UUID, l store.Limits) string {
	t.Helper()
	waits, err := st.StartRun(context.Background(), id, id[:], l)
	if err != nil {
		t.Fatal(err)
	}
	status := mustRun(t, st, id).Status
	if waits != (status == run.StatusQueued) {
		t.Fatalf("waits: %v, but the run is %s", waits, status)
	}
	return status
}

// ended adds a run of owner that started at a time given in SQL and cost that much.
func ended(t *testing.T, st *store.Store, owner, startedAt string, cost float64) uuid.UUID {
	t.Helper()
	id := queued(t, st, owner)
	exec(t, st, `UPDATE runs SET status = 'succeeded', ended_at = now(), cost_usd = $2, started_at = `+startedAt+` WHERE id = $1`, id, cost)
	return id
}

func end(t *testing.T, st *store.Store, id uuid.UUID, cost float64) {
	t.Helper()
	exec(t, st, `UPDATE runs SET cost_usd = $2 WHERE id = $1`, id, cost)
	if ok, err := st.TransitionRun(context.Background(), id, run.StatusSucceeded, "x"); err != nil || !ok {
		t.Fatal(ok, err)
	}
}

func waiting(t *testing.T, st *store.Store, id uuid.UUID) store.Waiting {
	t.Helper()
	w, err := st.Waiting(context.Background(), id, limits.DailyUSD)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestQueueStartsRunsInOrder(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	var ids []uuid.UUID
	for range 6 {
		ids = append(ids, queued(t, st, "alice"))
	}
	g.Expect(start(t, st, ids[2], limits)).To(Equal(run.StatusQueued), "both slots are free, but two runs are before it")
	g.Expect(start(t, st, ids[1], limits)).To(Equal(run.StatusRunning), "a run that is late to ask takes only one slot")
	g.Expect(start(t, st, ids[2], limits)).To(Equal(run.StatusQueued))
	g.Expect(start(t, st, ids[0], limits)).To(Equal(run.StatusRunning))
	g.Expect(waiting(t, st, ids[2])).To(And(HaveField("For", store.WaitsForSlot), HaveField("Position", 1)))
	g.Expect(waiting(t, st, ids[4])).To(HaveField("Position", 3))

	_, err := st.CancelRun(t.Context(), ids[2], "alice")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(waiting(t, st, ids[4])).To(HaveField("Position", 2))
	_, err = st.Waiting(t.Context(), ids[2], limits.DailyUSD)
	g.Expect(err).To(MatchError(store.ErrNotFound))

	// The limit is lowered while two runs are active.
	one := store.Limits{MaxRuns: 1, DailyUSD: 10}
	end(t, st, ids[0], 0.1)
	g.Expect(start(t, st, ids[3], one)).To(Equal(run.StatusQueued))
	end(t, st, ids[1], 0.1)
	g.Expect(start(t, st, ids[4], one)).To(Equal(run.StatusQueued))
	g.Expect(start(t, st, ids[3], one)).To(Equal(run.StatusRunning))
}

func TestQueueUnderConcurrency(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	for range 5 {
		var ids []uuid.UUID
		for range 6 {
			ids = append(ids, queued(t, st, "alice"))
		}
		for done := 0; done < len(ids); done += 2 {
			var wg sync.WaitGroup
			for _, id := range slices.Concat(ids, ids) { // every run by two workers
				wg.Go(func() {
					_, err := st.StartRun(context.Background(), id, id[:], limits)
					g.Expect(err).NotTo(HaveOccurred())
				})
			}
			wg.Wait()
			running, _, err := st.ListRuns(t.Context(), []string{run.StatusRunning}, 50, 0)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(running).To(HaveExactElements(HaveField("ID", ids[done+1]), HaveField("ID", ids[done])))
			for _, r := range running {
				end(t, st, r.ID, 0)
			}
		}
	}
}

func TestSpending(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	const midnight = `date_trunc('day', now(), 'UTC')`
	spending := func() store.Spending {
		s, err := st.Spending(t.Context(), "alice", 10)
		g.Expect(err).NotTo(HaveOccurred())
		return s
	}
	g.Expect(spending()).To(And(HaveField("UsedUSD", 0.0), HaveField("LimitUSD", 10.0)))
	ended(t, st, "alice", midnight+` - interval '1 second'`, 4) // ended today
	ended(t, st, "bob", midnight, 5)
	late := ended(t, st, "alice", midnight, 1.5)
	g.Expect(spending().UsedUSD).To(Equal(1.5))
	_, err := st.AddUsage(t.Context(), late, 1, 9, true)
	g.Expect(err).NotTo(HaveOccurred())
	s := spending()
	g.Expect(s.UsedUSD).To(Equal(10.5), "a cost that grew after the end counts")
	g.Expect(s.Reached()).To(BeTrue())
	g.Expect(s.ResetsAt).To(And(BeTemporally(">", time.Now()), BeTemporally("<=", time.Now().Add(24*time.Hour+time.Minute))))
	g.Expect(s.ResetsAt.UTC().Format("15:04:05")).To(Equal("00:00:00"))
	g.Expect(s.Refusal("alice")).To(MatchRegexp(`^daily limit of \$10\.00 per user reached: alice has used \$10\.50 today and can start runs again at \d{4}-\d\d-\d\d 00:00 UTC$`))
}

func TestDailyLimitInTheQueue(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	wide := store.Limits{MaxRuns: 5, DailyUSD: 10}
	ended(t, st, "alice", "now()", 7)
	a1, a2, a3, b1 := queued(t, st, "alice"), queued(t, st, "alice"), queued(t, st, "alice"), queued(t, st, "bob")

	// $7, $9 and $11 with what the runs may still cost.
	g.Expect(start(t, st, a1, wide)).To(Equal(run.StatusRunning))
	g.Expect(start(t, st, a2, wide)).To(Equal(run.StatusRunning))
	g.Expect(start(t, st, a3, wide)).To(Equal(run.StatusQueued), "the running ones may use up the rest")
	g.Expect(waiting(t, st, a3)).To(And(HaveField("For", store.WaitsForDailyLimit), HaveField("Position", 0)))
	g.Expect(waiting(t, st, b1)).To(HaveField("Position", 1))
	g.Expect(start(t, st, b1, store.Limits{MaxRuns: 3, DailyUSD: 10})).To(Equal(run.StatusRunning), "another user is not held up")

	end(t, st, a1, 0.5)
	g.Expect(start(t, st, a3, wide)).To(Equal(run.StatusRunning), "$7.50 and at most $2")
	a4 := queued(t, st, "alice")
	g.Expect(start(t, st, a4, wide)).To(Equal(run.StatusQueued))
	end(t, st, a2, 2.6) // over its own limit by what was in flight
	g.Expect(start(t, st, a4, wide)).To(Equal(run.StatusFailed))
	g.Expect(mustRun(t, st, a4)).To(And(HaveField("Error", ContainSubstring("alice has used $10.10 today")), HaveField("StartedAt", BeNil())))
	g.Expect(mustRun(t, st, a3).Status).To(Equal(run.StatusRunning), "running runs go on")
	_, err := st.GatewayRunBySecretHash(t.Context(), a4[:])
	g.Expect(err).To(MatchError(store.ErrNotFound))
}

// Runs of one user that ask at the same moment must not all count on the same rest of the limit.
func TestDailyLimitUnderConcurrency(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ended(t, st, "alice", "now()", 9)
	var wg sync.WaitGroup
	for range 8 {
		id := queued(t, st, "alice")
		wg.Go(func() {
			_, err := st.StartRun(context.Background(), id, id[:], store.Limits{MaxRuns: 8, DailyUSD: 10})
			g.Expect(err).NotTo(HaveOccurred())
		})
	}
	wg.Wait()
	_, running, err := st.ListRuns(t.Context(), []string{run.StatusRunning}, 50, 0)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(running).To(Equal(1))
}

func TestSnapshotWaitHoldsUpNobody(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	before := ended(t, st, "alice", "now()", 0)
	exec(t, st, `UPDATE runs SET snapshot_status = 'pending', stdout_offset = 1 WHERE id = $1`, before)
	followUp := func(of uuid.UUID, clean bool) uuid.UUID {
		n := newRun("alice", "", "h")
		n.FollowUpOf, n.StartClean = &of, clean
		r, err := st.CreateRun(t.Context(), n)
		g.Expect(err).NotTo(HaveOccurred())
		return r.ID
	}
	cancelled := followUp(before, false)
	_, err := st.CancelRun(t.Context(), cancelled, "alice")
	g.Expect(err).NotTo(HaveOccurred())
	chained := followUp(cancelled, false) // continues from the same snapshot
	direct, clean, other := followUp(before, false), followUp(before, true), queued(t, st, "bob")

	for _, id := range []uuid.UUID{chained, direct} {
		g.Expect(start(t, st, id, limits)).To(Equal(run.StatusQueued))
		g.Expect(waiting(t, st, id)).To(HaveField("For", store.WaitsForSnapshot))
	}
	one := store.Limits{MaxRuns: 1, DailyUSD: 10}
	g.Expect(waiting(t, st, other)).To(HaveField("Position", 2))
	g.Expect(start(t, st, clean, one)).To(Equal(run.StatusRunning))
	end(t, st, clean, 0)
	g.Expect(start(t, st, other, one)).To(Equal(run.StatusRunning))
	end(t, st, other, 0)

	exec(t, st, `UPDATE runs SET snapshot_status = 'available' WHERE id = $1`, before)
	g.Expect(waiting(t, st, direct)).To(HaveField("Position", 2), "it takes its place by when it was created")
	g.Expect(start(t, st, chained, one)).To(Equal(run.StatusRunning))
}
