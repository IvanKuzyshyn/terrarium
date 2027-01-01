package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"terrarium/internal/run"
)

// publishedBranch returns the branch that has an ended run's work, or "": that of the pull request the
// platform checked, else the last one the gateway let the run push to, else the one it had inherited. None
// of this comes from the sandbox alone: the gateway lets a run push only to its own and its inherited branch.
func publishedBranch(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, error) {
	var branch string
	err := tx.QueryRow(ctx, `
		SELECT coalesce(
			result->'pull_request'->>'checked_branch',
			(SELECT regexp_replace(payload->'refs'->>-1, '^refs/heads/', '') FROM run_events
				WHERE run_id = runs.id AND kind = 'egress' AND payload->>'via' = 'github'
					AND payload->>'decision' = 'allowed' AND payload ? 'refs'
				ORDER BY id DESC LIMIT 1),
			branch, '')
		FROM runs WHERE id = $1`, id).Scan(&branch)
	if err != nil || !run.Inheritable(branch) {
		return "", err
	}
	return branch, nil
}

// FollowUps returns the runs that continue a run, oldest first.
func (s *Store) FollowUps(ctx context.Context, id uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM runs WHERE follow_up_of = $1 ORDER BY created_at, id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// SetInherited records once what a follow-up starts with, and message in its events.
func (s *Store) SetInherited(ctx context.Context, id uuid.UUID, inherited, reason, message string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE runs SET inherited = $2, inherited_reason = nullif($3, '') WHERE id = $1 AND inherited IS NULL`, id, inherited, reason)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return appendRunEvent(ctx, tx, id, EventSystem, map[string]string{"message": message})
	})
}
