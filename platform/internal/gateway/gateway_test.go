package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"terrarium/internal/pricing"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/credentials"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

const (
	realAnthropicKey = "real-anthropic-key-SECRET"
	realOpenAIKey    = "real-openai-key-SECRET"

	claudeRequest = `{"model":"claude-sonnet-5-5"}`
	codexRequest  = `{"model":"gpt-6.1-sol"}`
)

func TestMain(m *testing.M) {
	flag.Parse()
	if !testing.Verbose() {
		slog.SetDefault(slog.New(slog.DiscardHandler))
	}
	testutil.Main(m)
}

// fakeStore is an in-memory Store.
type fakeStore struct {
	mu      sync.Mutex
	runs    map[string]*store.GatewayRun
	events  []fakeEvent
	failApp bool
	// failUsage is how many more times AddUsage fails.
	failUsage  int
	incomplete bool
}

type fakeEvent struct {
	run     uuid.UUID
	kind    string
	payload map[string]any
}

func newFakeStore() *fakeStore { return &fakeStore{runs: map[string]*store.GatewayRun{}} }

func (f *fakeStore) GatewayRunBySecretHash(_ context.Context, hash []byte) (store.GatewayRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.runs[string(hash)]
	if !ok {
		return store.GatewayRun{}, store.ErrNotFound
	}
	return *s, nil
}

func (f *fakeStore) AddUsage(_ context.Context, id uuid.UUID, n int64, cost float64, complete bool) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUsage > 0 {
		f.failUsage--
		return 0, fmt.Errorf("db down")
	}
	for _, s := range f.runs {
		if s.ID == id {
			s.TokensUsed += n
			s.CostUSD += cost
			f.incomplete = f.incomplete || !complete
			return s.TokensUsed, nil
		}
	}
	return 0, store.ErrNotFound
}

func (f *fakeStore) AppendRunEvent(_ context.Context, id uuid.UUID, kind string, payload any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failApp {
		return fmt.Errorf("db down")
	}
	f.events = append(f.events, fakeEvent{id, kind, payload.(map[string]any)})
	return nil
}

func (f *fakeStore) add(harness, status string, budget, used int64, allow ...string) (string, uuid.UUID) {
	secret := credentials.NewSecret()
	id := uuid.New()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[string(credentials.Hash(secret))] = &store.GatewayRun{
		ID: id, Status: status, Harness: harness, Allow: allow, Limits: run.Limits{TokenBudget: budget, CostUSD: 1}, TokensUsed: used,
	}
	return secret, id
}

func (f *fakeStore) setBranch(id uuid.UUID, branch string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.runs {
		if s.ID == id {
			s.Branch = branch
		}
	}
}

func (f *fakeStore) used(id uuid.UUID) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.runs {
		if s.ID == id {
			return s.TokensUsed
		}
	}
	return -1
}

func (f *fakeStore) eventsFor(id uuid.UUID) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, e := range f.events {
		if e.run == id && e.kind == store.EventEgress {
			out = append(out, e.payload)
		}
	}
	return out
}

// env wires a gateway to fake upstreams. Swap the handler fields per test.
type env struct {
	t         *testing.T
	st        *fakeStore
	gw        *Gateway
	inference *httptest.Server
	proxy     *httptest.Server

	anthropic atomic.Pointer[http.HandlerFunc]
	openai    atomic.Pointer[http.HandlerFunc]
	upstreamN atomic.Int64
}

func delegate(p *atomic.Pointer[http.HandlerFunc], n *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h := p.Load()
		if h == nil {
			http.Error(w, "no handler", http.StatusTeapot)
			return
		}
		(*h)(w, r)
	})
}

func (e *env) setAnthropic(h http.HandlerFunc) { e.anthropic.Store(&h) }
func (e *env) setOpenAI(h http.HandlerFunc)    { e.openai.Store(&h) }

