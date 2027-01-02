package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"terrarium/internal/run"
)

// Event kinds.
const (
	EventLifecycle = "lifecycle"
	EventHarness   = "harness"
	EventStderr    = "stderr"
	EventEgress    = "egress"
	EventSystem    = "system"
)

// ErrIdempotencyConflict is returned when an idempotency key was already used for another request.
var ErrIdempotencyConflict = errors.New("idempotency key used for a different request")

type Run struct {
	ID                uuid.UUID
	Owner             string
	Name              string
	Prompt            string
	Spec              run.Spec
	Status            string
	CancelRequestedAt *time.Time
	Error             string
	// Result is what the agent submitted, if anything.
	Result     *run.Result
	CreatedAt  time.Time
	StartedAt  *time.Time
	EndedAt    *time.Time
	TokensUsed int64
	CostUSD    float64
	// CostComplete is false if CostUSD is only a lower bound.
	CostComplete bool
	// Runtime is Docker's name of the runtime the run's sandbox was created with; empty without a
	// sandbox and for runs from before it was recorded.
	Runtime  string
	Snapshot Snapshot
	// FollowUp is nil unless the run continues an earlier one.
	FollowUp *run.FollowUp
	// Setup says which setup command was started last and how much of its output is already stored as events.
	Setup SetupProgress
	// Output says how much of the agent's output is already stored as events.
	Output Offsets
}

// SetupProgress is the number of the setup command that was started last, from 1, and the offsets in its output.
type SetupProgress struct {
	Command int
	Offsets
}

// Offsets are byte positions in the agent's output streams.
type Offsets struct{ Stdout, Stderr int64 }

type NewRun struct {
	Owner  string
	Name   string
	Prompt string
	Spec   run.Spec
	// FollowUpOf is the ended run that this one continues, if any.
	FollowUpOf *uuid.UUID
	StartClean bool
	// IdempotencyKey is unique per owner; empty means the request is never deduplicated.
	IdempotencyKey string
	RequestHash    []byte
	// Event and DailyCapUSD are for the runs of triggers.
	Event string
	// DailyCapUSD takes the place of the users' daily limit.
	DailyCapUSD float64
	// SkipIfActive starts no run for an event while an earlier run of the trigger has not ended.
	SkipIfActive bool
	// ReplyTo is the issue or pull request in which the result is posted, or 0.
	ReplyTo int
}

