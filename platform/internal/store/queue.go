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

// startLockID serialises starting runs.
const startLockID = 727_002

// What a queued run waits for.
const (
	WaitsForSlot       = "slot"
	WaitsForSnapshot   = "snapshot"    // of the run it continues
	WaitsForDailyLimit = "daily_limit" // its owner's running runs may use up the rest of it
)

// Limits decide when a queued run may start.
type Limits struct {
	// MaxRuns is how many runs of all users may be running at once.
	MaxRuns int
	// DailyUSD is what the runs that a user starts on one day may cost. The runs of a trigger have their own cap.
	DailyUSD float64
}

// Spending is what an owner's runs have cost today. Days are calendar days in UTC, and a run belongs to the day
// it started on, also if it ends on the next.
type Spending struct {
	UsedUSD  float64
	LimitUSD float64
	ResetsAt time.Time
}

func (s Spending) Reached() bool { return s.UsedUSD >= s.LimitUSD }

// Refusal says why owner cannot start a run once the limit is reached.
func (s Spending) Refusal(owner string) string {
	perUser := " per user"
	if run.OwnedByTrigger(owner) {
		perUser = ""
	}
	return fmt.Sprintf("daily limit of $%.2f%s reached: %s has used $%.2f today and can start runs again at %s UTC",
		s.LimitUSD, perUser, owner, s.UsedUSD, s.ResetsAt.UTC().Format("2006-01-02 15:04"))
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Store) Spending(ctx context.Context, owner string, limitUSD float64) (Spending, error) {
	return spending(ctx, s.pool, owner, limitUSD)
}

// spending adds up the runs' current costs, because these can still grow after a run has ended.
func spending(ctx context.Context, q querier, owner string, limitUSD float64) (Spending, error) {
	s := Spending{LimitUSD: limitUSD}
	err := q.QueryRow(ctx, `
		SELECT coalesce(sum(cost_usd), 0)::float8, date_trunc('day', now(), 'UTC') + interval '24 hours'
		FROM runs WHERE owner = $1 AND started_at >= date_trunc('day', now(), 'UTC')`, owner).Scan(&s.UsedUSD, &s.ResetsAt)
	return s, err
}

// Waiting says why a queued run has not started.
type Waiting struct {
	For string
	// Position counts from 1, and only the runs that wait for a slot.
	Position int
	owner    string
	// limitUSD is the owner's daily limit.
	limitUSD float64
}

// Waiting returns ErrNotFound if the run is not queued.
func (s *Store) Waiting(ctx context.Context, id uuid.UUID, dailyUSD float64) (Waiting, error) {
	return waiting(ctx, s.pool, id, dailyUSD)
}

// waiting derives the queue from the runs. Runs that wait for something else are not in line, so they hold up
// nobody. A running run counts toward the daily limit with all it may still cost.
//
// A follow-up waits for any pending snapshot among the runs it may continue from (orchestration.source), for
// longer than a run tries to make one.
func waiting(ctx context.Context, q querier, id uuid.UUID, dailyUSD float64) (Waiting, error) {
	var w Waiting
	err := q.QueryRow(ctx, `
		WITH RECURSIVE committed AS (
			SELECT owner, sum(CASE WHEN status = 'running'
				THEN greatest(cost_usd, (spec->'limits'->>'cost_usd')::numeric) ELSE cost_usd END)::float8 AS usd
			FROM runs WHERE started_at >= date_trunc('day', now(), 'UTC') GROUP BY owner
		), earlier AS (
			SELECT id, follow_up_of AS earlier_id FROM runs
			WHERE status = 'queued' AND follow_up_of IS NOT NULL AND NOT start_clean AND created_at > now() - interval '15 minutes'
			UNION ALL
			SELECT e.id, r.follow_up_of FROM earlier e JOIN runs r ON r.id = e.earlier_id
			WHERE r.stdout_offset = 0 AND r.follow_up_of IS NOT NULL AND NOT r.start_clean
		), queue AS (
			SELECT r.id, r.owner, r.created_at, coalesce(r.daily_cap_usd, $2)::float8 AS limit_usd, CASE
				WHEN EXISTS (SELECT 1 FROM earlier e JOIN runs s ON s.id = e.earlier_id
					WHERE e.id = r.id AND s.snapshot_status = 'pending') THEN 'snapshot'
				WHEN c.usd >= coalesce(r.daily_cap_usd, $2) THEN 'daily_limit'
				ELSE 'slot' END AS waits_for
			FROM runs r LEFT JOIN committed c USING (owner) WHERE r.status = 'queued'
		)
		SELECT owner, limit_usd, waits_for, CASE WHEN waits_for = 'slot' THEN (SELECT count(*) FROM queue a
			WHERE a.waits_for = 'slot' AND (a.created_at, a.id) <= (q.created_at, q.id)) ELSE 0 END
		FROM queue q WHERE id = $1`, id, dailyUSD).Scan(&w.owner, &w.limitUSD, &w.For, &w.Position)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return w, err
}

// StartRun moves a queued run to running if it is its turn, and lets its sandbox use the gateway with the
// secret that hashes to secretHash. If its owner has reached the daily limit, it ends the run instead. It
// reports whether the run has to wait. A run that is not queued stays as it is.
func (s *Store) StartRun(ctx context.Context, id uuid.UUID, secretHash []byte, l Limits) (waits bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Otherwise two runs could take the same slot, or the same rest of a daily limit.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, startLockID); err != nil {
			return err
		}
		w, err := waiting(ctx, tx, id, l.DailyUSD)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		spent, err := spending(ctx, tx, w.owner, w.limitUSD)
		if err != nil {
			return err
		}
		if spent.Reached() {
			_, err := transitionRun(ctx, tx, id, run.StatusFailed, spent.Refusal(w.owner))
			return err
		}
		var running int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM runs WHERE status = 'running'`).Scan(&running); err != nil {
			return err
		}
		if w.For != WaitsForSlot || running+w.Position > l.MaxRuns {
			waits = true
			return nil
		}
		// It may have been cancelled since.
		if changed, err := transitionRun(ctx, tx, id, run.StatusRunning, "creating sandbox"); err != nil || !changed {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE runs SET gateway_secret_hash = $2 WHERE id = $1`, id, secretHash)
		return err
	})
	return waits, err
}
