// Package trigger turns events from outside into runs. docs/trigger-sources.md says how to add a source.
package trigger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"

	"terrarium/internal/catalog"
	"terrarium/internal/harness"
	"terrarium/internal/run"
	"terrarium/internal/store"
)

const (
	// maxRequestBytes bounds what is read before the sender is known.
	maxRequestBytes = 1 << 20
	// maxEventBytes bounds what is stored with a run and given to its agent.
	maxEventBytes = 256 << 10
)

// A Source receives requests from senders and turns them into events. Sources without senders, like a clock, do
// not implement it: they call Receiver.Deliver with the events they make.
type Source interface {
	// Authenticate reports whether the request comes from someone who knows the trigger's secret. It must compare
	// in constant time.
	Authenticate(r Request, secret string) bool
	// Event is called only for authenticated requests. Of its errors only a Refusal gets into the delivery log. Any
	// other means that the sender should try again.
	Event(ctx context.Context, r Request) (Event, error)
}

type Request struct {
	Header http.Header
	Body   []byte
}

type Event struct {
	// ID is the same when the sender repeats an event, and different for every other event of the trigger: 1-255
	// printable ASCII characters without spaces. Everyone who can log in can see it.
	ID string
	// Data is a JSON object. The filter reads it, and the agent gets it as a file.
	Data json.RawMessage
	// SkipIfActive is for clocks: the event starts no run while an earlier run of the trigger is queued or running.
	SkipIfActive bool
}

// A Refusal says why a request is not an event that can start a run. Everyone who can log in can see it, so it must
// not have anything from the request.
type Refusal string

func (r Refusal) Error() string { return string(r) }

var (
	// ErrUnauthenticated does not say whether there is such a trigger.
	ErrUnauthenticated = errors.New("unknown trigger or wrong credentials")
	ErrTooLarge        = fmt.Errorf("the request is larger than %d bytes", maxRequestBytes)
)

// Receiver decides what becomes of an event.
type Receiver struct {
	Store   *store.Store
	Catalog *catalog.Catalog
	Sources map[string]Source
	// Secrets are the values by the names that trigger files use.
	Secrets map[string]string
	Repos   run.Repos
	// Start starts a run's workflow. If it fails, the worker starts the workflow later.
	Start func(ctx context.Context, runID uuid.UUID) error
	Log   *slog.Logger
}

// Receive handles a request for a trigger. Requests from unknown senders are not in the delivery log, where they
// could push out real events.
func (v *Receiver) Receive(ctx context.Context, name string, r *http.Request) (store.Delivery, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	if err != nil {
		return store.Delivery{}, err
	}
	if len(body) > maxRequestBytes {
		return store.Delivery{}, ErrTooLarge
	}
	t, _ := v.Catalog.Trigger(name)
	source, ok := v.Sources[t.Source]
	secret := v.Secrets[t.Secret]
	if ok && secret == "" {
		v.Log.Error("the trigger's secret is not set, so its requests are refused", "trigger", name, "secret", t.Secret)
	}
	request := Request{Header: r.Header, Body: body}
	if !ok || secret == "" || !source.Authenticate(request, secret) {
		return store.Delivery{}, ErrUnauthenticated
	}
	e, err := source.Event(ctx, request)
	if refusal, ok := errors.AsType[Refusal](err); ok {
		return v.Store.LogDelivery(ctx, store.Delivery{Trigger: name, Outcome: store.DeliveryRefused, Reason: string(refusal)})
	}
	if err != nil {
		return store.Delivery{}, err
	}
	return v.Deliver(ctx, name, e)
}

// The same characters as in an idempotency key of the API.
var eventID = regexp.MustCompile(`^[!-~]{1,255}$`)

// Deliver starts a run for an event if its trigger says so, and records in any case what became of it. After an
// error nothing was recorded, and the event can be delivered again.
func (v *Receiver) Deliver(ctx context.Context, name string, e Event) (store.Delivery, error) {
	t, ok := v.Catalog.Trigger(name)
	if !ok {
		return store.Delivery{}, ErrUnauthenticated
	}
	d := store.Delivery{Trigger: name}
	stop := func(outcome, reason string) (store.Delivery, error) {
		d.Outcome, d.Reason = outcome, reason
		return v.Store.LogDelivery(ctx, d)
	}
	if !eventID.MatchString(e.ID) {
		return stop(store.DeliveryRefused, "the event has no usable id")
	}
	d.EventID = e.ID
	event, data, err := normalise(e.Data)
	if err != nil {
		return stop(store.DeliveryRefused, err.Error())
	}
	if mismatch := t.Filter.Mismatch(event); mismatch != "" {
		return stop(store.DeliveryFiltered, mismatch)
	}
	// Only here, because the list is a setting of the deployment that the check of the files does not know.
	if t.Run.Repo != "" && !v.Repos.Allows(t.Run.Repo) {
		return stop(store.DeliveryRefused, "the trigger's repository is not in TERRARIUM_GITHUB_REPOS")
	}
	spec, err := v.Catalog.Resolve(t.Run)
	if err != nil {
		return store.Delivery{}, err
	}
	d, err = v.Store.StartDelivery(ctx, name, store.NewRun{
		Name: name, Prompt: t.Prompt + "\n\n" + harness.EventNote, Spec: spec,
		IdempotencyKey: e.ID, RequestHash: []byte{}, Event: data, DailyCapUSD: t.DailyCapUSD, SkipIfActive: e.SkipIfActive,
	})
	if err != nil || d.Outcome != store.DeliveryStarted {
		return d, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := v.Start(ctx, *d.RunID); err != nil {
		v.Log.Warn("start workflow; the worker will retry", "run", d.RunID, "err", err)
	}
	return d, nil
}

// normalise encodes the event again, so that the agent reads exactly what the filter has judged: JSON that names a
// field twice means different things to different readers. It also escapes control characters.
func normalise(raw json.RawMessage) (event map[string]any, data string, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // for the filter
	if err := dec.Decode(&event); err != nil || event == nil {
		return nil, "", Refusal("the event is not a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", Refusal("the event is not a single JSON object")
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(event); err != nil {
		return nil, "", err
	}
	if out.Len() > maxEventBytes {
		return nil, "", Refusal(fmt.Sprintf("the event is larger than %d KB", maxEventBytes>>10))
	}
	return event, out.String(), nil
}