type RunEvent struct {
	ID      int64           `json:"id"`
	RunID   uuid.UUID       `json:"run_id"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
	TS      time.Time       `json:"ts"`
}

const runCols = `id, owner, name, prompt, spec, status, cancel_requested_at, coalesce(error,''), result, created_at, started_at, ended_at,
	tokens_used, cost_usd::float8, cost_complete, coalesce(runtime,''), stdout_offset, stderr_offset,
	setup_command, setup_stdout_offset, setup_stderr_offset,
	coalesce(snapshot_status,''), coalesce(snapshot_reason,''), coalesce(snapshot_bytes,0), snapshot_sha256, snapshot_expires_at,
	follow_up_of, start_clean, coalesce(branch,''), coalesce(inherited,''), coalesce(inherited_reason,'')`

// scanRun scans runCols, then any extra columns selected after them.
func scanRun(row pgx.Row, extra ...any) (Run, error) {
	var (
		r    Run
		spec []byte
		of   *uuid.UUID
		f    run.FollowUp
	)
	err := row.Scan(append([]any{&r.ID, &r.Owner, &r.Name, &r.Prompt, &spec, &r.Status, &r.CancelRequestedAt, &r.Error, &r.Result,
		&r.CreatedAt, &r.StartedAt, &r.EndedAt,
		&r.TokensUsed, &r.CostUSD, &r.CostComplete, &r.Runtime, &r.Output.Stdout, &r.Output.Stderr,
		&r.Setup.Command, &r.Setup.Stdout, &r.Setup.Stderr,
		&r.Snapshot.Status, &r.Snapshot.Reason, &r.Snapshot.Bytes, &r.Snapshot.SHA256, &r.Snapshot.ExpiresAt,
		&of, &f.StartClean, &f.Branch, &f.Inherited, &f.Reason}, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if of != nil {
		f.Of = *of
		r.FollowUp = &f
	}
	return r, json.Unmarshal(spec, &r.Spec)
}

// CreateRun inserts a queued run. If the owner already used the idempotency key, it returns the
// existing run for the same request and ErrIdempotencyConflict for a different one.
func (s *Store) CreateRun(ctx context.Context, n NewRun) (Run, error) {
	var r Run
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		r, err = createRun(ctx, tx, n)
		return err
	})
	if errors.Is(err, ErrNotFound) {
		return s.RunByIdempotencyKey(ctx, n.Owner, n.IdempotencyKey, n.RequestHash)
	}
	return r, err
}

// createRun returns ErrNotFound if the owner already used the idempotency key.
func createRun(ctx context.Context, tx pgx.Tx, n NewRun) (Run, error) {
	spec, err := json.Marshal(n.Spec)
	if err != nil {
		return Run{}, err
	}
	var branch string
	if n.FollowUpOf != nil {
		if branch, err = publishedBranch(ctx, tx, *n.FollowUpOf); err != nil {
			return Run{}, err
		}
	}
	// The unique constraint makes a concurrent insert of the same key wait for this one.
	r, err := scanRun(tx.QueryRow(ctx, `
		INSERT INTO runs (id, owner, name, prompt, spec, idempotency_key, request_hash, follow_up_of, start_clean, branch, event, daily_cap_usd)
		VALUES ($1, $2, $3, $4, $5, nullif($6, ''), $7, $8, $9, nullif($10, ''), nullif($11, ''), nullif($12::float8, 0))
		ON CONFLICT (owner, idempotency_key) DO NOTHING RETURNING `+runCols,
		uuid.New(), n.Owner, n.Name, n.Prompt, spec, n.IdempotencyKey, n.RequestHash, n.FollowUpOf, n.StartClean, branch, n.Event, n.DailyCapUSD))
	if err != nil {
		return Run{}, err
	}
	if n.FollowUpOf != nil {
		// Not always the owner of that run.
		err = appendRunEvent(ctx, tx, *n.FollowUpOf, EventSystem, map[string]string{"message": "continued by " + n.Owner + " in run " + r.ID.String()})
		if err != nil {
			return Run{}, err
		}
	}
	if n.ReplyTo != 0 {
		if err := addReply(ctx, tx, r.ID, n.ReplyTo); err != nil {
			return Run{}, err
		}
	}
	return r, appendRunEvent(ctx, tx, r.ID, EventLifecycle, map[string]string{"status": r.Status, "message": "run created"})
}

// RunByIdempotencyKey returns the run the owner created with key, ErrNotFound if there is none, or
// ErrIdempotencyConflict if it was created by a different request.
func (s *Store) RunByIdempotencyKey(ctx context.Context, owner, key string, requestHash []byte) (Run, error) {
	var hash []byte
	r, err := scanRun(s.pool.QueryRow(ctx, `SELECT `+runCols+`, request_hash FROM runs WHERE owner = $1 AND idempotency_key = $2`,
		owner, key), &hash)
	if err == nil && !bytes.Equal(hash, requestHash) {
		return Run{}, ErrIdempotencyConflict
	}
	return r, err
}

func (s *Store) GetRun(ctx context.Context, id uuid.UUID) (Run, error) {
	return scanRun(s.pool.QueryRow(ctx, `SELECT `+runCols+` FROM runs WHERE id = $1`, id))
}

// ListRuns returns one page of every user's runs, newest first, and the total match count. No
// statuses means all of them.
func (s *Store) ListRuns(ctx context.Context, statuses []string, limit, offset int) ([]Run, int, error) {
	const cond = ` FROM runs WHERE ($1::text[] IS NULL OR status = ANY($1))`
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+cond, statuses).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+runCols+cond+` ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`,
		statuses, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// ConfigureRun replaces the settings of a running run with those that its repository's config file gives it, and
// says so in its events. Only the first call has an effect: spec must have a RepoConfig.
func (s *Store) ConfigureRun(ctx context.Context, id uuid.UUID, spec run.Spec, message string) error {
	b, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE runs SET spec = $2 WHERE id = $1 AND status = $3 AND NOT spec ? 'repo_config'`,
			id, b, run.StatusRunning)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return appendRunEvent(ctx, tx, id, EventSystem, map[string]string{"message": message})
	})
}

