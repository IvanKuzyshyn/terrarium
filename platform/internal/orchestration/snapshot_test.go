package orchestration

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/credentials"
	"terrarium/internal/run"
	"terrarium/internal/snapshot"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

// ended creates a run with a file in its workspace and ends it.
func (e env) ended(t *testing.T, status, content string) uuid.UUID {
	t.Helper()
	g := NewWithT(t)
	id := e.provisioned(t, testutil.Spec(run.HarnessClaude))
	e.writeFile(t, id, "work/file", content)
	_, err := e.st.TransitionRun(t.Context(), id, status, "test")
	g.Expect(err).NotTo(HaveOccurred())
	return id
}

func (e env) writeFile(t *testing.T, id uuid.UUID, name, content string) {
	t.Helper()
	p := filepath.Join(e.fleet.Home(id), name)
	NewWithT(t).Expect(errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(content), 0o644))).To(Succeed())
}

func (e env) snapshot(t *testing.T, id uuid.UUID) store.Snapshot {
	t.Helper()
	return testutil.MustRun(t, e.st, id).Snapshot
}

func TestSnapshotAfterEveryOutcome(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, status := range []string{run.StatusSucceeded, run.StatusFailed, run.StatusNeedsInput, run.StatusCancelled} {
		g := NewWithT(t)
		id := e.ended(t, status, "text of "+status)
		g.Expect(e.snapshot(t, id)).To(Equal(store.Snapshot{Status: store.SnapshotPending}))
		for range 2 { // the second attempt finds it recorded
			g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, id)).To(Succeed())
		}
		got := e.snapshot(t, id)
		object, err := e.bucket.Get(t.Context(), SnapshotKey(id, got.SHA256))
		g.Expect(err).NotTo(HaveOccurred())
		data, _ := io.ReadAll(object)
		sum := sha256.Sum256(data)
		g.Expect(got.Status).To(Equal(store.SnapshotAvailable))
		g.Expect(got.SHA256).To(Equal(sum[:]))
		g.Expect(got.Bytes).To(BeEquivalentTo(len(data)))
		g.Expect(*got.ExpiresAt).To(BeTemporally("~", time.Now().Add(30*24*time.Hour), time.Minute))
		g.Expect(testutil.MustRun(t, e.st, id).Status).To(Equal(status))

		next := e.provisioned(t, testutil.Spec(run.HarnessClaude))
		e.writeFile(t, next, "work/clone", "x")
		g.Expect(e.do(t.Context(), e.a.RestoreSnapshot, nil, id, next)).To(Succeed())
		g.Expect(os.ReadFile(filepath.Join(e.fleet.Home(next), "work/file"))).To(Equal([]byte("text of " + status)))
		g.Expect(filepath.Join(e.fleet.Home(next), "work/clone")).NotTo(BeAnExistingFile())
	}
	NewWithT(t).Expect(e.bucket.All()).To(HaveLen(4))
}

func TestSnapshotMissing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		prepare func(e env, id uuid.UUID)
		reason  string
	}{
		"sandbox lost": {func(e env, id uuid.UUID) { e.fleet.Lose(id) }, "the sandbox was already gone"},
		"too large": {func(e env, id uuid.UUID) {
			os.Truncate(filepath.Join(e.fleet.Home(id), "work/file"), snapshot.MaxBytes)
		}, "workspace and transcript are over the limit of 1 GiB or 250000 files"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			id := e.ended(t, run.StatusSucceeded, "x")
			c.prepare(e, id)
			g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, id)).To(Succeed(), "another attempt would not help")
			g.Expect(e.snapshot(t, id)).To(Equal(store.Snapshot{Status: store.SnapshotMissing, Reason: c.reason}))
			g.Expect(e.bucket.All()).To(BeEmpty())
			g.Expect(testutil.MustRun(t, e.st, id).Status).To(Equal(run.StatusSucceeded))
			g.Expect(e.do(t.Context(), e.a.RestoreSnapshot, nil, id, id)).To(MatchError(ContainSubstring("the earlier run has no snapshot: " + c.reason)))
		})
	}

	g := NewWithT(t)
	e := newEnv(t)
	id := testutil.CreateRun(t, e.st, testutil.Spec(run.HarnessClaude))
	_, err := e.st.CancelRun(t.Context(), id, "alice")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.snapshot(t, id)).To(Equal(missing("the run never had a sandbox")))
}

