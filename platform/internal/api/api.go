// Package api is the HTTP and MCP control surface (docs/contracts/{api,mcp}.md). Handlers read and
// write the store and start or cancel workflows; the worker performs every sandbox action.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"terrarium/internal/auth"
	"terrarium/internal/authz"
	"terrarium/internal/catalog"
	"terrarium/internal/run"
	"terrarium/internal/store"
)

const (
	maxPromptBytes = 100 << 10
	maxNameRunes   = 120
)

type Server struct {
	Store   *store.Store
	Catalog *catalog.Catalog
	// Providers are the ways to log in, by the name in POST /login/<name>.
	Providers map[string]auth.Provider
	Passwords *auth.Password
	// Policy decides what users may do with runs, for the HTTP API and MCP alike.
	Policy    authz.Policy
	Workflows interface {
		Start(ctx context.Context, runID uuid.UUID) error
		Cancel(ctx context.Context, runID uuid.UUID) error
	}
	// Snapshots is all the server can do with the storage.
	Snapshots interface {
		Get(ctx context.Context, key string) (io.ReadCloser, error)
	}
	Log *slog.Logger
	// EventPoll is how often an SSE stream checks for new events.
	EventPoll time.Duration
	// AuthRecheck is how often a request that is still open checks that its token still works.
	AuthRecheck time.Duration
	// DenyNet is the sandbox network. The server is not attached to it; should that ever change, the
	// API still refuses anything arriving from there.
	DenyNet *net.IPNet
	// LoginHosts are the host names login answers on ("localhost" includes loopback IPs).
	LoginHosts []string
	// Repos are the repositories runs may use. The gateway enforces the same list.
	Repos run.Repos
	// DailyLimitUSD is what each user's runs may cost per day. The worker enforces the same limit when it starts a run.
	DailyLimitUSD float64
}

type route struct {
	pattern string
	public  bool // served without a token
	handler http.HandlerFunc
}

// restRoutes are the REST endpoints; each must be described in openapi.yaml (openapi_test.go).
func (s *Server) restRoutes() []route {
	return []route{
		{"GET /healthz", true, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}},
		{"POST /login/{provider}", true, s.login},
		{"POST /logout", false, sessionOnly(s.logout)},
		{"POST /password", false, sessionOnly(s.changePassword)},
		{"GET /tokens", false, sessionOnly(s.listTokens)},
		{"POST /tokens", false, sessionOnly(s.createToken)},
		{"DELETE /tokens/{id}", false, sessionOnly(s.deleteToken)},
		{"GET /whoami", false, s.whoami},
		{"GET /sandboxes", false, s.sandboxes},
		{"POST /runs", false, s.postRun},
		{"GET /runs", false, s.listRuns},
		{"GET /runs/{id}", false, s.getRun},
		{"POST /runs/{id}/cancel", false, s.cancelRun},
		{"POST /runs/{id}/follow-up", false, s.followUp},
		{"GET /runs/{id}/snapshot", false, s.downloadSnapshot},
		{"GET /runs/{id}/events", false, s.runEvents},
		{"GET /trigger-deliveries", false, s.listDeliveries},
	}
}

func (s *Server) Handler() http.Handler {
	authed := http.NewServeMux()
	mux := http.NewServeMux()
	for _, rt := range s.restRoutes() {
		if rt.public {
			mux.HandleFunc(rt.pattern, rt.handler)
		} else {
			authed.HandleFunc(rt.pattern, rt.handler)
		}
	}
	authed.Handle("/mcp", s.mcpHandler())
	mux.HandleFunc("GET /openapi.yaml", serveSpec)
	mux.HandleFunc("GET /docs", serveDocs)
	mux.Handle("/", s.middleware(authed))
	return s.denySandboxes(mux)
}

func (s *Server) denySandboxes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if s.DenyNet != nil && (err != nil || ip == nil || s.DenyNet.Contains(ip)) {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) {
	spent, err := s.spending(r.Context(), owner(r.Context()))
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": owner(r.Context()), "admin": caller(r.Context()).user.Admin, "spending": spent})
}

type spendingJSON struct {
	UsedUSD  float64   `json:"used_usd" jsonschema:"what the runs you started today have cost so far"`
	LimitUSD float64   `json:"limit_usd" jsonschema:"once used_usd reaches it, you cannot start or follow up on runs until resets_at"`
	ResetsAt time.Time `json:"resets_at" jsonschema:"the end of the day, in UTC"`
}

func (s *Server) spending(ctx context.Context, who string) (spendingJSON, error) {
	spent, err := s.Store.Spending(ctx, who, s.DailyLimitUSD)
	return spendingJSON{spent.UsedUSD, spent.LimitUSD, spent.ResetsAt.UTC()}, err
}

func (s *Server) sandboxes(w http.ResponseWriter, _ *http.Request) {
	out := []map[string]string{}
	for _, n := range s.Catalog.Names() {
		out = append(out, map[string]string{"name": n})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandboxes": out})
}

// clientError is a request the caller must fix; status is what the REST API answers with.
type clientError struct {
	status int
	msg    string
}

func (e *clientError) Error() string { return e.msg }

func badRequest(msg string) error { return &clientError{http.StatusBadRequest, msg} }

// csvParam splits a comma-separated parameter and returns the first value not in allowed.
func csvParam(v string, allowed map[string]bool) ([]string, string) {
	if v == "" {
		return nil, ""
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if !allowed[p] {
			return nil, p
		}
		out = append(out, p)
	}
	return out, ""
}

func intParam(v string, def, lo, hi int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("must be an integer in [%d, %d]", lo, hi)
	}
	return n, nil
}

// fail answers a clientError with its status and anything else as a logged 500.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var ce *clientError
	if errors.As(err, &ce) {
		writeError(w, ce.status, ce.msg)
		return
	}
	s.internal(w, err)
}

func (s *Server) internal(w http.ResponseWriter, err error) {
	s.Log.Error("api", "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func validatePrompt(p string) string {
	switch {
	case strings.TrimSpace(p) == "":
		return "prompt is required"
	case len(p) > maxPromptBytes:
		return "prompt too large"
	}
	return ""
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*maxPromptBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
