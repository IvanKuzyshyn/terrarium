package gateway

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

func (f *fakeStore) spend(id uuid.UUID) (cost float64, incomplete bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.runs {
		if s.ID == id {
			cost = s.CostUSD
		}
	}
	return cost, f.incomplete
}

func TestAbandonedResponseIsCharged(t *testing.T) {
	for _, c := range []struct {
		name, harness, path, body, start, end string
		tokens                                int64
		cost                                  float64
	}{
		{"claude", run.HarnessClaude, "/anthropic/v1/messages", claudeRequest,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":1000,"output_tokens":1}}}`,
			`data: {"type":"message_delta","usage":{"output_tokens":2000}}`, 3000, 0.022},
		{"codex", run.HarnessCodex, "/openai/responses", codexRequest,
			`data: {"type":"response.created","response":{}}`,
			`data: {"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":2000}}}`, 3000, 0.022},
	} {
		// The client leaves before the response starts, or while it streams.
		for _, early := range []bool{true, false} {
			t.Run(c.name+map[bool]string{true: " before the response", false: " mid-stream"}[early], func(t *testing.T) {
				g := NewWithT(t)
				st := newFakeStore()
				e := newEnv(t, st)
				arrived, left := make(chan struct{}), make(chan struct{})
				upstream := func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					close(arrived)
					if early {
						<-left
					}
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, c.start+"\n\n")
					w.(http.Flusher).Flush()
					<-left
					for range 50 { // long enough for the gateway to notice
						io.WriteString(w, "data: {\"type\":\"ping\"}\n\n")
						w.(http.Flusher).Flush()
						time.Sleep(time.Millisecond)
					}
					if r.Context().Err() != nil {
						t.Error("upstream request was cancelled")
					}
					io.WriteString(w, c.end+"\n\n")
				}
				e.setAnthropic(upstream)
				e.setOpenAI(upstream)
				secret, id := st.add(c.harness, run.StatusRunning, 100_000, 0)

				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				req, _ := http.NewRequestWithContext(ctx, "POST", e.inference.URL+c.path, strings.NewReader(c.body))
				req.Header.Set("Authorization", bearer(secret))
				if early {
					go func() { <-arrived; leave() }()
					_, err := http.DefaultClient.Do(req)
					g.Expect(err).To(MatchError(context.Canceled))
				} else {
					r, err := http.DefaultClient.Do(req)
					g.Expect(err).NotTo(HaveOccurred())
					_, err = bufio.NewReader(r.Body).ReadString('\n')
					g.Expect(err).NotTo(HaveOccurred())
					leave()
					r.Body.Close()
				}
				close(left)
				waitFor(t, func() bool { return st.used(id) == c.tokens })
				cost, incomplete := st.spend(id)
				g.Expect(cost).To(BeNumerically("~", c.cost, 1e-9))
				g.Expect(incomplete).To(BeFalse())
			})
		}
	}
}

func TestBrokenResponseIsChargedInPart(t *testing.T) {
	for _, c := range []struct {
		name, harness, path, body, stream string
		tokens                            int64
	}{
		{"claude reported its input", run.HarnessClaude, "/anthropic/v1/messages", claudeRequest,
			"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\ndata: {\"type\":\"error\"}\n\n", 1001},
		// Nothing is known, so the input is estimated from the size of the request.
		{"codex reported nothing", run.HarnessCodex, "/openai/responses",
			`{"model":"gpt-6.1-sol","input":"` + strings.Repeat("x", 4000) + `"}`, "data: {\"type\":\"response.created\"}\n\n", 1008},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := NewWithT(t)
			st := newFakeStore()
			e := newEnv(t, st)
			upstream := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, c.stream)
			}
			e.setAnthropic(upstream)
			e.setOpenAI(upstream)
			secret, id := st.add(c.harness, run.StatusRunning, 100_000, 0)
			g.Expect(e.do("POST", c.path, bearer(secret), c.body).status).To(Equal(200))
			waitFor(t, func() bool { return st.used(id) == c.tokens })
			_, incomplete := st.spend(id)
			g.Expect(incomplete).To(BeTrue())
		})
	}
}

