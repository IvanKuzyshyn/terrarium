package api_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/orchestration"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

const archive = "what an agent left behind"

// ended creates a run of alice that has ended with a snapshot.
func (e env) ended(t *testing.T) uuid.UUID {
	t.Helper()
	id := e.createRun(t, alice, "r")
	e.transition(t, id, run.StatusRunning)
	e.transition(t, id, run.StatusSucceeded)
	sum := sha256.Sum256([]byte(archive))
	expires := time.Now().Add(time.Hour)
	e.settle(t, id, store.Snapshot{Status: store.SnapshotAvailable, Bytes: int64(len(archive)), SHA256: sum[:], ExpiresAt: &expires})
	e.bucket.Set(orchestration.SnapshotKey(id, sum[:]), []byte(archive))
	e.workflows.take()
	return id
}

func (e env) settle(t *testing.T, id uuid.UUID, n store.Snapshot) {
	t.Helper()
	if err := e.st.SettleSnapshot(t.Context(), id, n); err != nil {
		t.Fatal(err)
	}
}

// download returns the error of reading the body separately: that is how a broken-off download shows.
func (e env) download(t *testing.T, id uuid.UUID, token string) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.srv.URL+"/runs/"+id.String()+"/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp, string(body), err
}

// messages lists what the run's events of a kind say.
func (e env) messages(t *testing.T, id uuid.UUID, kind string) (out []any) {
	t.Helper()
	for _, ev := range testutil.MustEvents(t, e.st, id) {
		if ev.Kind == kind {
			out = append(out, testutil.Payload(ev)["message"])
		}
	}
	return out
}

// Who may do what, over HTTP with both kinds of token and over MCP. Every answer with a run says the same.
func TestAuthorization(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	all := []any{"cancel", "follow_up", "download_snapshot"}
	for name, c := range map[string]struct {
		user    string
		token   string
		allowed bool
	}{
		"owner, API token":      {"alice", alice, true},
		"owner, session":        {"alice", e.loginByCode(t, "alice"), true},
		"admin, API token":      {"root", root, true},
		"admin, session":        {"root", e.loginByCode(t, "root"), true},
		"other user, API token": {"bob", bob, false},
		"other user, session":   {"bob", e.loginByCode(t, "bob"), false},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			mcp := e.mcp(t, c.token)
			status := func(ok int) int {
				if c.allowed {
					return ok
				}
				return http.StatusForbidden
			}
			refusal := BeEmpty()
			actions := ConsistOf(all...)
			if !c.allowed {
				refusal = ContainSubstring("only the run's owner (alice) or an admin can")
				actions = BeEmpty()
			}

			done := e.ended(t)
			path := "/runs/" + done.String()
			code, body := e.do(t, http.MethodGet, path, c.token, nil)
			g.Expect(code).To(Equal(http.StatusOK), "everyone can view")
			g.Expect(body["allowed_actions"]).To(actions)
			code, body = e.do(t, http.MethodGet, "/runs", c.token, nil)
			g.Expect(code).To(Equal(http.StatusOK))
			g.Expect(body["runs"]).To(ContainElement(And(HaveKeyWithValue("id", done.String()), HaveKeyWithValue("allowed_actions", actions))))
			code, _ = e.do(t, http.MethodGet, path+"/events", c.token, nil)
			g.Expect(code).To(Equal(http.StatusOK))
			got, toolErr := call(t, mcp, "get_run", map[string]any{"id": done.String()})
			g.Expect(toolErr).To(BeEmpty())
			g.Expect(got["allowed_actions"]).To(actions)

			var trace []any
			resp, content, err := e.download(t, done, c.token)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(resp.StatusCode).To(Equal(status(http.StatusOK)))
			if c.allowed {
				g.Expect(content).To(Equal(archive))
				trace = append(trace, c.user+" downloaded the snapshot")
			}
			code, body = e.do(t, http.MethodPost, path+"/follow-up", c.token, map[string]any{"prompt": "go on"})
			g.Expect(code).To(Equal(status(http.StatusAccepted)))
			if c.allowed {
				g.Expect(body["owner"]).To(Equal(c.user), "it belongs to whoever starts it")
				trace = append(trace, "continued by "+c.user+" in run "+body["id"].(string))
			}
			got, toolErr = call(t, mcp, "follow_up_run", map[string]any{"id": done.String(), "prompt": "go on"})
			g.Expect(toolErr).To(refusal)
			if c.allowed {
				g.Expect(got["owner"]).To(Equal(c.user))
				trace = append(trace, "continued by "+c.user+" in run "+got["id"].(string))
			}
			g.Expect(e.messages(t, done, store.EventSystem)).To(Equal(trace))

			viaHTTP, viaMCP := e.createRun(t, alice, "r"), e.createRun(t, alice, "r")
			code, _ = e.do(t, http.MethodPost, "/runs/"+viaHTTP.String()+"/cancel", c.token, nil)
			g.Expect(code).To(Equal(status(http.StatusOK)))
			_, toolErr = call(t, mcp, "cancel_run", map[string]any{"id": viaMCP.String()})
			g.Expect(toolErr).To(refusal)
			for _, id := range []uuid.UUID{viaHTTP, viaMCP} {
				want := []any{"run created"}
				if c.allowed {
					want = append(want, "cancelled by "+c.user)
				}
				g.Expect(e.messages(t, id, store.EventLifecycle)).To(Equal(want))
			}
		})
	}
}