// A worker dies at different points of the upload, and the workspace has changed when the next one starts.
func TestSnapshotAfterAWorkerDied(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]bool{"during the upload": false, "before recording it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			e := newEnv(t)
			id := e.ended(t, run.StatusSucceeded, "first")
			ctx, die := context.WithCancel(t.Context())
			e.bucket.PutErr = func() error {
				die()
				if stored {
					return nil
				}
				return context.Canceled
			}
			g.Expect(e.do(ctx, e.a.SaveSnapshot, nil, id)).NotTo(Succeed())
			g.Expect(e.snapshot(t, id).Status).To(Equal(store.SnapshotPending))
			r := &Reconciler{Store: e.st, Snapshots: e.bucket, Log: testutil.Logger()}
			r.SweepSnapshots(t.Context())
			if stored {
				g.Expect(e.bucket.All()).To(HaveLen(1), "nothing is deleted while an attempt may still record it")
			}

			e.bucket.PutErr = nil
			e.writeFile(t, id, "work/file", "second")
			g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, id)).To(Succeed())
			r.SweepSnapshots(t.Context())
			g.Expect(e.bucket.All()).To(Equal([]string{SnapshotKey(id, e.snapshot(t, id).SHA256)}))
		})
	}
}

func TestSnapshotWaitsForASlot(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := e.ended(t, run.StatusSucceeded, "x")
	e.a.SnapshotSlots <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	g.Expect(e.do(ctx, e.a.SaveSnapshot, nil, id)).NotTo(Succeed())
	<-e.a.SnapshotSlots
	g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, id)).To(Succeed())
	g.Expect(e.a.SnapshotSlots).To(BeEmpty())
}

func TestRestoreChecksTheChecksum(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	from := e.ended(t, run.StatusSucceeded, "x")
	g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, from)).To(Succeed())
	var other bytes.Buffer
	gz := gzip.NewWriter(&other)
	gz.Close()
	e.bucket.Set(e.bucket.All()[0], other.Bytes())
	to := e.provisioned(t, testutil.Spec(run.HarnessClaude))
	e.writeFile(t, to, "work/file", "untouched")
	g.Expect(e.do(t.Context(), e.a.RestoreSnapshot, nil, from, to)).To(MatchError(ContainSubstring("damaged")))
	g.Expect(os.ReadFile(filepath.Join(e.fleet.Home(to), "work/file"))).To(Equal([]byte("untouched")))
}

func TestSnapshotHasNoSecrets(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	id := e.ended(t, run.StatusSucceeded, "")
	gatewaySecret := credentials.GatewaySecret(sessionKey, id.String())
	basic := base64.StdEncoding.EncodeToString([]byte(credentials.ProxyUser + ":" + gatewaySecret))
	e.writeFile(t, id, "work/file", "ANTHROPIC_AUTH_TOKEN="+credentials.Placeholder(gatewaySecret)+"\nProxy-Authorization: Basic "+basic+
		"\n"+credentials.SandboxToken(sessionKey, id.String())+"\nplanted-marker")
	g.Expect(e.do(t.Context(), e.a.SaveSnapshot, nil, id)).To(Succeed())
	object, err := e.bucket.Get(t.Context(), e.bucket.All()[0])
	g.Expect(err).NotTo(HaveOccurred())
	gz, err := gzip.NewReader(object)
	g.Expect(err).NotTo(HaveOccurred())
	data, err := io.ReadAll(gz)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(string(data)).To(And(ContainSubstring("planted-marker"), Not(ContainSubstring(gatewaySecret)),
		Not(ContainSubstring(basic)), Not(ContainSubstring(credentials.SandboxToken(sessionKey, id.String())))))
}

func TestSweepSnapshots(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	settle := func(expires time.Time) (uuid.UUID, string) {
		id := e.ended(t, run.StatusSucceeded, "x")
		g.Expect(e.st.SettleSnapshot(t.Context(), id, store.Snapshot{Status: store.SnapshotAvailable, Bytes: 1, SHA256: []byte("sum"), ExpiresAt: &expires})).To(Succeed())
		key := SnapshotKey(id, []byte("sum"))
		e.bucket.Set(key, nil)
		return id, key
	}
	kept, keptKey := settle(time.Now().Add(time.Hour))
	expired, _ := settle(time.Now().Add(-time.Second))
	e.bucket.Set(SnapshotKey(uuid.New(), []byte("sum")), nil) // no such run
	e.bucket.Set("runs/something else", nil)
	e.bucket.Set("backups/monday", nil)
	(&Reconciler{Store: e.st, Snapshots: e.bucket, Log: testutil.Logger()}).SweepSnapshots(t.Context())
	g.Expect(e.bucket.All()).To(ConsistOf(keptKey, "runs/something else", "backups/monday"))
	g.Expect(e.snapshot(t, kept).Status).To(Equal(store.SnapshotAvailable))
	g.Expect(e.snapshot(t, expired)).To(And(HaveField("Status", store.SnapshotExpired), HaveField("Bytes", BeEquivalentTo(1))))
}