// SetRunRuntime records the runtime that the run's sandbox was created with.
func (s *Store) SetRunRuntime(ctx context.Context, id uuid.UUID, runtime string) error {
	_, err := s.pool.Exec(ctx, `UPDATE runs SET runtime = $2 WHERE id = $1`, id, runtime)
	return err
}

// TransitionRun moves a run to `to` if run.Predecessors allows it from the current status, and
// records the change with its reason. It reports whether the run changed: of several concurrent
// writers only one ends the run, and the others get false.
func (s *Store) TransitionRun(ctx context.Context, id uuid.UUID, to, reason string) (bool, error) {
	var changed bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		changed, err = transitionRun(ctx, tx, id, to, reason)
		return err
	})
	return changed, err
}

// FinishRun ends a running run with the result its agent submitted. Like TransitionRun, it reports
// whether the run changed, so at most one result is ever stored.
func (s *Store) FinishRun(ctx context.Context, id uuid.UUID, res run.Result, reason string) (bool, error) {
	b, err := json.Marshal(res)
	if err != nil {
		return false, err
	}
	var changed bool
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if changed, err = transitionRun(ctx, tx, id, res.Status, reason); err != nil || !changed {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE runs SET result = $2 WHERE id = $1`, id, b)
		return err
	})
	return changed, err
}

func transitionRun(ctx context.Context, tx pgx.Tx, id uuid.UUID, to, reason string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE runs SET status = $2,
			error = CASE WHEN $2 = 'failed' THEN $4 END,
			started_at = CASE WHEN $2 = 'running' THEN now() ELSE started_at END,
			ended_at = CASE WHEN $5 THEN now() END,
			snapshot_status = CASE WHEN NOT $5 THEN NULL WHEN status = 'queued' THEN 'missing' ELSE 'pending' END,
			snapshot_reason = CASE WHEN $5 AND status = 'queued' THEN 'the run never had a sandbox' END
		WHERE id = $1 AND status = ANY($3)`, id, to, run.Predecessors[to], reason, run.Terminal(to))
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	return true, appendRunEvent(ctx, tx, id, EventLifecycle, map[string]string{"status": to, "message": reason})
}

// CancelRun ends a queued run at once, records the request on a running run, and leaves a finished
// run as it is. It returns the resulting run.
func (s *Store) CancelRun(ctx context.Context, id uuid.UUID, by string) (Run, error) {
	var r Run
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The lock keeps the run from starting or ending between this read and the change below.
		var err error
		r, err = scanRun(tx.QueryRow(ctx, `SELECT `+runCols+` FROM runs WHERE id = $1 FOR NO KEY UPDATE`, id))
		if err != nil {
			return err
		}
		switch {
		case r.Status == run.StatusQueued:
			_, err = transitionRun(ctx, tx, id, run.StatusCancelled, "cancelled by "+by)
		case r.Status == run.StatusRunning && r.CancelRequestedAt == nil:
			if _, err = tx.Exec(ctx, `UPDATE runs SET cancel_requested_at = now() WHERE id = $1`, id); err != nil {
				return err
			}
			err = appendRunEvent(ctx, tx, id, EventLifecycle, map[string]string{"status": r.Status, "message": "cancellation requested by " + by})
		default:
			return nil
		}
		if err != nil {
			return err
		}
		r, err = scanRun(tx.QueryRow(ctx, `SELECT `+runCols+` FROM runs WHERE id = $1`, id))
		return err
	})
	return r, err
}

// NewEvent is an event to append in a batch.
type NewEvent struct {
	Kind    string
	Payload any
}

