// Package listener is the HTTP server that receives the requests of triggers' senders. It may be reachable from the
// internet, so it has nothing else.
package listener

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"terrarium/internal/trigger"
)

const (
	// maxStrangers bounds the connections whose sender is not known yet, and with them the memory.
	maxStrangers = 256
	// A trigger accepts this many requests at once, and then one per second.
	burst = 60
)

var errTooFrequent = errors.New("too many requests for this trigger")

// New returns a server for the triggers of r's sources. It sets r.Admit.
func New(addr string, r *trigger.Receiver) *http.Server {
	l := &listener{receiver: r, limits: map[string]*rate.Limiter{}}
	for _, name := range r.Triggers() {
		l.limits[name] = rate.NewLimiter(1, burst)
	}
	r.Admit = l.admit
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /triggers/{name}", l.receive)
	srv := &http.Server{
		Addr: addr, Handler: mux,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		ConnContext: l.strangers.add,
		ConnState: func(c net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				l.strangers.remove(c)
			}
		},
	}
	// Otherwise a connection whose sender was known once would stay outside the limit for strangers.
	srv.SetKeepAlivesEnabled(false)
	return srv
}

type listener struct {
	receiver  *trigger.Receiver
	limits    map[string]*rate.Limiter
	strangers strangers
}

// strangers are the connections whose sender is not known yet, oldest first. When there are too many, the oldest is
// closed and not the newest refused: a real sender needs milliseconds, so those that stay are the ones of an attacker.
// A limit per address would not do: behind a proxy or Docker's port forwarding, all senders have the same one.
type strangers struct {
	mu    sync.Mutex
	conns []net.Conn
}

type connKey struct{}

// request is what a connection is used for. It carries only one.
type request struct {
	conn  net.Conn
	known bool
}

func (s *strangers) add(ctx context.Context, c net.Conn) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) == maxStrangers {
		s.conns[0].Close()
		s.conns = slices.Delete(s.conns, 0, 1)
	}
	s.conns = append(s.conns, c)
	return context.WithValue(ctx, connKey{}, &request{conn: c})
}

func (s *strangers) remove(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.conns, c); i >= 0 {
		s.conns = slices.Delete(s.conns, i, i+1)
	}
}

// admit limits only known senders, so nobody else can use up what a trigger accepts.
func (l *listener) admit(ctx context.Context, name string) error {
	r := ctx.Value(connKey{}).(*request)
	r.known = true
	l.strangers.remove(r.conn)
	if !l.limits[name].Allow() {
		return errTooFrequent
	}
	return nil
}

func (l *listener) receive(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	name := r.PathValue("name")
	d, err := l.receiver.Receive(ctx, name, r)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, answer{Outcome: d.Outcome, Reason: d.Reason, RunID: d.RunID})
	case errors.Is(err, trigger.ErrUnauthenticated):
		writeError(w, http.StatusUnauthorized, err)
	case errors.Is(err, trigger.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err)
	case errors.Is(err, errTooFrequent):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, err)
	case !ctx.Value(connKey{}).(*request).known:
		// Not logged, or strangers could fill the disk.
		writeError(w, http.StatusRequestTimeout, errors.New("the request did not arrive in time"))
	default:
		l.receiver.Log.Error("receive event", "trigger", name, "err", err)
		writeError(w, http.StatusServiceUnavailable, errors.New("the event was not stored, send it again"))
	}
}

// answer says what the delivery log has about the event.
type answer struct {
	Outcome string     `json:"outcome"`
	Reason  string     `json:"reason,omitempty"`
	RunID   *uuid.UUID `json:"run_id,omitempty"`
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) //nolint:errcheck // the sender is gone
}