func TestDownloadSnapshot(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	id := e.ended(t)
	resp, _, err := e.download(t, id, alice)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(resp.ContentLength).To(Equal(int64(len(archive))))
	for name, want := range map[string]string{
		"Content-Type": "application/gzip", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store",
		"Content-Disposition": `attachment; filename="terrarium-` + id.String() + `.tar.gz"`,
	} {
		g.Expect(resp.Header.Get(name)).To(Equal(want), name)
	}
	code, _ := e.do(t, http.MethodGet, "/runs/"+id.String()+"/snapshot", alice, nil)
	g.Expect(code).To(Equal(http.StatusOK), "as openapi.yaml says")
}

// Nobody must take a damaged snapshot for a whole one.
func TestDownloadOfADamagedSnapshotFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	for name, stored := range map[string][]byte{
		"changed": bytes.ToUpper([]byte(archive)), "last byte changed": []byte(archive[:len(archive)-1] + "!"),
		"shorter": []byte(archive[:5]), "longer": []byte(archive + "!"), "empty": {},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			id := e.ended(t)
			e.bucket.Set(orchestration.SnapshotKey(id, testutil.MustRun(t, e.st, id).Snapshot.SHA256), stored)
			_, content, err := e.download(t, id, alice)
			g.Expect(err).To(MatchError(io.ErrUnexpectedEOF))
			g.Expect(len(content)).To(BeNumerically("<", len(archive)))
			g.Eventually(func() []any { return e.messages(t, id, store.EventSystem) }).Should(Equal([]any{
				"alice downloaded the snapshot", "the download was stopped: the stored snapshot does not match its checksum"}))
		})
	}
}

func TestNothingToDownload(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	past := time.Now().Add(-time.Second)
	ended := func(n store.Snapshot) uuid.UUID {
		id := e.createRun(t, alice, "r")
		e.transition(t, id, run.StatusRunning)
		e.transition(t, id, run.StatusSucceeded)
		if n.Status != "" {
			e.settle(t, id, n)
		}
		return id
	}
	refused := func(id uuid.UUID, status int, says string) {
		t.Helper()
		code, body := e.do(t, http.MethodGet, "/runs/"+id.String()+"/snapshot", alice, nil)
		g.Expect(code).To(Equal(status))
		g.Expect(body["error"]).To(ContainSubstring(says))
		g.Expect(e.messages(t, id, store.EventSystem)).To(BeEmpty(), "nobody got anything")
	}
	refused(uuid.New(), http.StatusNotFound, "run not found")
	refused(e.createRun(t, alice, "r"), http.StatusNotFound, "the run has no snapshot")
	refused(ended(store.Snapshot{}), http.StatusConflict, "still being saved")
	refused(ended(store.Snapshot{Status: store.SnapshotMissing, Reason: "too large"}), http.StatusNotFound, "no snapshot: too large")
	refused(ended(store.Snapshot{Status: store.SnapshotAvailable, Bytes: 1, SHA256: []byte("x"), ExpiresAt: &past}), http.StatusNotFound, "has expired")
	future := time.Now().Add(time.Hour)
	refused(ended(store.Snapshot{Status: store.SnapshotAvailable, Bytes: 1, SHA256: []byte("x"), ExpiresAt: &future}), http.StatusNotFound, "no longer in the storage")
	id := e.ended(t)
	e.bucket.GetErr = errors.New("connection refused")
	refused(id, http.StatusServiceUnavailable, "cannot be read now")
}
