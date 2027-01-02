package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

// deliver hands the store an event whose run may cost $2, for a trigger with a daily cap.
func deliver(t *testing.T, st *store.Store, trigger, event string, capUSD float64) store.Delivery {
	t.Helper()
	n := newRun("", event, "h")
	n.Spec.Limits.CostUSD, n.DailyCapUSD, n.Event = 2, capUSD, `{"n":1}`
	d, err := st.StartDelivery(context.Background(), trigger, n)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func deliveries(t *testing.T, st *store.Store) []store.Delivery {
	t.Helper()
	out, total, err := st.Deliveries(context.Background(), 10000, 0)
	if err != nil || total != len(out) {
		t.Fatal(total, err)
	}
	return out
}

func TestRepeatedDeliveryStartsOneRun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	first := deliver(t, st, "ci", "e1", 10)
	g.Expect(first).To(And(HaveField("Outcome", store.DeliveryStarted), HaveField("EventID", "e1"), HaveField("Trigger", "ci"), HaveField("RunID", Not(BeNil()))))
	g.Expect(mustRun(t, st, *first.RunID)).To(And(HaveField("Owner", "trigger:ci"), HaveField("Status", run.StatusQueued)))
	again := deliver(t, st, "ci", "e1", 10)
	g.Expect(again).To(And(HaveField("Outcome", store.DeliveryDuplicate), HaveField("RunID", first.RunID)))
	other := deliver(t, st, "nightly", "e1", 10)
	g.Expect(other.Outcome).To(Equal(store.DeliveryStarted), "ids belong to a trigger")
	g.Expect(deliveries(t, st)).To(Equal([]store.Delivery{other, again, first}))

	// Also when a user has used the same key.
	_, err := st.CreateRun(t.Context(), newRun("alice", "e2", "h"))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(deliver(t, st, "ci", "e2", 10).Outcome).To(Equal(store.DeliveryStarted))
}

// Queued runs count, and those of other triggers and the follow-ups of an admin do not.
func TestSkipIfActive(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	tick := func(event string) store.Delivery {
		n := newRun("", event, "h")
		n.Spec.Limits.CostUSD, n.DailyCapUSD, n.Event, n.SkipIfActive = 2, 3, "{}", true
		d, err := st.StartDelivery(t.Context(), "nightly", n)
		g.Expect(err).NotTo(HaveOccurred())
		return d
	}
	deliver(t, st, "ci", "e1", 10)
	first := tick("1")
	g.Expect(first.Outcome).To(Equal(store.DeliveryStarted))
	g.Expect(st.TriggerActive(t.Context(), "nightly")).To(BeTrue())
	skipped := tick("2")
	g.Expect(skipped).To(And(HaveField("Outcome", store.DeliverySkipped), HaveField("Reason", ContainSubstring("still queued or running")), HaveField("RunID", BeNil())))
	g.Expect(deliveries(t, st)[0]).To(Equal(skipped))
	g.Expect(tick("1").Outcome).To(Equal(store.DeliveryDuplicate), "a repeated tick is not in its own way")

	move := func(status string) {
		_, err := st.TransitionRun(t.Context(), *first.RunID, status, "x")
		g.Expect(err).NotTo(HaveOccurred())
	}
	move(run.StatusRunning)
	g.Expect(tick("3").Outcome).To(Equal(store.DeliverySkipped))
	move(run.StatusFailed)
	followUp := newRun("root", "f", "h")
	followUp.FollowUpOf = first.RunID
	_, err := st.CreateRun(t.Context(), followUp)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(st.TriggerActive(t.Context(), "nightly")).To(BeFalse())
	g.Expect(tick("4").Outcome).To(Equal(store.DeliveryStarted))
}

func TestConcurrentDeliveriesStartOneRun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { deliver(t, st, "ci", "e1", 100) })
	}
	wg.Wait()
	_, runs, err := st.ListRuns(t.Context(), nil, 50, 0)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(runs).To(Equal(1))
	started := 0
	for _, d := range deliveries(t, st) {
		if d.Outcome == store.DeliveryStarted {
			started++
		}
	}
	g.Expect(started).To(Equal(1))
	g.Expect(deliveries(t, st)).To(HaveLen(12))
}

