package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

var runStatuses = []string{run.StatusQueued, run.StatusRunning, run.StatusSucceeded, run.StatusFailed, run.StatusNeedsInput, run.StatusCancelled}

func newRun(owner, key, hash string) store.NewRun {
	return store.NewRun{
		Owner: owner, Name: "test run", Prompt: "hi", Spec: run.Spec{Harness: "codex", Sandbox: "default"},
		IdempotencyKey: key, RequestHash: []byte(hash),
	}
}

// createRun inserts a run and forces it into status, bypassing the transition rules.
func createRun(t *testing.T, st *store.Store, status string) uuid.UUID {
	t.Helper()
	r, err := st.CreateRun(context.Background(), newRun("alice", "", "h"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(context.Background(), `UPDATE runs SET status = $2 WHERE id = $1`, r.ID, status); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func mustRun(t *testing.T, st *store.Store, id uuid.UUID) store.Run {
	t.Helper()
	r, err := st.GetRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// eventStatuses lists the statuses recorded in the run's events, in order.
func eventStatuses(t *testing.T, st *store.Store, id uuid.UUID) []string {
	t.Helper()
	events, err := st.RunEvents(context.Background(), id, 0, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		out = append(out, testutil.Payload(e)["status"].(string))
	}
	return out
}

func TestRunTransitions(t *testing.T) {
	t.Parallel()
	st := testutil.NewStore(t)
	legal := map[string][]string{
		run.StatusQueued:  {run.StatusRunning, run.StatusFailed, run.StatusCancelled},
		run.StatusRunning: {run.StatusSucceeded, run.StatusFailed, run.StatusNeedsInput, run.StatusCancelled},
	}
	for _, from := range runStatuses {
		for _, to := range runStatuses {
			t.Run(from+" to "+to, func(t *testing.T) {
				g := NewWithT(t)
				id := createRun(t, st, from)
				want := slices.Contains(legal[from], to)
				changed, err := st.TransitionRun(context.Background(), id, to, "why")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(changed).To(Equal(want))
				r := mustRun(t, st, id)
				if !want {
					g.Expect(r.Status).To(Equal(from))
					g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued"}), "refused transition was recorded")
					return
				}
				g.Expect(r.Status).To(Equal(to))
				g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued", to}))
				g.Expect(r.StartedAt != nil).To(Equal(to == run.StatusRunning), "started_at")
				g.Expect(r.EndedAt != nil).To(Equal(run.Terminal(to)), "ended_at")
				g.Expect(r.Error == "why").To(Equal(to == run.StatusFailed), "error: %q", r.Error)
			})
		}
	}
}

func TestCancelRun(t *testing.T) {
	t.Parallel()
	st := testutil.NewStore(t)
	for _, from := range runStatuses {
		t.Run(from, func(t *testing.T) {
			g := NewWithT(t)
			id := createRun(t, st, from)
			var first store.Run
			for i := range 2 { // cancelling again changes nothing
				r, err := st.CancelRun(context.Background(), id, "alice")
				g.Expect(err).NotTo(HaveOccurred())
				if i == 0 {
					first = r
				}
				g.Expect(r).To(Equal(first))
			}
			switch from {
			case run.StatusQueued:
				g.Expect(first.Status).To(Equal(run.StatusCancelled))
				g.Expect(first.EndedAt).NotTo(BeNil())
				g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued", "cancelled"}))
			case run.StatusRunning:
				g.Expect(first.Status).To(Equal(run.StatusRunning))
				g.Expect(first.CancelRequestedAt).NotTo(BeNil())
				g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued", "running"}))
			default:
				g.Expect(first.Status).To(Equal(from))
				g.Expect(first.CancelRequestedAt).To(BeNil())
				g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued"}))
			}
		})
	}
	_, err := st.CancelRun(context.Background(), uuid.New(), "x")
	NewWithT(t).Expect(err).To(MatchError(store.ErrNotFound))
}

func TestRunEndsOnceUnderConcurrency(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	outcomes := []string{run.StatusSucceeded, run.StatusFailed, run.StatusNeedsInput, run.StatusCancelled}
	for range 20 {
		id := createRun(t, st, run.StatusRunning)
		won := make([]bool, len(outcomes))
		errs := make([]error, len(outcomes)+1)
		var wg sync.WaitGroup
		for i, to := range outcomes {
			wg.Go(func() { won[i], errs[i] = st.TransitionRun(ctx, id, to, "x") })
		}
		wg.Go(func() { _, errs[len(outcomes)] = st.CancelRun(ctx, id, "x") })
		wg.Wait()
		g.Expect(errs).To(HaveEach(BeNil()))
		var winners []string
		for i, ok := range won {
			if ok {
				winners = append(winners, outcomes[i])
			}
		}
		g.Expect(winners).To(HaveLen(1))
		g.Expect(mustRun(t, st, id).Status).To(Equal(winners[0]))
		ended := slices.DeleteFunc(eventStatuses(t, st, id), func(s string) bool { return !run.Terminal(s) })
		g.Expect(ended).To(Equal(winners), "terminal events")
	}
}

func TestConfigureRun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	spec := testutil.Spec(run.HarnessClaude)
	spec.Sandbox, spec.RepoConfig = "chosen", &run.RepoConfig{Commit: "abc"}
	queued, ended := createRun(t, st, run.StatusQueued), createRun(t, st, run.StatusSucceeded)
	for _, id := range []uuid.UUID{queued, ended} {
		g.Expect(st.ConfigureRun(t.Context(), id, spec, "applied")).To(Succeed())
		g.Expect(mustRun(t, st, id).Spec.RepoConfig).To(BeNil(), "only a running run")
	}
	hash := []byte("hash")
	_, err := st.StartRun(t.Context(), queued, hash, store.Limits{MaxRuns: 1, DailyUSD: 10})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(st.GatewayRunBySecretHash(t.Context(), hash)).To(HaveField("Configured", false))
	g.Expect(st.ConfigureRun(t.Context(), queued, spec, "applied")).To(Succeed())
	g.Expect(mustRun(t, st, queued).Spec).To(Equal(spec))
	g.Expect(st.GatewayRunBySecretHash(t.Context(), hash)).To(HaveField("Configured", true))
	events := testutil.MustEvents(t, st, queued)
	spec.Sandbox = "another"
	g.Expect(st.ConfigureRun(t.Context(), queued, spec, "again")).To(Succeed())
	g.Expect(mustRun(t, st, queued).Spec.Sandbox).To(Equal("chosen"))
	g.Expect(testutil.MustEvents(t, st, queued)).To(Equal(events))
}

// A cancel must never be lost to a concurrent start: either the run never starts, or the request
// is recorded on the running run.
func TestCancelRacingStart(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	for range 30 {
		id := createRun(t, st, run.StatusQueued)
		var (
			wg                  sync.WaitGroup
			started             bool
			startErr, cancelErr error
		)
		wg.Go(func() { started, startErr = st.TransitionRun(ctx, id, run.StatusRunning, "x") })
		wg.Go(func() { _, cancelErr = st.CancelRun(ctx, id, "x") })
		wg.Wait()
		g.Expect(startErr).NotTo(HaveOccurred())
		g.Expect(cancelErr).NotTo(HaveOccurred())
		r := mustRun(t, st, id)
		if started {
			g.Expect(r.Status).To(Equal(run.StatusRunning))
			g.Expect(r.CancelRequestedAt).NotTo(BeNil())
		} else {
			g.Expect(r.Status).To(Equal(run.StatusCancelled))
		}
	}
}

func TestCreateRunIdempotency(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	first, err := st.CreateRun(ctx, newRun("alice", "k", "h1"))
	g.Expect(err).NotTo(HaveOccurred())
	again, err := st.CreateRun(ctx, newRun("alice", "k", "h1"))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(again).To(Equal(first))
	g.Expect(eventStatuses(t, st, first.ID)).To(Equal([]string{"queued"}), "replay added an event")
	_, err = st.CreateRun(ctx, newRun("alice", "k", "h2"))
	g.Expect(err).To(MatchError(store.ErrIdempotencyConflict))

	other, err := st.CreateRun(ctx, newRun("bob", "k", "h2"))
	g.Expect(err).NotTo(HaveOccurred(), "keys are per user")
	g.Expect(other.ID).NotTo(Equal(first.ID))
	a, err := st.CreateRun(ctx, newRun("alice", "", "h1"))
	g.Expect(err).NotTo(HaveOccurred())
	b, err := st.CreateRun(ctx, newRun("alice", "", "h1"))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(a.ID).NotTo(Equal(b.ID), "runs without a key are independent")
}

func TestCreateRunIdempotencyUnderConcurrency(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	for i := range 10 {
		key := fmt.Sprint("k", i)
		runs := make([]store.Run, 8)
		errs := make([]error, 8)
		var wg sync.WaitGroup
		for j := range runs {
			// Half the requests differ, so whichever kind commits first must win alone.
			wg.Go(func() {
				runs[j], errs[j] = st.CreateRun(context.Background(), newRun("alice", key, fmt.Sprint("h", j%2)))
			})
		}
		wg.Wait()
		ids := map[uuid.UUID]bool{}
		conflicts := 0
		for j := range runs {
			if errs[j] != nil {
				g.Expect(errs[j]).To(MatchError(store.ErrIdempotencyConflict))
				conflicts++
				continue
			}
			ids[runs[j].ID] = true
		}
		g.Expect(ids).To(HaveLen(1))
		g.Expect(conflicts).To(Equal(4))
	}
	_, total, err := st.ListRuns(context.Background(), nil, 50, 0)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(total).To(Equal(10))
}

// Ids come from a sequence, so without serialised appends a reader could pass an id whose
// transaction has not committed yet and never see that event.
func TestRunEventCursorUnderConcurrentWriters(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	id := createRun(t, st, run.StatusRunning)
	const writers, each = 4, 150
	errs := make(chan error, writers*each)
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range each {
				errs <- st.AppendRunEvent(ctx, id, store.EventStderr, map[string]string{"line": "x"})
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	var got []int64
	var after int64
	for finished := false; ; {
		events, err := st.RunEvents(ctx, id, after, store.EventStderr, 7)
		g.Expect(err).NotTo(HaveOccurred())
		for _, e := range events {
			got = append(got, e.ID)
			after = e.ID
		}
		if len(events) > 0 {
			continue
		}
		if finished {
			break
		}
		select {
		case <-done:
			finished = true
		default:
		}
	}
	close(errs)
	for err := range errs {
		g.Expect(err).NotTo(HaveOccurred())
	}
	g.Expect(got).To(HaveLen(writers * each))
	g.Expect(slices.IsSorted(got)).To(BeTrue())
	g.Expect(slices.Compact(got)).To(HaveLen(writers*each), "repeated events")
	g.Expect(st.AppendRunEvent(ctx, uuid.New(), store.EventStderr, map[string]string{})).To(MatchError(store.ErrNotFound))
}

func TestStartRunActivatesTheGatewaySecret(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	id, hash := createRun(t, st, run.StatusQueued), []byte("hash")
	_, err := st.GatewayRunBySecretHash(ctx, hash)
	g.Expect(err).To(MatchError(store.ErrNotFound), "before the run starts")
	for range 2 { // the second call is a retry after a commit
		waits, err := st.StartRun(ctx, id, hash, limits)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(waits).To(BeFalse())
		g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued", "running"}))
	}
	gr, err := st.GatewayRunBySecretHash(ctx, hash)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(gr).To(Equal(store.GatewayRun{ID: id, Status: run.StatusRunning, Harness: "codex"}))

	cancelled := createRun(t, st, run.StatusCancelled)
	waits, err := st.StartRun(ctx, cancelled, []byte("other"), limits)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(waits).To(BeFalse())
	g.Expect(mustRun(t, st, cancelled).Status).To(Equal(run.StatusCancelled))
	_, err = st.GatewayRunBySecretHash(ctx, []byte("other"))
	g.Expect(err).To(MatchError(store.ErrNotFound), "a run that never started has no gateway access")
}

// Two collectors overlap when Temporal gives up on a worker that is still alive.
func TestRunOutputIsStoredOnce(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	id := createRun(t, st, run.StatusRunning)
	line := []store.NewEvent{{Kind: store.EventStderr, Payload: map[string]string{"line": "x"}}}
	stderr := func() int {
		events, err := st.RunEvents(ctx, id, 0, store.EventStderr, 1000)
		g.Expect(err).NotTo(HaveOccurred())
		return len(events)
	}

	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = st.AppendRunOutput(ctx, id, store.Offsets{}, store.Offsets{Stderr: 2}, line) })
	}
	wg.Wait()
	g.Expect(slices.DeleteFunc(errs, func(err error) bool { return err != nil })).To(HaveLen(1), "collectors that stored the line")
	g.Expect(stderr()).To(Equal(1))

	g.Expect(st.AppendRunOutput(ctx, id, store.Offsets{Stderr: 2}, store.Offsets{Stdout: 5, Stderr: 4}, line)).To(Succeed())
	g.Expect(mustRun(t, st, id).Output).To(Equal(store.Offsets{Stdout: 5, Stderr: 4}))
	_, err := st.TransitionRun(ctx, id, run.StatusCancelled, "x")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(st.AppendRunOutput(ctx, id, store.Offsets{Stdout: 5, Stderr: 4}, store.Offsets{Stdout: 9, Stderr: 9}, line)).NotTo(Succeed(), "output after the end")
	g.Expect(stderr()).To(Equal(2))
}

func TestEventsKeepTextThatJSONBRejects(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	id := createRun(t, st, run.StatusRunning)
	raw := json.RawMessage(`{"nul":"a\u0000b","cut":"\ud83d","escaped":"\\u0000","big":12345678901234567890}`)
	g.Expect(st.AppendRunEvent(ctx, id, store.EventHarness, map[string]any{"event": raw})).To(Succeed())
	g.Expect(st.AppendRunEvent(ctx, id, store.EventStderr, map[string]string{"line": "a\x00b\xff"})).To(Succeed())
	events, err := st.RunEvents(ctx, id, 0, "", 10)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(events[1].Payload).To(MatchJSON(`{"event":{"nul":"a\ufffdb","cut":"\ufffd","escaped":"\\u0000","big":12345678901234567890}}`))
	g.Expect(events[2].Payload).To(MatchJSON(`{"line":"a\ufffdb\ufffd"}`))
}

func TestFinishRun(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	id := createRun(t, st, run.StatusRunning)
	g.Expect(mustRun(t, st, id).Result).To(BeNil())
	first := run.Result{Status: run.StatusSucceeded, Summary: `</script> \u0000 "é"`, PullRequest: &run.PullRequest{Number: 12}}
	for i, res := range []run.Result{first, {Status: run.StatusFailed, Summary: "late"}} {
		changed, err := st.FinishRun(context.Background(), id, res, "why")
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(changed).To(Equal(i == 0))
		g.Expect(mustRun(t, st, id)).To(And(HaveField("Status", run.StatusSucceeded), HaveField("Result", &first), HaveField("Error", "")))
	}
	g.Expect(eventStatuses(t, st, id)).To(Equal([]string{"queued", "succeeded"}))
}
