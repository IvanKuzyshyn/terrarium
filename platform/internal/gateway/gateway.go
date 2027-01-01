// Package gateway holds the real model API keys and the GitHub token. It swaps per-session
// placeholders for them on an exact allowlist of inference routes and on git/PR routes for the
// session's repository, enforces the session token budget, and runs the CONNECT egress proxy.
// See docs/contracts/gateway.md.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"terrarium/internal/credentials"
	"terrarium/internal/pricing"
	"terrarium/internal/session"
	"terrarium/internal/store"
)

// Production upstreams.
const (
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
)

// Inference request bodies are buffered so the model and new tool output can be read from them.
const maxInferenceBody = 10 << 20

// Store is the subset of *store.Store the gateway uses.
type Store interface {
	GatewaySessionBySecretHash(ctx context.Context, hash []byte) (store.GatewaySession, error)
	AddUsage(ctx context.Context, id uuid.UUID, tokens int64, costUSD float64, priced bool) (int64, error)
	AppendEvent(ctx context.Context, sessionID uuid.UUID, kind string, turnSeq *int, payload any) error
}

// Gateway serves the inference listener (Handler) and the CONNECT proxy (ProxyHandler).
// Set fields before the first call to either; zero values get production defaults.
type Gateway struct {
	Store Store
	// Pricing estimates the cost of each response; nil leaves costs unpriced.
	Pricing *pricing.Table
	// Every credential file is optional; routes that need a missing one return an error naming it.
	AnthropicKeyFile string
	OpenAIKeyFile    string
	GitHubTokenFile  string

	AnthropicBaseURL string
	OpenAIBaseURL    string
	GitHubBaseURL    string
	GitHubAPIBaseURL string
	// Transport carries upstream inference and GitHub requests.
	Transport http.RoundTripper
	// Dial opens CONNECT tunnels.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)

	initOnce      sync.Once
	providers     map[string]*provider // by harness
	github        *fileToken
	githubBase    *url.URL
	githubAPIBase *url.URL
	proxy         *httputil.ReverseProxy
	githubProxy   *httputil.ReverseProxy
}

type route struct {
	harness string
	// upstreamPath is appended to the provider's base URL.
	upstreamPath string
	usage        usageKind
}

// Exact method+path allowlist. The API keys can do more than inference (files, batches, stored
// responses), so no other upstream path ever gets them.
var routes = map[string]route{
	"POST /anthropic/v1/messages":              {harness: session.HarnessClaude, upstreamPath: "/v1/messages", usage: usageClaude},
	"POST /anthropic/v1/messages/count_tokens": {harness: session.HarnessClaude, upstreamPath: "/v1/messages/count_tokens"},
	"POST /openai/responses":                   {harness: session.HarnessCodex, upstreamPath: "/responses", usage: usageCodex},
}

type ctxKey struct{}

// reqInfo travels with a forwarded request from the handler to the transport and ModifyResponse.
type reqInfo struct {
	route     route
	sessionID uuid.UUID
	model     string // from the request body, for pricing
}

var errNoCredential = errors.New("real credential unavailable")

func (g *Gateway) init() {
	g.initOnce.Do(func() {
		if g.AnthropicBaseURL == "" {
			g.AnthropicBaseURL = DefaultAnthropicBaseURL
		}
		if g.OpenAIBaseURL == "" {
			g.OpenAIBaseURL = DefaultOpenAIBaseURL
		}
		if g.GitHubBaseURL == "" {
			g.GitHubBaseURL = DefaultGitHubBaseURL
		}
		if g.GitHubAPIBaseURL == "" {
			g.GitHubAPIBaseURL = DefaultGitHubAPIBaseURL
		}
		if g.Transport == nil {
			g.Transport = http.DefaultTransport.(*http.Transport).Clone()
		}
		if g.Dial == nil {
			g.Dial = (&net.Dialer{}).DialContext
		}
		g.providers = map[string]*provider{
			session.HarnessClaude: {"Anthropic", mustParseURL(g.AnthropicBaseURL), &fileToken{path: g.AnthropicKeyFile}, anthropicAuth},
			session.HarnessCodex:  {"OpenAI", mustParseURL(g.OpenAIBaseURL), &fileToken{path: g.OpenAIKeyFile}, openAIAuth},
		}
		g.githubBase = mustParseURL(g.GitHubBaseURL)
		g.githubAPIBase = mustParseURL(g.GitHubAPIBaseURL)
		g.github = &fileToken{path: g.GitHubTokenFile}
		g.proxy = &httputil.ReverseProxy{
			Rewrite:        g.rewrite,
			Transport:      credentialTransport{g},
			FlushInterval:  -1,
			ModifyResponse: g.modifyResponse,
			ErrorHandler:   g.proxyError,
		}
		g.githubProxy = g.newGitHubProxy()
		for harness, p := range g.providers {
			if _, ok := p.key.get(); !ok {
				slog.Warn("API key not configured; this harness's requests are refused until it is", "provider", p.name, "harness", harness, "file", p.key.path)
			}
		}
	})
}

func mustParseURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

// Handler serves the inference listener.
func (g *Gateway) Handler() http.Handler {
	g.init()
	return http.HandlerFunc(g.serveInference)
}

func (g *Gateway) serveInference(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" && r.URL.RawPath == "" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/github/") {
		g.serveGitHub(w, r)
		return
	}
	ctx := r.Context()
	rt, ok := routes[r.Method+" "+r.URL.Path]
	// RawPath is set only for encoded paths; rejecting it means no encoded or dot-segment variant
	// can ever match.
	if !ok || r.URL.RawPath != "" {
		slog.Info("inference route denied", "method", r.Method, "path", truncate(r.URL.Path))
		if secret, ok := credentials.SecretFromBearer(r.Header.Get("Authorization")); ok {
			if s, err := g.Store.GatewaySessionBySecretHash(ctx, credentials.Hash(secret)); err == nil {
				g.denyInference(ctx, s.ID, r, "route")
			}
		}
		writeError(w, http.StatusForbidden, "route not allowed")
		return
	}

	secret, ok := credentials.SecretFromBearer(r.Header.Get("Authorization"))
	if !ok {
		writeError(w, http.StatusForbidden, "missing or unknown credential")
		return
	}
	s, err := g.Store.GatewaySessionBySecretHash(ctx, credentials.Hash(secret))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusForbidden, "missing or unknown credential")
		return
	}
	if err != nil {
		slog.Error("session lookup", "err", err)
		writeError(w, http.StatusServiceUnavailable, "session lookup failed")
		return
	}
	if s.Harness != rt.harness {
		g.denyInference(ctx, s.ID, r, "harness")
		writeError(w, http.StatusForbidden, "route not allowed for this session")
		return
	}
	if !session.Live(s.Status) {
		g.denyInference(ctx, s.ID, r, "status")
		writeError(w, http.StatusForbidden, "session not live")
		return
	}
	if s.TokensUsed >= s.TokenBudget {
		g.denyInference(ctx, s.ID, r, "budget")
		writeError(w, http.StatusTooManyRequests, "session token budget exhausted")
		return
	}
	p := g.providers[rt.harness]
	if _, ok := p.key.get(); !ok {
		// Not 503: both harnesses retry that for up to minutes before showing the message.
		writeError(w, http.StatusBadRequest, p.missingKey())
		return
	}

	info := &reqInfo{route: rt, sessionID: s.ID}
	if rt.usage != usageNone {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxInferenceBody+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "read request body")
			return
		}
		if len(body) > maxInferenceBody {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		info.model = requestModel(body)
		if s.Guard == session.GuardMonitor || s.Guard == session.GuardBlock {
			if hits := scanInference(rt.harness, body); len(hits) > 0 {
				blocked := s.Guard == session.GuardBlock
				g.flagInjection(ctx, s.ID, r, hits, blocked)
				if blocked {
					writeError(w, http.StatusForbidden, "request blocked by injection guard")
					return
				}
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
	}
	slog.Info("inference forward", "session", s.ID, "method", r.Method, "path", r.URL.Path)
	g.proxy.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxKey{}, info)))
}

func (g *Gateway) denyInference(ctx context.Context, id uuid.UUID, r *http.Request, reason string) {
	g.event(ctx, id, map[string]any{
		"decision": "denied",
		"via":      "inference",
		"method":   r.Method,
		"path":     truncate(r.URL.Path),
		"reason":   reason,
	})
}

