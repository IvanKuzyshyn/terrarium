package schedule

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"terrarium/internal/catalog"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
	"terrarium/internal/trigger"
)

func TestMain(m *testing.M) { testutil.Main(m) }

// fakeSchedules is Temporal's list of schedules.
type fakeSchedules struct {
	client.ScheduleClient
	byID    map[string]client.ScheduleOptions
	created []string
	err     error
}

func (f *fakeSchedules) Create(_ context.Context, o client.ScheduleOptions) (client.ScheduleHandle, error) {
	if f.err != nil {
		return nil, f.err
	}
	if _, ok := f.byID[o.ID]; ok {
		return nil, temporal.ErrScheduleAlreadyRunning
	}
	f.byID[o.ID] = o
	f.created = append(f.created, o.ID)
	return nil, nil
}

func (f *fakeSchedules) List(context.Context, client.ScheduleListOptions) (client.ScheduleListIterator, error) {
	return &fakeList{ids: slices.Sorted(maps.Keys(f.byID))}, nil
}

func (f *fakeSchedules) GetHandle(_ context.Context, id string) client.ScheduleHandle {
	return fakeHandle{f: f, id: id}
}

type fakeList struct{ ids []string }

func (l *fakeList) HasNext() bool { return len(l.ids) > 0 }
func (l *fakeList) Next() (*client.ScheduleListEntry, error) {
	id := l.ids[0]
	l.ids = l.ids[1:]
	return &client.ScheduleListEntry{ID: id}, nil
}

type fakeHandle struct {
	client.ScheduleHandle
	f  *fakeSchedules
	id string
}

func (h fakeHandle) Delete(context.Context) error {
	delete(h.f.byID, h.id)
	return nil
}

func TestSync(t *testing.T) {
	g := NewWithT(t)
	others := []string{"trigger:prod:nightly:0", "trigger:local:b:nightly:0", "my-own", "trigger:locale:x:0"}
	f := &fakeSchedules{byID: map[string]client.ScheduleOptions{}}
	for _, id := range others {
		f.byID[id] = client.ScheduleOptions{}
	}
	sync := func(schedules map[string]catalog.Schedule) []client.ScheduleOptions {
		f.created = nil
		g.Expect(Sync(t.Context(), f, "local", schedules, slog.New(slog.DiscardHandler))).To(Succeed())
		for _, id := range others {
			g.Expect(f.byID).To(HaveKey(id), "someone else's")
		}
		var ours []client.ScheduleOptions
		for id, o := range f.byID {
			if !slices.Contains(others, id) {
				ours = append(ours, o)
			}
		}
		return ours
	}
	daily := catalog.Schedule{Cron: "30 2 * * *", TimeZone: "Europe/Berlin"}
	ours := sync(map[string]catalog.Schedule{"nightly": daily, "other": daily})
	g.Expect(ours).To(HaveLen(2), "the same times for two triggers")
	g.Expect(ours[0].Spec).To(Equal(client.ScheduleSpec{CronExpressions: []string{"30 2 * * *"}, TimeZoneName: "Europe/Berlin"}))

	ours = sync(map[string]catalog.Schedule{"nightly": daily})
	g.Expect(ours).To(HaveLen(1), "the other file was removed")
	g.Expect(f.created).To(BeEmpty(), "a schedule that is made again would forget its missed ticks")
	g.Expect(ours[0].Action.(*client.ScheduleWorkflowAction).Args).To(Equal([]any{"nightly", daily}))

	g.Expect(sync(map[string]catalog.Schedule{"nightly": {Cron: "30 3 * * *", TimeZone: "Europe/Berlin"}})).To(HaveExactElements(
		HaveField("Spec.CronExpressions", []string{"30 3 * * *"})))
	g.Expect(sync(map[string]catalog.Schedule{"nightly": {Cron: "30 3 * * *", TimeZone: "UTC"}})).To(HaveExactElements(
		HaveField("Spec.TimeZoneName", "UTC")))
	g.Expect(sync(nil)).To(BeEmpty())

	f.err = errors.New("temporal is down")
	g.Expect(Sync(t.Context(), f, "local", map[string]catalog.Schedule{"nightly": daily}, slog.Default())).To(MatchError("schedule of trigger nightly: temporal is down"))
}

// In Berlin, 02:30 comes twice on 2027-10-31, and not at all on 2027-03-28. Temporal skips it then.
func TestEventHasTheLocalTime(t *testing.T) {
	g := NewWithT(t)
	berlin := catalog.Schedule{Cron: "30 2 * * *", TimeZone: "Europe/Berlin"}
	for planned, local := range map[string]string{
		"2027-03-27T01:30:00Z": "2027-03-27T02:30:00+01:00",
		"2027-03-29T00:30:00Z": "2027-03-29T02:30:00+02:00",
		"2027-10-31T00:30:00Z": "2027-10-31T02:30:00+02:00",
		"2027-10-31T01:30:00Z": "2027-10-31T02:30:00+01:00",
	} {
		at, err := time.Parse(time.RFC3339, planned)
		g.Expect(err).NotTo(HaveOccurred())
		e, err := event(berlin, at.Local())
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(e.ID).To(Equal(planned))
		g.Expect(e.Data).To(MatchJSON(`{"planned_at":"` + local + `","time_zone":"Europe/Berlin"}`))
		g.Expect(e.SkipIfActive).To(BeTrue())
	}
}