func TestErrorResponseIsNotCharged(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"error":"overloaded"}`, 529) })
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	g.Expect(e.do("POST", "/anthropic/v1/messages", bearer(secret), claudeRequest).status).To(Equal(529))
	g.Expect(st.used(id)).To(BeZero())
}

// The final event repeats the request's instructions, so a client can make it long.
func TestLongFinalEventIsCharged(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	e.setOpenAI(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.completed","response":{"instructions":"`+strings.Repeat("x", maxInferenceBody)+
			`","usage":{"input_tokens":10,"output_tokens":5}}}`) // no newline at the end
	})
	secret, id := st.add(run.HarnessCodex, run.StatusRunning, 1000, 0)
	g.Expect(e.do("POST", "/openai/responses", bearer(secret), codexRequest).status).To(Equal(200))
	waitFor(t, func() bool { return st.used(id) == 15 })
}

func TestOneHourCacheWritesCostMore(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":0,"cache_creation_input_tokens":3000,`+
			`"cache_creation":{"ephemeral_5m_input_tokens":1000,"ephemeral_1h_input_tokens":2000},"output_tokens":1}}}`+"\n\n"+
			`data: {"type":"message_delta","usage":{"output_tokens":100}}`+"\n\n")
	})
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 100_000, 0)
	g.Expect(e.do("POST", "/anthropic/v1/messages", bearer(secret), claudeRequest).status).To(Equal(200))
	waitFor(t, func() bool { return st.used(id) == 3100 })
	cost, _ := st.spend(id)
	g.Expect(cost).To(BeNumerically("~", (1000*2.5+2000*4.0+100*10.0)/1e6, 1e-9))
}

func TestUnrecordedUsageIsRetried(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	st.failUsage = 1
	e := newEnv(t, st)
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"usage":{"input_tokens":10,"output_tokens":5}}`)
	})
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	g.Expect(e.do("POST", "/anthropic/v1/messages", bearer(secret), claudeRequest).status).To(Equal(200))
	g.Expect(st.used(id)).To(BeEquivalentTo(15), "recorded before the client saw the end of the response")
}

// Requests that wait for a slot see what the ones before them spent.
func TestParallelRequestsOvershootIsBounded(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	blocked := make(chan struct{})
	release := sync.OnceFunc(func() { close(blocked) })
	defer release() // also when an assertion fails, or closing the server would hang
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) {
		<-blocked
		io.WriteString(w, `{"usage":{"output_tokens":100000}}`) // $1, the whole limit
	})
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1_000_000, 0)
	other, _ := st.add(run.HarnessClaude, run.StatusRunning, 1_000_000, 0)
	var ok, refused atomic.Int64
	send := func(secret string) {
		switch e.do("POST", "/anthropic/v1/messages", bearer(secret), claudeRequest).status {
		case http.StatusOK:
			ok.Add(1)
		case http.StatusTooManyRequests:
			refused.Add(1)
		}
	}
	for range 20 {
		go send(secret)
	}
	g.Eventually(e.upstreamN.Load).Should(BeEquivalentTo(maxParallelRequests))
	g.Consistently(e.upstreamN.Load, 100*time.Millisecond).Should(BeEquivalentTo(maxParallelRequests))
	go send(other)
	g.Eventually(e.upstreamN.Load).Should(BeEquivalentTo(maxParallelRequests+1), "another run has its own slots")
	release()
	g.Eventually(refused.Load, 5*time.Second).Should(BeEquivalentTo(20 - maxParallelRequests))
	g.Eventually(ok.Load).Should(BeEquivalentTo(maxParallelRequests + 1))
	cost, _ := st.spend(id)
	g.Expect(cost).To(BeNumerically("~", maxParallelRequests, 1e-9))
}