func writeKey(t *testing.T, path, key string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newEnv configures both API keys. Tests for missing keys use newEnvKeys.
func newEnv(t *testing.T, st Store) *env {
	t.Helper()
	return newEnvKeys(t, st, "  "+realAnthropicKey+"\n", realOpenAIKey)
}

// newEnvKeys writes the given key files. An empty key leaves an empty file, which is what an unset
// compose secret looks like.
func newEnvKeys(t *testing.T, st Store, anthropicKey, openaiKey string) *env {
	t.Helper()
	e := &env{t: t}
	prices, err := pricing.Load(filepath.Join("..", "..", "config", "pricing.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if fs, ok := st.(*fakeStore); ok {
		e.st = fs
	}
	anthropic := httptest.NewServer(delegate(&e.anthropic, &e.upstreamN))
	openai := httptest.NewServer(delegate(&e.openai, &e.upstreamN))
	t.Cleanup(anthropic.Close)
	t.Cleanup(openai.Close)

	dir := t.TempDir()
	anthropicFile := filepath.Join(dir, "anthropic_api_key")
	openaiFile := filepath.Join(dir, "openai_api_key")
	writeKey(t, anthropicFile, anthropicKey)
	writeKey(t, openaiFile, openaiKey)

	echo := echoServer(t)
	e.gw = &Gateway{
		Store:            st,
		Pricing:          prices,
		AnthropicKeyFile: anthropicFile,
		OpenAIKeyFile:    openaiFile,
		AnthropicBaseURL: anthropic.URL,
		OpenAIBaseURL:    openai.URL + "/v1",
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "example.test:443" {
				addr = echo
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
	e.inference = httptest.NewServer(e.gw.Handler())
	e.proxy = httptest.NewServer(e.gw.ProxyHandler())
	t.Cleanup(e.inference.Close)
	t.Cleanup(e.proxy.Close)
	return e
}

func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

type resp struct {
	status int
	header http.Header
	body   string
}

func (e *env) do(method, path, auth, body string, hdr ...string) resp {
	e.t.Helper()
	req, err := http.NewRequest(method, e.inference.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return resp{r.StatusCode, r.Header, string(b)}
}

// assertNoSecrets checks nothing real reached the sandbox.
func assertNoSecrets(t *testing.T, r resp, extra ...string) {
	t.Helper()
	g := NewWithT(t)
	all := r.body
	for k, v := range r.header {
		all += k + strings.Join(v, ",")
	}
	for _, s := range append([]string{realAnthropicKey, realOpenAIKey}, extra...) {
		// Assert on a bool so a failure never prints the secret.
		g.Expect(strings.Contains(all, s)).To(BeFalse(), "response leaks a real credential")
	}
}

func bearer(secret string) string { return "Bearer " + credentials.Placeholder(secret) }

// waitFor polls because usage is reported when the proxy closes the upstream body, which can
// happen just after the client has read the last byte.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	NewWithT(t).Eventually(cond, 3*time.Second, 5*time.Millisecond).Should(BeTrue(), "condition not met")
}

func TestHealthz(t *testing.T) {
	g := NewWithT(t)
	e := newEnv(t, newFakeStore())
	r := e.do("GET", "/healthz", "", "")
	g.Expect(r.status).To(Equal(200))
	g.Expect(strings.TrimSpace(r.body)).To(Equal(`{"ok":true}`))
}

// clientCredentials are headers a sandbox could send to act as someone else upstream.
func clientCredentials() []string {
	var hdr []string
	for _, h := range clientCredentialHeaders {
		if h != "Authorization" { // carries the placeholder
			hdr = append(hdr, h, "client-supplied")
		}
	}
	return hdr
}

// assertNoClientCredentials checks that of all credential headers only the one the gateway sets
// reached the upstream.
func assertNoClientCredentials(t *testing.T, r *http.Request, set string) {
	t.Helper()
	for _, h := range clientCredentialHeaders {
		if h != set && r.Header.Get(h) != "" {
			t.Errorf("%s forwarded", h)
		}
	}
}

func TestClaudeSwapAndJSONUsage(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.URL.RawQuery != "beta=true" {
			t.Errorf("upstream got %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("X-Api-Key") != realAnthropicKey {
			t.Error("upstream did not get the real key")
		}
		assertNoClientCredentials(t, r, "X-Api-Key")
		if r.Header.Get("anthropic-beta") != "a,b" {
			t.Errorf("anthropic-beta = %q", r.Header.Get("anthropic-beta"))
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != claudeRequest {
			t.Errorf("body = %q", b)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"type":"message","usage":{"input_tokens":7,"cache_creation_input_tokens":3,"cache_read_input_tokens":100,"output_tokens":5}}`)
	})
	r := e.do("POST", "/anthropic/v1/messages?beta=true", bearer(secret), claudeRequest,
		append([]string{"anthropic-beta", "a,b"}, clientCredentials()...)...)
	g.Expect(r.status).To(Equal(200), "body: %s", r.body)
	assertNoSecrets(t, r)
	waitFor(t, func() bool { return st.used(id) == 15 })

	// count_tokens forwards but does not count usage.
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/count_tokens" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"input_tokens":42}`)
	})
	g.Expect(e.do("POST", "/anthropic/v1/messages/count_tokens", bearer(secret), `{}`).status).To(Equal(200), "count_tokens status")
	time.Sleep(50 * time.Millisecond)
	g.Expect(st.used(id)).To(Equal(int64(15)), "count_tokens changed usage")
}

func TestClaudeSSEUsage(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	stream := "event: message_start\n" +
		`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":999,"output_tokens":1}}}` + "\r\n\r\n" +
		"data: {not json\n\n" +
		"data: " + strings.Repeat("x", 1<<20) + "\n\n" +
		`data: {"type":"content_block_delta","delta":{"text":"hi"}}` + "\n\n" +
		`data: {"type":"message_delta","usage":{"output_tokens":12}}` + "\n\n" +
		`data: {"type":"message_delta","usage":{"output_tokens":20}}` + "\n\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Odd-sized writes split lines across reads.
		for i := 0; i < len(stream); i += 7001 {
			io.WriteString(w, stream[i:min(i+7001, len(stream))])
		}
	})
	r := e.do("POST", "/anthropic/v1/messages", bearer(secret), claudeRequest)
	g.Expect(r.status).To(Equal(200))
	// Compare as a bool: the stream holds a line that is too large to print.
	g.Expect(r.body == stream).To(BeTrue(), "stream altered: len %d want %d", len(r.body), len(stream))
	waitFor(t, func() bool { return st.used(id) == 35 })
}

func TestSSEIsNotBuffered(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	secret, _ := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	release := make(chan struct{})
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"ping\"}\n\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
	})
	req, _ := http.NewRequest("POST", e.inference.URL+"/anthropic/v1/messages", strings.NewReader(claudeRequest))
	req.Header.Set("Authorization", bearer(secret))
	r, err := http.DefaultClient.Do(req)
	g.Expect(err).NotTo(HaveOccurred())
	defer r.Body.Close()
	got := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(r.Body).ReadString('\n')
		got <- line
	}()
	g.Eventually(got, 2*time.Second).Should(Receive(ContainSubstring("ping")), "first chunk not streamed before upstream finished")
	close(release)
}

