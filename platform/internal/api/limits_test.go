package api_test

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

// spend makes a run that started today cost that much.
func (e env) spend(t *testing.T, id uuid.UUID, usd float64) {
	t.Helper()
	if _, err := e.st.Pool().Exec(t.Context(), `UPDATE runs SET cost_usd = $2, started_at = coalesce(started_at, now()) WHERE id = $1`, id, usd); err != nil {
		t.Fatal(err)
	}
}

// The tests in this file are not parallel: the login throttling tests depend on real time, and every environment
// hashes a password.
func TestDailyLimit(t *testing.T) {
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	before := e.question(t, alice)
	code, accepted := e.postRun(t, alice, runBody("r"), "k")
	g.Expect(code).To(Equal(http.StatusAccepted))
	followUp := "/runs/" + before.String() + "/follow-up"
	_, me := e.do(t, http.MethodGet, "/whoami", alice, nil)
	g.Expect(me["spending"]).To(And(HaveKeyWithValue("used_usd", 0.0), HaveKeyWithValue("limit_usd", 10.0), HaveKey("resets_at")))

	e.spend(t, before, 10.25)
	const says = "daily limit of $10.00 per user reached: alice has used $10.25 today and can start runs again at "
	e.workflows.take()
	code, body := e.postRun(t, alice, runBody("another"), "k2")
	g.Expect(code).To(Equal(http.StatusTooManyRequests))
	g.Expect(body["error"]).To(And(HavePrefix(says), HaveSuffix(" 00:00 UTC")))
	code, body = e.do(t, http.MethodPost, followUp, alice, map[string]any{"prompt": "go on"})
	g.Expect(code).To(Equal(http.StatusTooManyRequests))
	g.Expect(body["error"]).To(HavePrefix(says))
	g.Expect(e.workflows.take()).To(BeEmpty())
	cs := e.mcp(t, alice)
	_, toolErr := call(t, cs, "start_run", startArgs("another"))
	g.Expect(toolErr).To(HavePrefix(says))
	_, toolErr = call(t, cs, "follow_up_run", map[string]any{"id": before.String(), "prompt": "go on"})
	g.Expect(toolErr).To(HavePrefix(says))
	opts, _ := call(t, cs, "list_options", nil)
	g.Expect(opts["spending"]).To(And(HaveKeyWithValue("used_usd", 10.25), HaveKeyWithValue("limit_usd", 10.0), HaveKey("resets_at")))

	code, again := e.postRun(t, alice, runBody("r"), "k")
	g.Expect(code).To(Equal(http.StatusAccepted), "a retry of an accepted request")
	g.Expect(again["id"]).To(Equal(accepted["id"]))
	code, _ = e.postRun(t, alice, runBody("different"), "k")
	g.Expect(code).To(Equal(http.StatusConflict))

	// An admin pays for continuing the run of someone else, and has the same limit.
	code, continued := e.do(t, http.MethodPost, followUp, root, map[string]any{"prompt": "go on"})
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", continued)
	e.spend(t, uuid.MustParse(continued["id"].(string)), 11)
	code, body = e.do(t, http.MethodPost, followUp, root, map[string]any{"prompt": "go on"})
	g.Expect(code).To(Equal(http.StatusTooManyRequests))
	g.Expect(body["error"]).To(ContainSubstring("root has used $11.00"))
	_, me = e.do(t, http.MethodGet, "/whoami", alice, nil)
	g.Expect(me["spending"]).To(HaveKeyWithValue("used_usd", 10.25), "the earlier run's owner does not pay")
}

// The same request several times at once, just when another run reaches the limit: whoever was told that the run was
// accepted must get the same answer again.
func TestDailyLimitRacingRetries(t *testing.T) {
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	other := e.createRun(t, alice, "other")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			code, first := e.postRun(t, alice, runBody("r"), "k")
			if code == http.StatusAccepted {
				code, again := e.postRun(t, alice, runBody("r"), "k")
				g.Expect(code).To(Equal(http.StatusAccepted))
				g.Expect(again["id"]).To(Equal(first["id"]))
				return
			}
			g.Expect(code).To(Equal(http.StatusTooManyRequests))
		})
	}
	wg.Go(func() { e.spend(t, other, 12) })
	wg.Wait()
}

func TestQueueIsShown(t *testing.T) {
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	first := e.createRun(t, alice, "first")
	_, second := e.postRun(t, bob, runBody("second"))
	g.Expect(second).To(HaveKeyWithValue("queue", map[string]any{"waits_for": "slot", "position": 2.0}))
	e.transition(t, first, run.StatusRunning)
	got, _ := call(t, e.mcp(t, bob), "get_run", map[string]any{"id": second["id"]})
	g.Expect(got).To(HaveKeyWithValue("queue", HaveKeyWithValue("position", 1.0)))
	_, body := e.do(t, http.MethodGet, "/runs/"+first.String(), alice, nil)
	g.Expect(body).NotTo(HaveKey("queue"))

	e.spend(t, e.question(t, alice), 8.5) // and the running one may still cost $2
	waiting := e.createRun(t, alice, "waiting")
	_, body = e.do(t, http.MethodGet, "/runs/"+waiting.String(), alice, nil)
	g.Expect(body).To(HaveKeyWithValue("queue", map[string]any{"waits_for": "daily_limit"}))

	e.transition(t, first, run.StatusSucceeded)
	_, err := e.st.Pool().Exec(t.Context(), `UPDATE runs SET cost_usd = 1, stdout_offset = 1 WHERE id = $1`, first)
	g.Expect(err).NotTo(HaveOccurred())
	_, body = e.do(t, http.MethodPost, "/runs/"+first.String()+"/follow-up", alice, map[string]any{"prompt": "go on"})
	g.Expect(body).To(HaveKeyWithValue("queue", map[string]any{"waits_for": "snapshot"}))
}