const file = `source: schedule
schedule: { cron: "0 3 * * *" }
run: { sandbox: default, harness: claude-code, prompt: Update the dependencies. }
daily_cap_usd: 5
`

var inForce = catalog.Schedule{Cron: "0 3 * * *", TimeZone: "UTC"}

type env struct {
	st  *store.Store
	log *strings.Builder
	*Ticks
}

func newEnv(t *testing.T) env {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "triggers"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"nightly": file, "paused": strings.Replace(file, " }", ", paused: true }", 1)} {
		if err := os.WriteFile(filepath.Join(dir, "triggers", name+".yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := catalog.Load("../../../config", dir)
	if err != nil {
		t.Fatal(err)
	}
	st, log := testutil.NewStore(t), &strings.Builder{}
	return env{st: st, log: log, Ticks: &Ticks{Receiver: &trigger.Receiver{
		Store: st, Catalog: cat, Log: slog.New(slog.NewTextHandler(log, nil)),
		Start: func(context.Context, uuid.UUID) error { return nil },
	}}}
}

// tick runs the workflow that Temporal starts at the planned time, and returns the newest delivery.
func (e env) tick(t *testing.T, name string, s catalog.Schedule, planned time.Time) store.Delivery {
	t.Helper()
	return e.tickIn(t, (&testsuite.WorkflowTestSuite{}).NewTestWorkflowEnvironment(), name, s, planned)
}

func (e env) tickIn(t *testing.T, w *testsuite.TestWorkflowEnvironment, name string, s catalog.Schedule, planned time.Time) store.Delivery {
	t.Helper()
	if err := w.SetTypedSearchAttributesOnStart(temporal.NewSearchAttributes(plannedKey.ValueSet(planned))); err != nil {
		t.Fatal(err)
	}
	w.RegisterActivity(e.Ticks)
	w.ExecuteWorkflow(Tick, name, s)
	if err := w.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	list := e.deliveries(t)
	if len(list) == 0 {
		return store.Delivery{}
	}
	return list[0]
}

func (e env) deliveries(t *testing.T) []store.Delivery {
	t.Helper()
	d, _, err := e.st.Deliveries(t.Context(), 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTick(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	now := time.Now().Truncate(time.Second)
	first := e.tick(t, "nightly", inForce, now)
	g.Expect(first).To(And(HaveField("Outcome", store.DeliveryStarted), HaveField("EventID", now.UTC().Format(time.RFC3339))))
	r := testutil.MustRun(t, e.st, *first.RunID)
	g.Expect(r).To(And(HaveField("Owner", "trigger:nightly"), HaveField("Status", run.StatusQueued)))
	g.Expect(e.st.Event(t.Context(), r.ID)).To(MatchJSON(`{"planned_at":"` + now.UTC().Format(time.RFC3339) + `","time_zone":"UTC"}`))

	g.Expect(e.tick(t, "nightly", inForce, now).Outcome).To(Equal(store.DeliveryDuplicate), "a repeated activity")
	g.Expect(e.tick(t, "nightly", inForce, now.Add(time.Second)).Outcome).To(Equal(store.DeliverySkipped))
	g.Expect(e.log.String()).To(ContainSubstring("outcome=skipped"))

	_, err := e.st.Pool().Exec(t.Context(), `UPDATE runs SET status = 'failed', started_at = now(), ended_at = now(), cost_usd = 5`)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.tick(t, "nightly", inForce, now.Add(2*time.Second)).Outcome).To(Equal(store.DeliveryOverCap))
}

// A tick can have waited for the worker while the files were changed.
func TestTickOfAnotherScheduleIsDropped(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	for name, s := range map[string]catalog.Schedule{"nightly": {Cron: "0 4 * * *", TimeZone: "UTC"}, "paused": inForce, "removed": inForce} {
		e.tick(t, name, s, time.Now())
		g.Expect(e.log.String()).To(ContainSubstring("trigger=" + name))
	}
	g.Expect(e.deliveries(t)).To(BeEmpty())
}

// After downtime a run is recorded as active until its workflow has found out that it is not.
func TestMissedTickWaitsForARunThatIsGone(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	first := e.tick(t, "nightly", inForce, time.Now())
	missed := time.Now().Add(-2 * time.Hour)
	attempts := 0
	w := (&testsuite.WorkflowTestSuite{}).NewTestWorkflowEnvironment()
	w.SetOnActivityStartedListener(func(*activity.Info, context.Context, converter.EncodedValues) {
		if attempts++; attempts == 3 {
			_, err := e.st.TransitionRun(context.Background(), *first.RunID, run.StatusCancelled, "sandbox lost")
			g.Expect(err).NotTo(HaveOccurred())
		}
	})
	g.Expect(e.tickIn(t, w, "nightly", inForce, missed).Outcome).To(Equal(store.DeliveryStarted))
	g.Expect(attempts).To(Equal(3))
	g.Expect(e.deliveries(t)).To(HaveLen(2), "waiting is not logged")

	// That one is really active.
	w = (&testsuite.WorkflowTestSuite{}).NewTestWorkflowEnvironment()
	w.SetStartTime(time.Now().Add(-settleTimeout - time.Minute))
	g.Expect(e.tickIn(t, w, "nightly", inForce, missed.Add(time.Hour)).Outcome).To(Equal(store.DeliverySkipped))
}
