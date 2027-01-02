package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"terrarium/internal/run"
)

// What became of an event.
const (
	DeliveryStarted   = "started"
	DeliveryDuplicate = "duplicate" // it had started a run before
	DeliveryFiltered  = "filtered"
	DeliveryOverCap   = "over_cap"
	DeliveryRefused   = "refused"
	DeliverySkipped   = "skipped" // an earlier run of the trigger had not ended
)

// MaxDeliveries is how many deliveries of each trigger are kept.
const MaxDeliveries = 1000

// deliveryLockID, with the trigger's name, makes its deliveries wait for each other.
const deliveryLockID = 727_003

// Delivery is an entry of the log that says what became of each event.
type Delivery struct {
	ID      int64
	Trigger string
	EventID string
	Outcome string
	// Reason says why the event started no run.
	Reason    string
	RunID     *uuid.UUID
	CreatedAt time.Time
}

const deliveryColumns = `id, trigger, event_id, outcome, reason, run_id, created_at`

// StartDelivery creates the run for an event of trigger, unless the same event has started one before or the
// trigger's daily cap is reached. n.IdempotencyKey is the event's id; StartDelivery sets the owner. The run and
// the log entry are stored together, so a process that dies leaves both or none, and the worker starts a queued
// run that has no workflow yet.
func (s *Store) StartDelivery(ctx context.Context, trigger string, n NewRun) (Delivery, error) {
	n.Owner = run.TriggerOwner(trigger)
	d := Delivery{Trigger: trigger, EventID: n.IdempotencyKey}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Otherwise several events could take the same rest of the cap, or the same event start two runs.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, deliveryLockID, trigger); err != nil {
			return err
		}
		var earlier uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM runs WHERE owner = $1 AND idempotency_key = $2`, n.Owner, n.IdempotencyKey).Scan(&earlier)
		if err == nil {
			d.Outcome, d.Reason, d.RunID = DeliveryDuplicate, "the same event has already started a run", &earlier
			return logDelivery(ctx, tx, &d)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if n.SkipIfActive {
			active, err := triggerActive(ctx, tx, trigger)
			if err != nil {
				return err
			}
			if active {
				d.Outcome, d.Reason = DeliverySkipped, "an earlier run of this trigger is still queued or running"
				return logDelivery(ctx, tx, &d)
			}
		}
		// Queued runs count too. Otherwise a burst of events would start runs that fail when it is their turn.
		var used, reserved float64
		err = tx.QueryRow(ctx, `
			SELECT coalesce(sum(cost_usd), 0)::float8, coalesce(sum(greatest((spec->'limits'->>'cost_usd')::numeric - cost_usd, 0))
				FILTER (WHERE status IN ('queued','running')), 0)::float8
			FROM runs WHERE owner = $1 AND (status = 'queued' OR started_at >= date_trunc('day', now(), 'UTC'))`, n.Owner).Scan(&used, &reserved)
		if err != nil {
			return err
		}
		if used+reserved >= n.DailyCapUSD {
			d.Outcome = DeliveryOverCap
			d.Reason = fmt.Sprintf("daily cap of $%.2f reached: today's runs have used $%.2f, and those that have not ended may still use $%.2f",
				n.DailyCapUSD, used, reserved)
			return logDelivery(ctx, tx, &d)
		}
		r, err := createRun(ctx, tx, n)
		if err != nil {
			return err
		}
		d.Outcome, d.RunID = DeliveryStarted, &r.ID
		return logDelivery(ctx, tx, &d)
	})
	return d, err
}

// TriggerActive reports whether a run of the trigger is queued or running. Follow-ups are not its runs: they belong to
// the admin who started them.
func (s *Store) TriggerActive(ctx context.Context, trigger string) (bool, error) {
	return triggerActive(ctx, s.pool, trigger)
}

func triggerActive(ctx context.Context, q querier, trigger string) (active bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE owner = $1 AND status IN ('queued','running'))`, run.TriggerOwner(trigger)).Scan(&active)
	return active, err
}

// LogDelivery records an event that starts no run.
func (s *Store) LogDelivery(ctx context.Context, d Delivery) (Delivery, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return logDelivery(ctx, tx, &d) })
	return d, err
}

func logDelivery(ctx context.Context, tx pgx.Tx, d *Delivery) error {
	err := tx.QueryRow(ctx, `
		INSERT INTO trigger_deliveries (trigger, event_id, outcome, reason, run_id) VALUES ($1, $2, $3, $4, $5) RETURNING id, created_at`,
		d.Trigger, d.EventID, d.Outcome, d.Reason, d.RunID).Scan(&d.ID, &d.CreatedAt)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		DELETE FROM trigger_deliveries WHERE trigger = $1 AND id <= (
			SELECT id FROM trigger_deliveries WHERE trigger = $1 ORDER BY id DESC OFFSET $2 LIMIT 1)`, d.Trigger, MaxDeliveries)
	return err
}

// Deliveries returns one page of the log, newest first, and how many entries there are.
func (s *Store) Deliveries(ctx context.Context, limit, offset int) ([]Delivery, int, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM trigger_deliveries`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, _ := s.pool.Query(ctx, `SELECT `+deliveryColumns+` FROM trigger_deliveries ORDER BY id DESC LIMIT $1 OFFSET $2`, limit, offset)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Delivery])
	return out, total, err
}

// Event returns the event that started a run or, for a follow-up, the one that started the run it goes back to.
// It is "" for the others.
func (s *Store) Event(ctx context.Context, id uuid.UUID) (string, error) {
	var event string
	err := s.pool.QueryRow(ctx, `
		WITH RECURSIVE chain AS (
			SELECT follow_up_of, event FROM runs WHERE id = $1
			UNION ALL
			SELECT r.follow_up_of, r.event FROM chain c JOIN runs r ON r.id = c.follow_up_of
		)
		SELECT coalesce((SELECT event FROM chain WHERE event IS NOT NULL), '')`, id).Scan(&event)
	return event, err
}