func TestTriggerCap(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	var wg sync.WaitGroup
	for i := range 9 { // at the same moment
		wg.Go(func() { deliver(t, st, "ci", fmt.Sprint("e", i), 5) })
	}
	wg.Wait()
	runs, total, err := st.ListRuns(t.Context(), nil, 50, 0)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(total).To(Equal(3), "$0, $2 and $4 are below $5, what the queued runs may cost included")
	over := deliver(t, st, "ci", "late", 5)
	g.Expect(over).To(And(HaveField("Outcome", store.DeliveryOverCap), HaveField("RunID", BeNil()),
		HaveField("Reason", "daily cap of $5.00 reached: today's runs have used $0.00, and those that have not ended may still use $6.00")))

	// The runs of others do not count, and neither does what users may spend.
	ended(t, st, "alice", "now()", 50)
	g.Expect(deliver(t, st, "nightly", "e", 5).Outcome).To(Equal(store.DeliveryStarted))

	g.Expect(start(t, st, runs[2].ID, limits)).To(Equal(run.StatusRunning))
	end(t, st, runs[2].ID, 0.5)
	g.Expect(deliver(t, st, "ci", "late", 5).Outcome).To(Equal(store.DeliveryStarted), "an event that started no run can be sent again")
}

// The cap of a trigger and the limit of users apply each to its own runs, in the queue too.
func TestEachOwnerHasItsOwnLimit(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	wide := store.Limits{MaxRuns: 9, DailyUSD: 3}
	a := *deliver(t, st, "ci", "a", 100).RunID
	b := *deliver(t, st, "ci", "b", 100).RunID
	c := *deliver(t, st, "ci", "c", 100).RunID
	exec(t, st, `UPDATE runs SET daily_cap_usd = 4 WHERE daily_cap_usd IS NOT NULL`) // as if the file had been changed in between
	u1, u2 := queued(t, st, "alice"), queued(t, st, "alice")

	g.Expect(start(t, st, a, wide)).To(Equal(run.StatusRunning))
	g.Expect(start(t, st, b, wide)).To(Equal(run.StatusRunning))
	g.Expect(start(t, st, c, wide)).To(Equal(run.StatusQueued))
	w, err := st.Waiting(t.Context(), c, wide.DailyUSD)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(w.For).To(Equal(store.WaitsForDailyLimit))

	g.Expect(start(t, st, u1, wide)).To(Equal(run.StatusRunning))
	g.Expect(start(t, st, u2, wide)).To(Equal(run.StatusRunning), "$2 of $3")
	u3 := queued(t, st, "alice")
	g.Expect(start(t, st, u3, wide)).To(Equal(run.StatusQueued), "$4 of $3")

	exec(t, st, `UPDATE runs SET cost_usd = 4.5 WHERE id = $1`, a)
	g.Expect(start(t, st, c, wide)).To(Equal(run.StatusFailed))
	g.Expect(mustRun(t, st, c).Error).To(HavePrefix("daily limit of $4.00 reached: trigger:ci has used $4.50 today"))
}

func TestDeliveryLogIsBounded(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	log := func(trigger, event string) {
		_, err := st.LogDelivery(t.Context(), store.Delivery{Trigger: trigger, EventID: event, Outcome: store.DeliveryFiltered, Reason: "x"})
		g.Expect(err).NotTo(HaveOccurred())
	}
	first := deliver(t, st, "ci", "first", 10)
	log("quiet", "kept")
	exec(t, st, `INSERT INTO trigger_deliveries (trigger, event_id, outcome, reason) SELECT 'ci', n, 'filtered', 'x' FROM generate_series(1, 1500) n`)
	log("ci", "last")
	all := deliveries(t, st)
	g.Expect(all).To(HaveLen(store.MaxDeliveries + 1))
	g.Expect(all[0].EventID).To(Equal("last"))
	g.Expect(all[len(all)-1].EventID).To(Equal("kept"), "one trigger does not push out another's")
	g.Expect(deliver(t, st, "ci", "first", 10)).To(And(HaveField("Outcome", store.DeliveryDuplicate), HaveField("RunID", first.RunID)),
		"the log is not what tells repeated events")

	page, total, err := st.Deliveries(t.Context(), 2, 1)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(total).To(Equal(store.MaxDeliveries + 1))
	g.Expect(page).To(Equal(deliveries(t, st)[1:3]))
}

func TestEventOfARun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	event := func(id uuid.UUID) string {
		e, err := st.Event(t.Context(), id)
		g.Expect(err).NotTo(HaveOccurred())
		return e
	}
	triggered := *deliver(t, st, "ci", "e", 10).RunID
	g.Expect(event(triggered)).To(Equal(`{"n":1}`))
	g.Expect(event(queued(t, st, "alice"))).To(BeEmpty())
	of := triggered
	for range 2 {
		n := newRun("root", "", "h")
		n.FollowUpOf = &of
		r, err := st.CreateRun(t.Context(), n)
		g.Expect(err).NotTo(HaveOccurred())
		of = r.ID
		g.Expect(event(of)).To(Equal(`{"n":1}`), "a follow-up continues the work on it")
	}
}
