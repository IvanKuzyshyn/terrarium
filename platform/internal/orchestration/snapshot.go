package orchestration

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/credentials"
	"terrarium/internal/sandbox"
	"terrarium/internal/snapshot"
	"terrarium/internal/store"
)

const (
	snapshotPrefix    = "runs/"
	snapshotRetention = 30 * 24 * time.Hour
	maxSnapshotReason = 500
)

// Bucket is where snapshots are kept.
type Bucket interface {
	// Put stores the whole object or nothing.
	Put(ctx context.Context, key string, content io.ReadSeeker, sha256 []byte) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Keys(ctx context.Context, prefix string) iter.Seq2[string, error]
}

// snapshotKey contains the checksum, so an attempt that was given up but still runs cannot replace the
// snapshot that another one has recorded.
func snapshotKey(id uuid.UUID, sha256 []byte) string {
	return snapshotPrefix + id.String() + "/" + hex.EncodeToString(sha256) + ".tar.gz"
}

func missing(reason string) store.Snapshot {
	reason = strings.ToValidUTF8(reason[:min(len(reason), maxSnapshotReason)], "")
	return store.Snapshot{Status: store.SnapshotMissing, Reason: reason}
}

// SaveSnapshot archives the workspace and the transcript of an ended run. If there is nothing to archive or
// it is not acceptable, it records why; other errors are worth another attempt.
func (a *Activities) SaveSnapshot(ctx context.Context, id uuid.UUID) error {
	defer heartbeat(ctx)()
	r, err := a.Store.GetRun(ctx, id)
	if err != nil || r.Snapshot.Status != store.SnapshotPending {
		return err
	}
	sb, err := a.Sandboxes.Get(ctx, id)
	if errors.Is(err, sandbox.ErrNotFound) || (err == nil && !sb.Running) {
		return a.Store.SettleSnapshot(ctx, id, missing("the sandbox was already gone"))
	}
	if err != nil {
		return err
	}
	file, release, err := a.snapshotFile(ctx)
	if err != nil {
		return err
	}
	defer release()

	archive, err := a.client(sb).GetSnapshot(ctx)
	if err != nil {
		return err
	}
	defer archive.Close()
	sum := sha256.New()
	err = snapshot.Pack(io.MultiWriter(file, sum), archive, a.runSecrets(id), snapshot.MaxBytes)
	switch {
	case errors.Is(err, snapshot.ErrTooLarge):
		return a.Store.SettleSnapshot(ctx, id, missing(fmt.Sprintf("workspace and transcript are over the limit of %d GiB or %d files",
			snapshot.MaxBytes>>30, snapshot.MaxEntries)))
	case errors.Is(err, snapshot.ErrInvalid):
		return a.Store.SettleSnapshot(ctx, id, missing(err.Error()))
	case err != nil:
		return fmt.Errorf("archiving the workspace: %w", err)
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	checksum := sum.Sum(nil)
	if err := a.Snapshots.Put(ctx, snapshotKey(id, checksum), file, checksum); err != nil {
		return fmt.Errorf("storing the snapshot: %w", err)
	}
	expires := time.Now().Add(snapshotRetention)
	return a.Store.SettleSnapshot(ctx, id, store.Snapshot{Status: store.SnapshotAvailable, Bytes: size, SHA256: checksum, ExpiresAt: &expires})
}

// GiveUpSnapshot records that no attempt succeeded. A snapshot that the last one did record stays.
func (a *Activities) GiveUpSnapshot(ctx context.Context, id uuid.UUID, reason string) error {
	return a.Store.SettleSnapshot(ctx, id, missing(reason))
}

// RestoreSnapshot puts the workspace and the transcript of run `from` into the sandbox of run `to`, in place
// of what is there. It can be repeated.
func (a *Activities) RestoreSnapshot(ctx context.Context, from, to uuid.UUID) error {
	defer heartbeat(ctx)()
	r, err := a.Store.GetRun(ctx, from)
	if err != nil {
		return err
	}
	if r.Snapshot.Status != store.SnapshotAvailable {
		return temporal.NewNonRetryableApplicationError("the run has no snapshot", "", nil)
	}
	sb, err := a.Sandboxes.Get(ctx, to)
	if err != nil {
		return err
	}
	file, release, err := a.snapshotFile(ctx)
	if err != nil {
		return err
	}
	defer release()

	object, err := a.Snapshots.Get(ctx, snapshotKey(from, r.Snapshot.SHA256))
	if err != nil {
		return err
	}
	defer object.Close()
	// Checked completely before any of it is unpacked.
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(object, r.Snapshot.Bytes+1)); err != nil {
		return err
	}
	if !bytes.Equal(sum.Sum(nil), r.Snapshot.SHA256) {
		return temporal.NewNonRetryableApplicationError("the snapshot is damaged: its checksum is wrong", "", nil)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	archive, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	return a.client(sb).PutSnapshot(ctx, archive)
}

// snapshotFile returns a temporary file, once there is a slot for it.
func (a *Activities) snapshotFile(ctx context.Context) (file *os.File, release func(), err error) {
	select {
	case a.SnapshotSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	file, err = os.CreateTemp("", "snapshot-*")
	if err != nil {
		<-a.SnapshotSlots
		return nil, nil, err
	}
	// Without a name it is gone as soon as it is closed, also if the worker is killed.
	os.Remove(file.Name())
	return file, func() { file.Close(); <-a.SnapshotSlots }, nil
}

// runSecrets lists the secrets of a run's sandbox in the forms in which they turn up in files. They are
// useless once the run has ended, but a snapshot can be downloaded and its content is sent to a model again.
func (a *Activities) runSecrets(id uuid.UUID) []string {
	secret := credentials.GatewaySecret(a.SessionKey, id.String())
	return []string{
		secret,
		// Basic authentication, as curl and git print it.
		base64.RawStdEncoding.EncodeToString([]byte(credentials.ProxyUser + ":" + secret)),
		credentials.SandboxToken(a.SessionKey, id.String()),
	}
}