// AppendRunOutput stores the events read from the agent's output between two offsets, together with
// the new offsets, so a collector that takes over neither loses nor repeats output. It fails if the
// run has ended or another collector has already moved the offsets.
func (s *Store) AppendRunOutput(ctx context.Context, id uuid.UUID, from, to Offsets, events []NewEvent) error {
	return s.appendOutput(ctx, id, events, `
		UPDATE runs SET stdout_offset = $5, stderr_offset = $6
		WHERE id = $1 AND status = $2 AND stdout_offset = $3 AND stderr_offset = $4`,
		from.Stdout, from.Stderr, to.Stdout, to.Stderr)
}

// AppendSetupOutput does the same for the output of the setup commands.
func (s *Store) AppendSetupOutput(ctx context.Context, id uuid.UUID, from, to SetupProgress, events []NewEvent) error {
	return s.appendOutput(ctx, id, events, `
		UPDATE runs SET setup_command = $6, setup_stdout_offset = $7, setup_stderr_offset = $8
		WHERE id = $1 AND status = $2 AND setup_command = $3 AND setup_stdout_offset = $4 AND setup_stderr_offset = $5`,
		from.Command, from.Stdout, from.Stderr, to.Command, to.Stdout, to.Stderr)
}

func (s *Store) appendOutput(ctx context.Context, id uuid.UUID, events []NewEvent, move string, offsets ...any) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, move, append([]any{id, run.StatusRunning}, offsets...)...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errors.New("the run has ended or another collector stored this output")
		}
		for _, e := range events {
			if err := appendRunEvent(ctx, tx, id, e.Kind, e.Payload); err != nil {
				return err
			}
		}
		return nil
	})
}

// AppendRunEvent adds one event to a run's stream. payload must marshal to a JSON object.
func (s *Store) AppendRunEvent(ctx context.Context, id uuid.UUID, kind string, payload any) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return appendRunEvent(ctx, tx, id, kind, payload)
	})
}

// appendRunEvent locks the run until tx ends, before the event gets its id. Otherwise a later id
// could commit first, and a reader that moved its cursor past it would miss this event.
func appendRunEvent(ctx context.Context, tx pgx.Tx, id uuid.UUID, kind string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if b, err = storable(b); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `SELECT 1 FROM runs WHERE id = $1 FOR NO KEY UPDATE`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	_, err = tx.Exec(ctx, `INSERT INTO run_events (run_id, kind, payload) VALUES ($1, $2, $3)`, id, kind, b)
	return err
}

var jsonEscape = regexp.MustCompile(`\\(u0000|.)`)

// storable replaces what JSON allows but jsonb rejects: NUL characters and unpaired surrogates.
// Agents print them when they show binary or cut-off text, and the event could never be stored.
func storable(b []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	b, err := json.Marshal(v) // replaces unpaired surrogates and invalid UTF-8
	return jsonEscape.ReplaceAllFunc(b, func(esc []byte) []byte {
		if string(esc) == `\u0000` {
			return []byte(`\ufffd`)
		}
		return esc
	}), err
}

// RunEvents returns up to limit events with id > after, oldest first. An empty kind means all.
func (s *Store) RunEvents(ctx context.Context, id uuid.UUID, after int64, kind string, limit int) ([]RunEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, run_id, kind, payload, ts FROM run_events
		WHERE run_id = $1 AND id > $2 AND ($3 = '' OR kind = $3)
		ORDER BY id LIMIT $4`, id, after, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunEvent
	for rows.Next() {
		var e RunEvent
		if err := rows.Scan(&e.ID, &e.RunID, &e.Kind, &e.Payload, &e.TS); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// LatestRunEvents returns up to limit events of one kind with id < before, newest first.
func (s *Store) LatestRunEvents(ctx context.Context, id uuid.UUID, before int64, kind string, limit int) ([]RunEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, run_id, kind, payload, ts FROM run_events
		WHERE run_id = $1 AND id < $2 AND kind = $3
		ORDER BY id DESC LIMIT $4`, id, before, kind, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RunEvent])
}
