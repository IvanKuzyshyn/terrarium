package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"terrarium/internal/auth"
	"terrarium/internal/credentials"
	"terrarium/internal/store"
)

const (
	// The prefixes tell the two kinds of token apart, for the server and for secret scanners.
	sessionPrefix  = "trs_"
	apiTokenPrefix = "trm_"

	sessionLifetime   = 7 * 24 * time.Hour
	maxTokenNameRunes = 100
	maxTokenHours     = 366 * 24
)

// principal is who a request acts for.
type principal struct {
	user store.User
	// session is the hash of the web session's token; nil if the request came with an API token.
	session []byte
}

type ctxKey struct{}

func caller(ctx context.Context) principal { return ctx.Value(ctxKey{}).(principal) }

func owner(ctx context.Context) string { return caller(ctx).user.Name }

func (s *Server) principal(ctx context.Context, token string) (principal, error) {
	hash := credentials.Hash(token)
	if strings.HasPrefix(token, sessionPrefix) {
		u, err := s.Store.UserBySession(ctx, hash)
		return principal{user: u, session: hash}, err
	}
	u, err := s.Store.UserByAPIToken(ctx, hash)
	return principal{user: u}, err
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			writeError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		p, err := s.principal(r.Context(), token)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		if err != nil {
			s.internal(w, err)
			return
		}
		ctx, cancel := context.WithCancel(context.WithValue(r.Context(), ctxKey{}, p))
		defer cancel()
		go s.cancelWhenRevoked(ctx, cancel, token)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// cancelWhenRevoked ends a request whose token stops working: an event stream can stay open for as long
// as a run takes.
func (s *Server) cancelWhenRevoked(ctx context.Context, cancel context.CancelFunc, token string) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.AuthRecheck):
		}
		if _, err := s.principal(ctx, token); errors.Is(err, store.ErrNotFound) {
			cancel()
			return
		}
	}
}

// sessionOnly refuses API tokens, so that a leaked one cannot create others that outlive it.
func sessionOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller(r.Context()).session == nil {
			writeError(w, http.StatusForbidden, "this needs a login session, not an API token")
			return
		}
		next(w, r)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.loginHostAllowed(r) {
		writeError(w, http.StatusForbidden, "login is only allowed from "+strings.Join(s.LoginHosts, ", "))
		return
	}
	// A page of another site could not read the answer, but could use up the attempts of a user. The
	// other routes need no such check: a browser does not add a bearer token by itself.
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	provider, ok := s.Providers[r.PathValue("provider")]
	if !ok {
		writeError(w, http.StatusNotFound, "unknown login provider")
		return
	}
	var body json.RawMessage
	if !decode(w, r, &body) {
		return
	}
	user, err := provider.Authenticate(r.Context(), body)
	if err == nil && user.Disabled {
		err = auth.ErrRefused
	}
	if err != nil {
		s.failAuth(w, err, http.StatusUnauthorized, "wrong user name or password")
		return
	}
	token := sessionPrefix + credentials.NewSecret()
	expiresAt, err := s.Store.CreateSession(r.Context(), user, credentials.Hash(token), sessionLifetime)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": user.Name, "token": token, "expires_at": expiresAt})
}

// failAuth answers a refused login or password change; refused says what was wrong.
func (s *Server) failAuth(w http.ResponseWriter, err error, status int, refused string) {
	var throttled *auth.ThrottledError
	var unacceptable *auth.PasswordError
	switch {
	case errors.Is(err, auth.ErrRefused):
		writeError(w, status, refused)
	case errors.Is(err, auth.ErrMalformed):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.As(err, &unacceptable):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.As(err, &throttled):
		w.Header().Set("Retry-After", strconv.Itoa(throttled.Seconds()))
		writeError(w, http.StatusTooManyRequests, err.Error())
	default:
		s.internal(w, err)
	}
}

// loginHostAllowed checks the host the user addressed: X-Forwarded-Host when the web UI forwards
// a browser login, otherwise Host. "localhost" also covers the loopback addresses.
//
// This stops DNS rebinding: a site whose name points to 127.0.0.1 is the same origin to the browser, so
// the cross-origin check lets its pages try passwords here.
func (s *Server) loginHostAllowed(r *http.Request) bool {
	host := r.Header.Get("X-Forwarded-Host")
	// Such a page can set X-Forwarded-Host, but not leave out Origin, which the web UI does not send.
	if host == "" || r.Header.Get("Origin") != "" {
		host = r.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	for _, allowed := range s.LoginHosts {
		if host == allowed || (allowed == "localhost" && slices.Contains([]string{"127.0.0.1", "::1"}, host)) {
			return true
		}
	}
	return false
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.EndSession(r.Context(), caller(r.Context()).session); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := s.Passwords.Change(r.Context(), owner(r.Context()), req.Current, req.New); err != nil {
		// Not 401, which means that the session has ended.
		s.failAuth(w, err, http.StatusForbidden, "the current password is wrong")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.Store.APITokens(r.Context(), owner(r.Context()))
	if err != nil {
		s.internal(w, err)
		return
	}
	if tokens == nil {
		tokens = []store.APIToken{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name           string `json:"name"`
		ExpiresInHours *int   `json:"expires_in_hours"`
	}
	if !decode(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxTokenNameRunes || strings.ContainsRune(name, 0) {
		writeError(w, http.StatusBadRequest, "name must be 1-"+strconv.Itoa(maxTokenNameRunes)+" characters")
		return
	}
	var lifetime *time.Duration
	if h := req.ExpiresInHours; h != nil {
		if *h < 1 || *h > maxTokenHours {
			writeError(w, http.StatusBadRequest, "expires_in_hours must be between 1 and "+strconv.Itoa(maxTokenHours))
			return
		}
		d := time.Duration(*h) * time.Hour
		lifetime = &d
	}
	token := apiTokenPrefix + credentials.NewSecret()
	t, err := s.Store.CreateAPIToken(r.Context(), owner(r.Context()), name, credentials.Hash(token), lifetime)
	if errors.Is(err, store.ErrNotFound) { // disabled a moment ago
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		store.APIToken
		Token string `json:"token"`
	}{t, token})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err == nil {
		err = s.Store.DeleteAPIToken(r.Context(), owner(r.Context()), id)
	} else {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "token not found")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