func TestCodexSwapAndUsage(t *testing.T) {
	st := newFakeStore()
	e := newEnv(t, st)
	usage := `"usage":{"input_tokens":11250,"input_tokens_details":{"cached_tokens":9600,"cache_write_tokens":1000},"output_tokens":5}`
	for _, c := range []struct{ name, contentType, body string }{
		{"completed", "text/event-stream", "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"usage\":null}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{" + usage + "}}\n\n"},
		{"incomplete", "text/event-stream", "data: {\"type\":\"response.incomplete\",\"response\":{" + usage + "}}\n\n"},
		{"failed", "text/event-stream", "data: {\"type\":\"response.failed\",\"response\":{" + usage + "}}\n\n"},
		{"not streamed", "application/json", `{"object":"response","status":"completed",` + usage + `}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := NewWithT(t)
			secret, id := st.add(run.HarnessCodex, run.StatusRunning, 10000, 0)
			e.setOpenAI(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/responses" {
					t.Errorf("unexpected upstream %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer "+realOpenAIKey {
					t.Error("upstream did not get the real key")
				}
				assertNoClientCredentials(t, r, "Authorization")
				b, _ := io.ReadAll(r.Body)
				if string(b) != `{"model":"gpt-6.1-sol","input":"hi"}` {
					t.Errorf("body %q", b)
				}
				w.Header().Set("Content-Type", c.contentType)
				io.WriteString(w, c.body)
			})
			r := e.do("POST", "/openai/responses", bearer(secret), `{"model":"gpt-6.1-sol","input":"hi"}`, clientCredentials()...)
			g.Expect(r.status).To(Equal(200), "body: %s", r.body)
			g.Expect(r.body).To(Equal(c.body), "response altered")
			assertNoSecrets(t, r)
			waitFor(t, func() bool { return st.used(id) == 1655 })
		})
	}
}

func TestDenials(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) { t.Errorf("upstream reached: %s", r.URL.Path) })
	e.setOpenAI(func(w http.ResponseWriter, r *http.Request) { t.Errorf("upstream reached: %s", r.URL.Path) })
	claude, claudeID := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	codex, _ := st.add(run.HarnessCodex, run.StatusRunning, 1000, 0)
	stopped, stoppedID := st.add(run.HarnessClaude, run.StatusSucceeded, 1000, 0)
	queued, _ := st.add(run.HarnessClaude, run.StatusQueued, 1000, 0)

	cases := []struct {
		name, method, path, auth string
	}{
		{"unknown secret", "POST", "/anthropic/v1/messages", bearer(credentials.NewSecret())},
		{"foreign bearer", "POST", "/anthropic/v1/messages", "Bearer sk-ant-api03-somethingelse"},
		{"no auth", "POST", "/anthropic/v1/messages", ""},
		{"non-live stopped", "POST", "/anthropic/v1/messages", bearer(stopped)},
		{"non-live queued", "POST", "/anthropic/v1/messages", bearer(queued)},
		{"claude run on codex route", "POST", "/openai/responses", bearer(claude)},
		{"codex run on claude route", "POST", "/anthropic/v1/messages", bearer(codex)},
		{"placeholder only in x-api-key", "POST", "/anthropic/v1/messages", ""},
		{"account route", "GET", "/anthropic/api/oauth/profile", bearer(claude)},
		{"models", "GET", "/anthropic/v1/models", bearer(claude)},
		{"files", "GET", "/anthropic/v1/files", bearer(claude)},
		{"batches", "POST", "/anthropic/v1/messages/batches", bearer(claude)},
		{"admin api", "GET", "/anthropic/v1/organizations/api_keys", bearer(claude)},
		{"wrong method", "GET", "/anthropic/v1/messages", bearer(claude)},
		{"wrong method codex", "GET", "/openai/responses", bearer(codex)},
		{"codex models", "GET", "/openai/models", bearer(codex)},
		{"codex stored response", "GET", "/openai/responses/resp_1", bearer(codex)},
		{"codex files", "GET", "/openai/files", bearer(codex)},
		{"codex chat completions", "POST", "/openai/chat/completions", bearer(codex)},
		{"encoded slash", "POST", "/anthropic/v1/messages%2F..%2F..%2Fv1%2Ffiles", bearer(claude)},
		{"encoded char", "POST", "/anthropic/v1/m%65ssages", bearer(claude)},
		{"dot segments", "POST", "/anthropic/v1/messages/../files", bearer(claude)},
		{"dot segment to allowed", "POST", "/anthropic/v1/x/../messages", bearer(claude)},
		{"trailing slash", "POST", "/anthropic/v1/messages/", bearer(claude)},
		{"chatgpt route", "GET", "/chatgpt/api/codex/accounts/check", bearer(codex)},
		{"oauth refresh", "POST", "/oauth/token", bearer(codex)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var hdr []string
			if c.name == "placeholder only in x-api-key" {
				hdr = []string{"X-Api-Key", credentials.Placeholder(claude)}
			}
			r := e.do(c.method, c.path, c.auth, "{}", hdr...)
			NewWithT(t).Expect(r.status).To(Equal(http.StatusForbidden), "body: %s", r.body)
		})
	}
	g.Expect(e.upstreamN.Load()).To(BeZero(), "upstream calls")
	reasons := func(id uuid.UUID) map[string]bool {
		m := map[string]bool{}
		for _, ev := range st.eventsFor(id) {
			g.Expect(ev).To(And(HaveKeyWithValue("decision", "denied"), HaveKeyWithValue("via", "inference")))
			m[ev["reason"].(string)] = true
		}
		return m
	}
	g.Expect(reasons(claudeID)).To(And(HaveKey("route"), HaveKey("harness")), "claude run events")
	g.Expect(reasons(stoppedID)).To(HaveKey("status"), "stopped run events")
}

func TestBudgetExhausted(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	claude, claudeID := st.add(run.HarnessClaude, run.StatusRunning, 100, 100)
	codex, _ := st.add(run.HarnessCodex, run.StatusRunning, 100, 150)
	for _, c := range []struct{ path, auth string }{
		{"/anthropic/v1/messages", bearer(claude)},
		{"/openai/responses", bearer(codex)},
	} {
		r := e.do("POST", c.path, c.auth, "{}")
		g.Expect(r.status).To(Equal(http.StatusTooManyRequests), c.path)
		g.Expect(strings.TrimSpace(r.body)).To(Equal(`{"error":"run token budget exhausted"}`), c.path)
	}
	g.Expect(e.upstreamN.Load()).To(BeZero(), "upstream reached")
	ev := st.eventsFor(claudeID)
	g.Expect(ev).To(HaveLen(1))
	g.Expect(ev[0]).To(And(HaveKeyWithValue("reason", "budget"), HaveKeyWithValue("decision", "denied")))
}

func TestEventWriteFailureDoesNotFailRequest(t *testing.T) {
	st := newFakeStore()
	st.failApp = true
	e := newEnv(t, st)
	claude, _ := st.add(run.HarnessClaude, run.StatusRunning, 100, 100)
	NewWithT(t).Expect(e.do("POST", "/anthropic/v1/messages", bearer(claude), "{}").status).To(Equal(http.StatusTooManyRequests))
}

func TestMissingKeyNamesTheProvider(t *testing.T) {
	routes := map[string]struct{ harness, path, body string }{
		"Anthropic": {run.HarnessClaude, "/anthropic/v1/messages", claudeRequest},
		"OpenAI":    {run.HarnessCodex, "/openai/responses", codexRequest},
	}
	for _, c := range []struct{ name, anthropic, openai string }{
		{"only anthropic", realAnthropicKey, ""},
		{"only openai", "", realOpenAIKey},
		{"none", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := NewWithT(t)
			st := newFakeStore()
			e := newEnvKeys(t, st, c.anthropic, c.openai)
			ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }
			e.setAnthropic(ok)
			e.setOpenAI(ok)
			g.Expect(e.do("GET", "/healthz", "", "").status).To(Equal(200), "gateway must start without keys")
			for provider, key := range map[string]string{"Anthropic": c.anthropic, "OpenAI": c.openai} {
				rt := routes[provider]
				secret, _ := st.add(rt.harness, run.StatusRunning, 1000, 0)
				before := e.upstreamN.Load()
				r := e.do("POST", rt.path, bearer(secret), rt.body)
				if key != "" {
					g.Expect(r.status).To(Equal(200), provider)
					continue
				}
				g.Expect(r.status).To(Equal(http.StatusBadRequest), provider)
				g.Expect(r.body).To(ContainSubstring(provider+" API key is not configured"), provider)
				g.Expect(e.upstreamN.Load()).To(Equal(before), "upstream reached without a key")
			}
		})
	}
}

func TestKeyProvisionedLaterIsPickedUp(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnvKeys(t, st, realAnthropicKey, "")
	codex, _ := st.add(run.HarnessCodex, run.StatusRunning, 1000, 0)
	g.Expect(e.do("POST", "/openai/responses", bearer(codex), "{}").status).To(Equal(http.StatusBadRequest))
	writeKey(t, e.gw.OpenAIKeyFile, realOpenAIKey)
	e.setOpenAI(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	g.Expect(e.do("POST", "/openai/responses", bearer(codex), codexRequest).status).To(Equal(200))
}

// OpenAI's 401 quotes the first and last characters of the key, so the body must not reach the
// sandbox.
func TestRejectedKeyHidesUpstreamBody(t *testing.T) {
	st := newFakeStore()
	e := newEnv(t, st)
	reject := func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"Incorrect API key provided: real-ope***********CRET"}}`, http.StatusUnauthorized)
	}
	e.setAnthropic(reject)
	e.setOpenAI(reject)
	for _, c := range []struct{ provider, harness, path, body string }{
		{"Anthropic", run.HarnessClaude, "/anthropic/v1/messages", claudeRequest},
		{"Anthropic", run.HarnessClaude, "/anthropic/v1/messages/count_tokens", "{}"},
		{"OpenAI", run.HarnessCodex, "/openai/responses", codexRequest},
	} {
		t.Run(c.path, func(t *testing.T) {
			g := NewWithT(t)
			secret, _ := st.add(c.harness, run.StatusRunning, 1000, 0)
			r := e.do("POST", c.path, bearer(secret), c.body)
			g.Expect(r.status).To(Equal(http.StatusBadRequest))
			g.Expect(r.body).To(ContainSubstring(c.provider + " rejected the configured API key"))
			assertNoSecrets(t, r, "CRET")
		})
	}
}

