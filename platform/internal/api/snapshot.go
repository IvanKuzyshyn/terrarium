package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"terrarium/internal/authz"
	"terrarium/internal/orchestration"
	"terrarium/internal/store"
)

var errSnapshotDamaged = errors.New("the stored snapshot does not match its checksum")

func (s *Server) downloadSnapshot(w http.ResponseWriter, r *http.Request) {
	rn, err := s.runFor(r.Context(), r.PathValue("id"), authz.DownloadSnapshot)
	if err == nil {
		err = downloadable(rn.Snapshot)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	object, err := s.Snapshots.Get(r.Context(), orchestration.SnapshotKey(rn.ID, rn.Snapshot.SHA256))
	if errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, "the snapshot is no longer in the storage")
		return
	}
	if err != nil {
		s.Log.Error("get snapshot", "run", rn.ID, "err", err)
		writeError(w, http.StatusServiceUnavailable, "the snapshot storage cannot be read now, try again later")
		return
	}
	defer object.Close()
	// Before anything is sent, so that nobody gets a snapshot without a trace.
	if err := s.Store.AppendRunEvent(r.Context(), rn.ID, store.EventSystem,
		map[string]string{"message": owner(r.Context()) + " downloaded the snapshot"}); err != nil {
		s.internal(w, err)
		return
	}
	// An agent decides what is in the archive, so a browser must only ever save it.
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="terrarium-%s.tar.gz"`, rn.ID))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(rn.Snapshot.Bytes, 10))
	err = copyVerified(w, object, rn.Snapshot)
	if err == nil || r.Context().Err() != nil {
		return
	}
	s.Log.Error("send snapshot", "run", rn.ID, "err", err)
	if errors.Is(err, errSnapshotDamaged) {
		// The client only sees a download that breaks off.
		err := s.Store.AppendRunEvent(context.WithoutCancel(r.Context()), rn.ID, store.EventSystem,
			map[string]string{"message": "the download was stopped: " + errSnapshotDamaged.Error()})
		if err != nil {
			s.Log.Error("send snapshot", "run", rn.ID, "err", err)
		}
	}
}

// downloadable returns why there is nothing to download, if so.
func downloadable(n store.Snapshot) error {
	switch {
	case n.Status == store.SnapshotPending:
		return &clientError{http.StatusConflict, "the snapshot is still being saved"}
	case n.Status == store.SnapshotExpired, n.ExpiresAt != nil && n.ExpiresAt.Before(time.Now()):
		return &clientError{http.StatusNotFound, "the snapshot has expired"}
	case n.Status == store.SnapshotMissing:
		return &clientError{http.StatusNotFound, "the run has no snapshot: " + n.Reason}
	case n.Status != store.SnapshotAvailable:
		return &clientError{http.StatusNotFound, "the run has no snapshot"}
	}
	return nil
}

// copyVerified holds the last byte back until the checksum is known to be right. A damaged snapshot is then
// shorter than the announced length, which every client reports as a failed download, and up to 1 GiB need
// not be stored here first.
func copyVerified(w io.Writer, object io.Reader, n store.Snapshot) error {
	sum := sha256.New()
	object = io.TeeReader(object, sum)
	if _, err := io.CopyN(w, object, n.Bytes-1); err == io.EOF {
		return errSnapshotDamaged
	} else if err != nil {
		return err
	}
	last, err := io.ReadAll(io.LimitReader(object, 2))
	if err != nil {
		return err
	}
	if len(last) != 1 || !bytes.Equal(sum.Sum(nil), n.SHA256) {
		return errSnapshotDamaged
	}
	_, err = w.Write(last)
	return err
}
