package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PermissionCheck asks whether a GitHub user can write to a repository.
type PermissionCheck struct {
	ID     uuid.UUID
	Repo   string
	Login  string
	UserID int64
}

// CanWrite has the gateway ask GitHub, and waits for the answer until ctx ends.
func (s *Store) CanWrite(ctx context.Context, repo, login string, userID int64) (bool, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `INSERT INTO github_permission_checks (repo, login, user_id) VALUES ($1, $2, $3) RETURNING id`,
		repo, login, userID).Scan(&id)
	if err != nil {
		return false, err
	}
	for {
		var can *bool
		var problem *string
		err := s.pool.QueryRow(ctx, `
			DELETE FROM github_permission_checks WHERE id = $1 AND (can_write IS NOT NULL OR problem IS NOT NULL)
			RETURNING can_write, problem`, id).Scan(&can, &problem)
		switch {
		case err == nil && can != nil:
			return *can, nil
		case err == nil:
			return false, errors.New(*problem)
		case !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil:
			return false, err
		}
		select {
		case <-ctx.Done():
			// Without an app, no gateway is there to forget it.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if _, err := s.pool.Exec(cleanup, `DELETE FROM github_permission_checks WHERE id = $1`, id); err != nil {
				return false, err
			}
			return false, errors.New("the gateway did not answer in time: it needs a GitHub App")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// PermissionChecks returns those without an answer, and forgets the ones that nobody waits for anymore.
func (s *Store) PermissionChecks(ctx context.Context) ([]PermissionCheck, error) {
	if _, err := s.pool.Exec(ctx, `DELETE FROM github_permission_checks WHERE asked_at < now() - interval '10 seconds'`); err != nil {
		return nil, err
	}
	rows, _ := s.pool.Query(ctx, `
		SELECT id, repo, login, user_id FROM github_permission_checks WHERE can_write IS NULL AND problem IS NULL ORDER BY asked_at`)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PermissionCheck])
}

// AnswerPermissionCheck records the answer, or the error that there was instead.
func (s *Store) AnswerPermissionCheck(ctx context.Context, id uuid.UUID, can bool, failure error) error {
	var answer *bool
	var problem *string
	if failure == nil {
		answer = &can
	} else {
		text := failure.Error()
		problem = &text
	}
	_, err := s.pool.Exec(ctx, `UPDATE github_permission_checks SET can_write = $2, problem = $3 WHERE id = $1`, id, answer, problem)
	return err
}

// Reply is the comment with a run's result.
type Reply struct {
	RunID uuid.UUID
	Issue int
	// Attempt counts from 1. After the first, an earlier one may have succeeded although nobody knows.
	Attempt int
}

// ClaimReply returns a reply that is due, or ErrNotFound. Nobody else gets it during the next minute, and whoever then
// does, tries again. The time between attempts doubles up to an hour.
func (s *Store) ClaimReply(ctx context.Context) (Reply, error) {
	var r Reply
	err := s.pool.QueryRow(ctx, `
		UPDATE github_replies SET attempts = attempts + 1,
			next_attempt_at = now() + least(interval '1 minute' * 2 ^ least(attempts, 6), interval '1 hour')
		WHERE run_id = (
			SELECT p.run_id FROM github_replies p JOIN runs r ON r.id = p.run_id
			WHERE p.status = 'pending' AND p.next_attempt_at <= now() AND r.ended_at IS NOT NULL
			ORDER BY p.next_attempt_at LIMIT 1 FOR UPDATE OF p SKIP LOCKED)
		RETURNING run_id, issue, attempts`).Scan(&r.RunID, &r.Issue, &r.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// SettleReply records that the result was posted, or that there will be no more attempts, and says so in the run's events.
func (s *Store) SettleReply(ctx context.Context, r Reply, posted bool, message string) error {
	status := "failed"
	if posted {
		status = "posted"
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE github_replies SET status = $2 WHERE run_id = $1 AND status = 'pending'`, r.RunID, status)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return appendRunEvent(ctx, tx, r.RunID, EventSystem, map[string]string{"message": message})
	})
}

func addReply(ctx context.Context, tx pgx.Tx, run uuid.UUID, issue int) error {
	if _, err := tx.Exec(ctx, `INSERT INTO github_replies (run_id, issue) VALUES ($1, $2)`, run, issue); err != nil {
		return fmt.Errorf("add reply: %w", err)
	}
	return nil
}
