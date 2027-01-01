package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/api"
	"terrarium/internal/catalog"
	"terrarium/internal/credentials"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

const (
	alice = "alice-token"
	bob   = "bob-token"
)

type env struct {
	st        *store.Store
	srv       *httptest.Server
	workflows *fakeWorkflows
}

// fakeWorkflows records the calls it gets, e.g. "start <run id>", and fails them with err.
type fakeWorkflows struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeWorkflows) record(what string, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, what+" "+id.String())
	return f.err
}

func (f *fakeWorkflows) Start(_ context.Context, id uuid.UUID) error  { return f.record("start", id) }
func (f *fakeWorkflows) Cancel(_ context.Context, id uuid.UUID) error { return f.record("cancel", id) }

// take returns the calls since the last take.
func (f *fakeWorkflows) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func newEnv(t *testing.T, eventPoll time.Duration) env {
	t.Helper()
	st := testutil.NewStore(t)
	cat, err := catalog.Load(filepath.Join("..", "..", "config", "presets.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"alice": alice, "bob": bob} {
		if _, err := st.EnsureUser(context.Background(), name, credentials.Hash(token)); err != nil {
			t.Fatal(err)
		}
	}
	workflows := &fakeWorkflows{}
	s := &api.Server{
		Store:      st,
		Catalog:    cat,
		LoginHosts: []string{"localhost"},
		SessionKey: []byte("test-session-key"),
		Workflows:  workflows,
		Log:        testutil.Logger(),
		EventPoll:  eventPoll,
		Repos:      run.Repos{"octo/hello"},
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return env{st: st, srv: srv, workflows: workflows}
}

func (e env) do(t *testing.T, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			r = strings.NewReader(s)
		} else {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, e.srv.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := specClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestAuth(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	for _, tc := range []struct{ name, header string }{
		{"missing", ""},
		{"not bearer", "Basic " + alice},
		{"empty bearer", "Bearer "},
		{"unknown token", "Bearer nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/runs", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			resp, err := http.DefaultClient.Do(req)
			g.Expect(err).NotTo(HaveOccurred())
			resp.Body.Close()
			g.Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
		})
	}
	g := NewWithT(t)
	code, body := e.do(t, http.MethodGet, "/whoami", alice, nil)
	g.Expect(code).To(Equal(http.StatusOK), "whoami: %v", body)
	g.Expect(body).To(HaveKeyWithValue("name", "alice"), "whoami")
	code, _ = e.do(t, http.MethodGet, "/healthz", "", nil)
	g.Expect(code).To(Equal(http.StatusOK), "healthz without auth")
}

type sseEvent struct {
	id   int64
	kind string
	data store.RunEvent
}

// openStream returns a channel of events that closes when the stream ends.
func (e env) openStream(t *testing.T, ctx context.Context, path, lastEventID string) <-chan sseEvent {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+alice)
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("sse: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	out := make(chan sseEvent, 100)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				ev.id, _ = strconv.ParseInt(strings.TrimPrefix(line, "id: "), 10, 64)
			case strings.HasPrefix(line, "event: "):
				ev.kind = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev.data)
			case line == "" && ev.id != 0:
				out <- ev
				ev = sseEvent{}
			}
		}
	}()
	return out
}

func next(t *testing.T, ch <-chan sseEvent) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("stream ended early")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return sseEvent{}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	code, first := e.do(t, http.MethodPost, "/login", "", map[string]string{"name": "  Carol "})
	g.Expect(code).To(Equal(http.StatusOK), "first login: %v", first)
	g.Expect(first).To(And(HaveKeyWithValue("name", "carol"), HaveKeyWithValue("created", true)), "first login")
	g.Expect(first["token"]).To(HavePrefix("trm_"), "first login")
	_, again := e.do(t, http.MethodPost, "/login", "", map[string]string{"name": "carol"})
	g.Expect(again).To(And(HaveKeyWithValue("token", first["token"]), HaveKeyWithValue("created", false)), "second login")
	token := first["token"].(string)
	code, me := e.do(t, http.MethodGet, "/whoami", token, nil)
	g.Expect(code).To(Equal(http.StatusOK), "whoami with login token: %v", me)
	g.Expect(me).To(HaveKeyWithValue("name", "carol"), "whoami with login token")
	for _, name := range []string{"", "-x", "has space", "ünï", strings.Repeat("a", 40)} {
		t.Run(fmt.Sprintf("name %q", name), func(t *testing.T) {
			code, _ := e.do(t, http.MethodPost, "/login", "", map[string]string{"name": name})
			NewWithT(t).Expect(code).To(Equal(http.StatusBadRequest))
		})
	}
}

func TestLoginOnlyOnAllowedHosts(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	for host, want := range map[string]int{
		"":                      http.StatusOK, // Host is 127.0.0.1:<port>
		"localhost:3000":        http.StatusOK,
		"[::1]:3000":            http.StatusOK,
		"myhost.tailnet.ts.net": http.StatusForbidden,
		"192.168.1.10:3000":     http.StatusForbidden,
	} {
		t.Run(fmt.Sprintf("host %q", host), func(t *testing.T) {
			g := NewWithT(t)
			req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/login", strings.NewReader(`{"name":"dave"}`))
			if host != "" {
				req.Header.Set("X-Forwarded-Host", host)
			}
			resp, err := http.DefaultClient.Do(req)
			g.Expect(err).NotTo(HaveOccurred())
			resp.Body.Close()
			g.Expect(resp.StatusCode).To(Equal(want))
		})
	}
}