// flagInjection records guard hits: "flagged" when the request is still forwarded, "denied" when
// it is refused.
func (g *Gateway) flagInjection(ctx context.Context, id uuid.UUID, r *http.Request, hits []guardHit, blocked bool) {
	decision := "flagged"
	if blocked {
		decision = "denied"
	}
	rules := make([]string, len(hits))
	for i, h := range hits {
		rules[i] = h.Rule
	}
	slog.Warn("injection guard", "session", id, "decision", decision, "rules", rules)
	g.event(ctx, id, map[string]any{
		"decision": decision,
		"via":      "inference",
		"method":   r.Method,
		"path":     truncate(r.URL.Path),
		"reason":   "injection",
		"rules":    rules,
		"excerpt":  hits[0].Excerpt,
	})
}

// event records an egress decision. A failed write is logged and never fails the request.
func (g *Gateway) event(ctx context.Context, id uuid.UUID, payload map[string]any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := g.Store.AppendEvent(ctx, id, store.EventEgress, nil, payload); err != nil {
		slog.Error("append egress event", "session", id, "err", err)
	}
}

func (g *Gateway) rewrite(pr *httputil.ProxyRequest) {
	info := pr.In.Context().Value(ctxKey{}).(*reqInfo)
	base := g.providers[info.route.harness].base
	pr.Out.URL.Scheme = base.Scheme
	pr.Out.URL.Host = base.Host
	pr.Out.URL.Path = strings.TrimSuffix(base.Path, "/") + info.route.upstreamPath
	pr.Out.URL.RawPath = ""
	pr.Out.URL.RawQuery = pr.In.URL.RawQuery
	pr.Out.Host = ""
	for _, h := range clientCredentialHeaders {
		pr.Out.Header.Del(h)
	}
	// Without a client Accept-Encoding the transport negotiates gzip itself and decompresses, so
	// usage parsing always sees plain text (clients may ask for br or zstd).
	pr.Out.Header.Del("Accept-Encoding")
}

func (g *Gateway) modifyResponse(resp *http.Response) error {
	info := resp.Request.Context().Value(ctxKey{}).(*reqInfo)
	slog.Info("upstream response", "session", info.sessionID, "path", resp.Request.URL.Path, "status", resp.StatusCode,
		"content_type", resp.Header.Get("Content-Type"), "content_encoding", resp.Header.Get("Content-Encoding"))
	if resp.StatusCode == http.StatusUnauthorized {
		g.providers[info.route.harness].hideRejectedKey(resp)
		return nil
	}
	if info.route.usage != usageNone {
		resp.Body = newUsageTee(resp.Body, info.route.usage, resp.Header.Get("Content-Type"), func(u pricing.Usage) {
			g.addUsage(info.sessionID, info.model, u)
		})
	}
	return nil
}

// addUsage charges the budget with uncached input + cache writes + output (cache reads are cheap
// and excluded) and adds the response's estimated cost.
func (g *Gateway) addUsage(id uuid.UUID, model string, u pricing.Usage) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tokens := u.Input + u.CacheWrite + u.Output
	cost, priced := g.Pricing.Cost(model, u)
	total, err := g.Store.AddUsage(ctx, id, tokens, cost, priced)
	if err != nil {
		slog.Error("add usage", "session", id, "tokens", tokens, "err", err)
		return
	}
	slog.Info("tokens used", "session", id, "model", model, "tokens", tokens, "cost_usd", cost, "priced", priced, "total", total)
}

// requestModel reads the "model" field of an inference request body; empty if absent.
func requestModel(body []byte) string {
	var b struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &b)
	return b.Model
}

func (g *Gateway) proxyError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errNoCredential) {
		writeError(w, http.StatusServiceUnavailable, "credential unavailable")
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	slog.Error("upstream request", "path", r.URL.Path, "err", err)
	writeError(w, http.StatusBadGateway, "upstream request failed")
}

// credentialTransport attaches the real key at the last moment, so it never passes through Rewrite.
type credentialTransport struct{ g *Gateway }

func (t credentialTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	info := req.Context().Value(ctxKey{}).(*reqInfo)
	p := t.g.providers[info.route.harness]
	key, ok := p.key.get()
	if !ok {
		return nil, errNoCredential
	}
	p.setAuth(req.Header, key)
	return t.g.Transport.RoundTrip(req)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// truncate bounds attacker-controlled strings before they reach logs and events.
func truncate(s string) string {
	if len(s) > 256 {
		return s[:256]
	}
	return s
}
