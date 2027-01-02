package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/auth"
	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

func (e env) triggered(t *testing.T, event string) store.Delivery {
	t.Helper()
	spec := testutil.Spec(run.HarnessClaude)
	d, err := e.st.StartDelivery(t.Context(), "ci", store.NewRun{Name: "ci", Prompt: "p", Spec: spec, IdempotencyKey: event,
		RequestHash: []byte{}, Event: "{}", DailyCapUSD: 3})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDeliveries(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	code, body := e.do(t, http.MethodGet, "/trigger-deliveries", bob, nil)
	g.Expect(code).To(Equal(http.StatusOK))
	g.Expect(body).To(Equal(map[string]any{"deliveries": []any{}, "total": 0.0}))

	first := e.triggered(t, "e1")
	e.triggered(t, "e1")
	e.triggered(t, "e2")
	e.triggered(t, "e3")
	_, err := e.st.LogDelivery(t.Context(), store.Delivery{Trigger: "ci", Outcome: store.DeliveryRefused, Reason: "the event has no usable id"})
	g.Expect(err).NotTo(HaveOccurred())
	_, err = e.st.LogDelivery(t.Context(), store.Delivery{Trigger: "nightly", EventID: "2027-01-02T03:00:00Z", Outcome: store.DeliverySkipped, Reason: "x"})
	g.Expect(err).NotTo(HaveOccurred())
	code, body = e.do(t, http.MethodGet, "/trigger-deliveries", bob, nil)
	g.Expect(code).To(Equal(http.StatusOK), "everyone can see it, like the runs")
	g.Expect(body["total"]).To(Equal(6.0))
	g.Expect(body["deliveries"]).To(HaveExactElements(
		And(HaveKeyWithValue("outcome", "skipped"), HaveKeyWithValue("trigger", "nightly"), Not(HaveKey("run_id"))),
		And(HaveKeyWithValue("outcome", "refused"), HaveKeyWithValue("reason", "the event has no usable id"), Not(HaveKey("event_id")), Not(HaveKey("run_id"))),
		And(HaveKeyWithValue("outcome", "over_cap"), HaveKeyWithValue("event_id", "e3")),
		And(HaveKeyWithValue("outcome", "started"), Not(HaveKey("reason"))),
		And(HaveKeyWithValue("outcome", "duplicate"), HaveKeyWithValue("run_id", first.RunID.String())),
		And(HaveKeyWithValue("outcome", "started"), HaveKeyWithValue("run_id", first.RunID.String()), HaveKeyWithValue("trigger", "ci")),
	))
	_, body = e.do(t, http.MethodGet, "/trigger-deliveries?limit=1&offset=5", alice, nil)
	g.Expect(body["deliveries"]).To(HaveExactElements(HaveKeyWithValue("event_id", "e1")))
}

func TestRunOfATrigger(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	g.Expect(auth.CheckUserName("trigger:ci")).NotTo(Succeed())
	g.Expect(e.st.AddUser(t.Context(), "trigger:ci", someHash(), false)).NotTo(Succeed(), "the database refuses the name too")

	id := e.triggered(t, "e1").RunID.String()
	path := "/runs/" + id
	for _, user := range []string{alice, root} {
		_, body := e.do(t, http.MethodGet, path, user, nil)
		g.Expect(body).To(And(HaveKeyWithValue("owner", "trigger:ci"), HaveKeyWithValue("name", "ci")))
		allowed := BeEmpty()
		if user == root {
			allowed = ConsistOf("cancel", "follow_up", "download_snapshot")
		}
		g.Expect(body["allowed_actions"]).To(allowed)
	}
	code, body := e.do(t, http.MethodPost, path+"/cancel", alice, nil)
	g.Expect(code).To(Equal(http.StatusForbidden))
	g.Expect(body["error"]).To(Equal("only an admin can cancel it, because trigger:ci started the run"))
	code, _ = e.do(t, http.MethodPost, path+"/follow-up", alice, map[string]any{"prompt": "go on"})
	g.Expect(code).To(Equal(http.StatusForbidden))
	code, body = e.do(t, http.MethodPost, path+"/cancel", root, nil)
	g.Expect(code).To(Equal(http.StatusOK))
	g.Expect(body["status"]).To(Equal("cancelled"))

	e.spend(t, uuid.MustParse(id), 50)
	code, body = e.do(t, http.MethodPost, path+"/follow-up", root, map[string]any{"prompt": "go on"})
	g.Expect(code).To(Equal(http.StatusAccepted), "%v", body)
	g.Expect(body).To(And(HaveKeyWithValue("owner", "root"), HaveKeyWithValue("name", "ci")))
	_, me := e.do(t, http.MethodGet, "/whoami", root, nil)
	g.Expect(me["spending"]).To(HaveKeyWithValue("used_usd", 0.0), "the trigger's run is not the admin's")

	// The queue shows what the trigger's own cap does.
	e.spend(t, uuid.MustParse(id), 0)
	waiting := e.triggered(t, "e2").RunID
	e.transition(t, *e.triggered(t, "e3").RunID, run.StatusRunning)
	_, err := e.st.Pool().Exec(t.Context(), `UPDATE runs SET daily_cap_usd = 2 WHERE id = $1`, waiting)
	g.Expect(err).NotTo(HaveOccurred())
	_, body = e.do(t, http.MethodGet, "/runs/"+waiting.String(), alice, nil)
	g.Expect(body["queue"]).To(Equal(map[string]any{"waits_for": "daily_limit"}))
}