// connect sends a raw CONNECT with early bytes after the headers.
func connect(t *testing.T, proxyURL, method, target, auth, early string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(proxyURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	host := target
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		host = u.Host
	}
	msg := method + " " + target + " HTTP/1.1\r\nHost: " + host + "\r\n"
	if auth != "" {
		msg += "Proxy-Authorization: " + auth + "\r\n"
	}
	msg += "\r\n" + early
	if _, err := io.WriteString(c, msg); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	return resp, c, br
}

func basic(secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(credentials.ProxyUser+":"+secret))
}

func TestConnectProxy(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0, "example.test")
	stopped, stoppedID := st.add(run.HarnessClaude, run.StatusSucceeded, 1000, 0, "example.test")

	resp, _, _ := connect(t, e.proxy.URL, "CONNECT", "example.test:443", "", "")
	g.Expect(resp.StatusCode).To(Equal(http.StatusProxyAuthRequired), "missing auth")
	g.Expect(resp.Header.Get("Proxy-Authenticate")).To(HavePrefix("Basic"), "missing auth")
	for _, c := range []struct {
		name, target, auth string
		status             int
	}{
		{"unknown secret", "example.test:443", basic(credentials.NewSecret()), 403},
		{"wrong user", "example.test:443", "Basic " + base64.StdEncoding.EncodeToString([]byte("x:"+secret)), 403},
		{"host not allowed", "github.com:443", basic(secret), 403},
		{"suffix trick", "example.test.evil.com:443", basic(secret), 403},
		{"wrong port", "example.test:8443", basic(secret), 403},
		{"no port", "example.test", basic(secret), 403},
		{"IPv4 address", "169.254.169.254:443", basic(secret), 403},
		{"IPv6 address", "[::1]:443", basic(secret), 403},
		{"stopped run", "example.test:443", basic(stopped), 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, _, _ := connect(t, e.proxy.URL, "CONNECT", c.target, c.auth, "")
			NewWithT(t).Expect(resp.StatusCode).To(Equal(c.status))
		})
	}
	resp, _, _ = connect(t, e.proxy.URL, "GET", "http://plain.test/", basic(secret), "")
	g.Expect(resp.StatusCode).To(Equal(403), "plain GET")

	hello := string(clientHello(t, &tls.Config{ServerName: "example.test"}))
	resp, c, br := connect(t, e.proxy.URL, "CONNECT", "example.test:443", basic(secret), hello)
	g.Expect(resp.StatusCode).To(Equal(200), "allowed")
	io.WriteString(c, "more")
	buf := make([]byte, len(hello+"more"))
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err := io.ReadFull(br, buf)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(string(buf)).To(Equal(hello+"more"), "tunnel echoed")

	got := map[string]string{}
	for _, ev := range st.eventsFor(id) {
		g.Expect(ev).To(HaveKeyWithValue("via", "connect"))
		got[ev["host"].(string)] = fmt.Sprint(ev["decision"], "/", ev["reason"])
	}
	want := map[string]string{
		"github.com:443":            "denied/host",
		"example.test.evil.com:443": "denied/host",
		"example.test:8443":         "denied/port",
		"example.test":              "denied/port",
		"plain.test":                "denied/method",
		"example.test:443":          "allowed/<nil>",
	}
	for k, v := range want {
		g.Expect(got).To(HaveKeyWithValue(k, v), "event for %s", k)
	}
	ev := st.eventsFor(stoppedID)
	g.Expect(ev).To(HaveLen(1), "stopped events")
	g.Expect(ev[0]).To(HaveKeyWithValue("reason", "status"), "stopped events")
}

func TestUsageTeeMalformed(t *testing.T) {
	g := NewWithT(t)
	for _, body := range []string{"", "{", "null", `{"usage":"x"}`, `{"usage":{"input_tokens":"a"}}`, "\x00\xff"} {
		var reported int64
		tee := newUsageTee(io.NopCloser(strings.NewReader(body)), usageClaude, "application/json", func(u pricing.Usage, _ bool) { reported = u.Input + u.CacheWrite + u.Output })
		b, err := io.ReadAll(tee)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(string(b)).To(Equal(body), "body altered")
		tee.Close()
		g.Expect(reported).To(BeZero(), "reported for %q", body)
	}
	var calls int
	tee := newUsageTee(io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":2,"output_tokens":3}}`)), usageClaude, "application/json", func(pricing.Usage, bool) { calls++ })
	io.ReadAll(tee)
	tee.Close()
	tee.Close()
	g.Expect(calls).To(Equal(1), "reported times")
}
