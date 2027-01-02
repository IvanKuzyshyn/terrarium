package listener

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/catalog"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
	"terrarium/internal/trigger"
	"terrarium/internal/trigger/webhook"
)

func TestMain(m *testing.M) { testutil.Main(m) }

const secret = "a secret that only the sender knows"

type env struct {
	addr string
	st   *store.Store
	log  *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// newEnv serves the triggers "ci", "other" and "no-secret".
func newEnv(t *testing.T) env {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "triggers"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{"ci": "ci", "other": "other", "no-secret": "missing"} {
		content := "source: webhook\nsecret: " + secret + "\nfilter: { ok: false }\ndaily_cap_usd: 1000\n" +
			"run: { sandbox: default, harness: claude-code, prompt: x }\n"
		if err := os.WriteFile(filepath.Join(dir, "triggers", name+".yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := catalog.Load("../../../config", dir)
	if err != nil {
		t.Fatal(err)
	}
	st, log := testutil.NewStore(t), &syncBuffer{}
	srv := New("127.0.0.1:0", &trigger.Receiver{
		Store: st, Catalog: cat, Sources: map[string]trigger.Source{"webhook": webhook.Source{}}, Repos: run.Repos{},
		Secrets: map[string]string{"ci": secret, "other": "another secret of more than 32 characters"},
		Log:     slog.New(slog.NewTextHandler(log, nil)),
		Start:   func(context.Context, uuid.UUID) error { return nil },
	})
	l, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l) //nolint:errcheck // closed by the test
	t.Cleanup(func() { srv.Close() })
	return env{l.Addr().String(), st, log}
}

func (e env) try(trigger, token, id, body string) (status int, answer map[string]string, h http.Header, err error) {
	r, err := http.NewRequest(http.MethodPost, "http://"+e.addr+"/triggers/"+trigger, strings.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Idempotency-Key", id)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&answer)
	return resp.StatusCode, answer, resp.Header, err
}

func (e env) send(t *testing.T, trigger, token, id, body string) (int, map[string]string, http.Header) {
	t.Helper()
	status, answer, h, err := e.try(trigger, token, id, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, answer, h
}

const event = `{"ok":false}`

func TestAnswers(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	status, answer, _ := e.send(t, "ci", secret, "e1", event)
	g.Expect(status).To(Equal(200))
	g.Expect(answer).To(And(HaveLen(2), HaveKeyWithValue("outcome", "started"), HaveKey("run_id")))
	for _, c := range []struct {
		trigger, token, body string
		status               int
		answer               map[string]string
	}{
		{"ci", secret, event, 200, map[string]string{"outcome": "duplicate", "reason": "the same event has already started a run", "run_id": answer["run_id"]}},
		{"ci", secret, `{"ok":true}`, 200, map[string]string{"outcome": "filtered", "reason": `the field "ok" does not match`}},
		{"ci", secret, `[]`, 200, map[string]string{"outcome": "refused", "reason": "the event is not a JSON object"}},
		{"ci", "wrong", event, 401, map[string]string{"error": "unknown trigger or wrong credentials"}},
		{"other", secret, event, 401, map[string]string{"error": "unknown trigger or wrong credentials"}},
		{"nope", secret, event, 401, map[string]string{"error": "unknown trigger or wrong credentials"}},
		{"no-secret", "", event, 401, map[string]string{"error": "unknown trigger or wrong credentials"}},
		{"ci", secret, strings.Repeat(" ", 1<<20+1), 413, map[string]string{"error": "the request is larger than 1048576 bytes"}},
	} {
		status, answer, _ := e.send(t, c.trigger, c.token, "e1", c.body)
		g.Expect(status).To(Equal(c.status), "%s %s", c.trigger, c.token)
		g.Expect(answer).To(Equal(c.answer))
	}
	g.Expect(e.log.String()).To(BeEmpty())
	for path, want := range map[string]int{"/healthz": 200, "/triggers/ci": 405, "/runs": 404, "/": 404} {
		resp, err := http.Get("http://" + e.addr + path)
		g.Expect(err).NotTo(HaveOccurred())
		resp.Body.Close()
		g.Expect(resp.StatusCode).To(Equal(want), path)
	}

	e.st.Close()
	status, answer, _ = e.send(t, "ci", secret, "e2", event)
	g.Expect(status).To(Equal(503), "the sender has to try again")
	g.Expect(answer).To(Equal(map[string]string{"error": "the event was not stored, send it again"}))
	g.Expect(e.log.String()).To(ContainSubstring("closed pool"))
}

// The size that a request claims is enough to refuse it.
func TestOversizedRequestIsRefusedBeforeItIsRead(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	c := e.dial(t, fmt.Sprintf("POST /triggers/ci HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n", 1<<30))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(resp.StatusCode).To(Equal(413))
}

func (e env) dial(t *testing.T, start string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, start); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTooFrequentRequestsOfOneTrigger(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	for range 2 * burst {
		status, _, _ := e.send(t, "ci", "wrong", "x", event)
		g.Expect(status).To(Equal(401))
	}
	var refused http.Header
	accepted := 0
	for range 3 * burst {
		status, _, h := e.send(t, "ci", secret, "x", `{"ok":true}`)
		if status == 429 {
			refused = h
			break
		}
		g.Expect(status).To(Equal(200))
		accepted++
	}
	g.Expect(accepted).To(BeNumerically(">=", burst), "those with a wrong token did not count")
	g.Expect(refused.Get("Retry-After")).To(Equal("1"))
	status, _, _ := e.send(t, "other", "another secret of more than 32 characters", "x", event)
	g.Expect(status).To(Equal(200), "another trigger has its own limit")
	g.Eventually(func() int { status, _, _ := e.send(t, "ci", secret, "x", event); return status }, "3s", "1100ms").Should(Equal(200))
}

// Strangers that hold many connections and send nothing, or only part of a request, and others that try tokens as
// fast as they can.
func TestStrangersDoNotKeepARealSenderOut(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	var slow []net.Conn
	for i := range 2 * maxStrangers {
		start := "POST /triggers/ci HTTP/1.1\r\n"
		if i%2 == 0 {
			start += "Host: x\r\nContent-Length: 1000000\r\n\r\n{"
		}
		slow = append(slow, e.dial(t, start))
	}
	stop := make(chan struct{})
	var tried atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, _, _, err := e.try("ci", "wrong", "x", event); err == nil {
					tried.Add(1)
				}
			}
		})
	}
	for i := range 20 {
		start := time.Now()
		status, _, _ := e.send(t, "ci", secret, fmt.Sprint("e", i), event)
		g.Expect(status).To(Equal(200))
		g.Expect(time.Since(start)).To(BeNumerically("<", 2*time.Second))
	}
	close(stop)
	wg.Wait()
	g.Expect(tried.Load()).To(BeNumerically(">", 20), "control: the others were served meanwhile")

	slow[0].SetReadDeadline(time.Now().Add(time.Second)) //nolint:errcheck
	_, err := slow[0].Read(make([]byte, 1))
	g.Expect(err).To(HaveOccurred())
	g.Expect(os.IsTimeout(err)).To(BeFalse(), "the oldest was closed: %v", err)
}

func TestSlowRequestEnds(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t)
	c := e.dial(t, "POST /triggers/ci HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n{")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(resp.StatusCode).To(Equal(408))
	g.Expect(e.log.String()).To(BeEmpty())
}
