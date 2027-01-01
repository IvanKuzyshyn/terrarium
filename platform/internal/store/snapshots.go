package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Snapshot statuses. A run gets one of the first two when it ends.
const (
	SnapshotPending   = "pending" // the sandbox is kept until this changes
	SnapshotMissing   = "missing"
	SnapshotAvailable = "available"
	SnapshotExpired   = "expired"
)

// Snapshot says what became of a run's workspace. An empty status means that the run has not ended, or
// ended before there were snapshots.
type Snapshot struct {
	Status string
	// Reason is why it is missing.
	Reason    string
	Bytes     int64
	SHA256    []byte
	ExpiresAt *time.Time
}

// SettleSnapshot replaces a pending snapshot. If it is no longer pending, it stays as it is.
func (s *Store) SettleSnapshot(ctx context.Context, id uuid.UUID, n Snapshot) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE runs SET snapshot_status = $2, snapshot_reason = nullif($3, ''), snapshot_bytes = nullif($4, 0),
			snapshot_sha256 = $5, snapshot_expires_at = $6
		WHERE id = $1 AND snapshot_status = 'pending'`, id, n.Status, n.Reason, n.Bytes, n.SHA256, n.ExpiresAt)
	return err
}

// PendingSnapshots returns the ended runs whose snapshot is not settled.
func (s *Store) PendingSnapshots(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM runs WHERE snapshot_status = 'pending'`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// ExpireSnapshots marks the snapshots whose time is over.
func (s *Store) ExpireSnapshots(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE runs SET snapshot_status = 'expired' WHERE snapshot_status = 'available' AND snapshot_expires_at <= now()`)
	return err
}
