// Package schedule is the trigger source that is a clock. Temporal keeps the time: each trigger file with this source has
// a Temporal schedule, which starts Tick at the planned times.
package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"terrarium/internal/catalog"
	"terrarium/internal/orchestration"
	"terrarium/internal/store"
	"terrarium/internal/trigger"
)

const (
	// late is when a tick was missed, rather than delivered a little after its time.
	late = time.Minute
	// settleTimeout is how long a missed tick waits for a run that is recorded as active. Right after downtime it may have
	// ended long ago, which its workflow finds out only when it misses the agent's heartbeats.
	settleTimeout = 2 * time.Minute
)

// Sync makes Temporal's schedules those of the trigger files. A schedule never changes: the id has a hash of its times,
// so a changed file gets a new schedule, which like any new one knows nothing of earlier ticks.
func Sync(ctx context.Context, c client.ScheduleClient, instance string, schedules map[string]catalog.Schedule, log *slog.Logger) error {
	prefix := "trigger:" + instance + ":"
	wanted := map[string]bool{}
	for name, s := range schedules {
		hash := sha256.Sum256([]byte(s.Cron + "\n" + s.TimeZone))
		id := prefix + name + ":" + hex.EncodeToString(hash[:8])
		wanted[id] = true
		_, err := c.Create(ctx, client.ScheduleOptions{
			ID:   id,
			Spec: client.ScheduleSpec{CronExpressions: []string{s.Cron}, TimeZoneName: s.TimeZone},
			Action: &client.ScheduleWorkflowAction{
				ID: id, Workflow: Tick, Args: []any{name, s}, TaskQueue: orchestration.TaskQueue,
			},
			// After downtime Temporal makes up for the ticks of up to a year. With this policy the first one starts Tick, and
			// the others are dropped because it has not ended.
			Overlap: enumspb.SCHEDULE_OVERLAP_POLICY_SKIP,
		})
		if errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			continue
		}
		if err != nil {
			return fmt.Errorf("schedule of trigger %s: %w", name, err)
		}
		log.Info("created schedule", "trigger", name, "cron", s.Cron, "timeZone", s.TimeZone)
	}
	list, err := c.List(ctx, client.ScheduleListOptions{})
	if err != nil {
		return fmt.Errorf("list schedules: %w", err)
	}
	for list.HasNext() {
		s, err := list.Next()
		if err != nil {
			return fmt.Errorf("list schedules: %w", err)
		}
		// Another instance's name can start with this one's and a colon.
		rest, ours := strings.CutPrefix(s.ID, prefix)
		if !ours || strings.Count(rest, ":") != 1 || wanted[s.ID] {
			continue
		}
		if err := c.GetHandle(ctx, s.ID).Delete(ctx); err != nil {
			return fmt.Errorf("delete schedule %s: %w", s.ID, err)
		}
		log.Info("deleted schedule", "id", s.ID)
	}
	return nil
}

// Tick delivers one tick of a trigger's schedule. It stays open while there is no worker or database.
func Tick(ctx workflow.Context, name string, s catalog.Schedule) error {
	planned, ok := workflow.GetTypedSearchAttributes(ctx).GetTime(plannedKey)
	if !ok {
		return errors.New("not started by a schedule")
	}
	// Counted from when there is a worker again.
	now := workflow.Now(ctx)
	settled := now
	if now.Sub(planned) > late {
		settled = now.Add(settleTimeout)
	}
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy:         &temporal.RetryPolicy{MaximumInterval: 10 * time.Second},
	})
	var t *Ticks
	return workflow.ExecuteActivity(ctx, t.DeliverTick, name, s, planned, settled).Get(ctx, nil)
}

// plannedKey is set by Temporal.
var plannedKey = temporal.NewSearchAttributeKeyTime("TemporalScheduledStartTime")

// Ticks has Tick's activity.
type Ticks struct{ Receiver *trigger.Receiver }

// DeliverTick does not trust before settled that a run which is recorded as active is.
func (t *Ticks) DeliverTick(ctx context.Context, name string, s catalog.Schedule, planned, settled time.Time) error {
	r := t.Receiver
	// A missed tick can be older than the files.
	if now, ok := r.Catalog.Schedules()[name]; !ok || now != s {
		r.Log.Info("dropped the tick of a schedule that was changed, paused or removed", "trigger", name, "planned", planned)
		return nil
	}
	if time.Now().Before(settled) {
		active, err := r.Store.TriggerActive(ctx, name)
		if err != nil {
			return err
		}
		if active {
			return temporal.NewApplicationErrorWithOptions("waiting to see whether the trigger's last run is really active", "",
				temporal.ApplicationErrorOptions{Category: temporal.ApplicationErrorCategoryBenign}) // not worth an error in the log
		}
	}
	e, err := event(s, planned)
	if err != nil {
		return err
	}
	d, err := r.Deliver(ctx, name, e)
	if err == nil && d.Outcome != store.DeliveryStarted {
		r.Log.Info("tick started no run", "trigger", name, "planned", planned, "outcome", d.Outcome, "reason", d.Reason)
	}
	return err
}

func event(s catalog.Schedule, planned time.Time) (trigger.Event, error) {
	zone, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return trigger.Event{}, err
	}
	data, err := json.Marshal(map[string]string{"planned_at": planned.In(zone).Format(time.RFC3339), "time_zone": s.TimeZone})
	// In UTC, because a local time can come twice when daylight saving time ends.
	return trigger.Event{ID: planned.UTC().Format(time.RFC3339), Data: data, SkipIfActive: true}, err
}
