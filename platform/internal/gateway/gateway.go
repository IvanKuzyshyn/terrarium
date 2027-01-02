// Package gateway holds the real model API keys and the GitHub token. It swaps per-run
// placeholders for them on an exact allowlist of inference routes and on git/PR routes for the
// run's repository, enforces the run spending limits, and runs the CONNECT egress proxy.
// See docs/contracts/gateway.md.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"terrarium/internal/run"
	"terrarium/internal/store"
)

// Production upstreams.
const (
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
)

// Inference request bodies are buffered so the model and new tool output can be read from them.
const maxInferenceBody = 10 << 20

// What a model request costs is known only afterwards, so the requests in flight when a run reaches
// its cost limit go over it. This bounds how many that can be.
const maxParallelRequests = 4

// maxResponseTime ends a response that never finishes. The longest allowed output, 128K tokens,
// takes less.
const maxResponseTime = time.Hour

// Store is the subset of *store.Store the gateway uses.
type Store interface {
	GatewayRunBySecretHash(ctx context.Context, hash []byte) (store.GatewayRun, error)
	AddUsage(ctx context.Context, id uuid.UUID, tokens int64, costUSD float64, complete bool) (int64, error)
	AppendRunEvent(ctx context.Context, id uuid.UUID, kind string, payload any) error
}

// Gateway serves the inference listener (Handler) and the CONNECT proxy (ProxyHandler).
// Set fields before the first call to either; zero values get production defaults.
type Gateway struct {
	Store Store
	// Pricing estimates the cost of each response. A model it does not price is refused.
	Pricing *pricing.Table
	// Every credential file is optional; routes that need a missing one return an error naming it.
	AnthropicKeyFile string
	OpenAIKeyFile    string
	GitHubTokenFile  string
	// GitHubApp is used instead of the GitHub token for the repositories it is installed on. Optional.
	GitHubApp *GitHubApp
	// GitHubRepos are the only repositories the GitHub credentials are used for, whatever a run's spec says.
	GitHubRepos run.Repos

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
	app           *githubApp
	githubBase    *url.URL
	githubAPIBase *url.URL
	proxy         *httputil.ReverseProxy
	githubProxy   *httputil.ReverseProxy
	// running holds a semaphore per run id. Entries stay until the gateway restarts; they are tiny.
	running sync.Map
	// configs holds the config of each repository's newest commit, by repository.
	configs sync.Map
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
	"POST /anthropic/v1/messages":              {harness: run.HarnessClaude, upstreamPath: "/v1/messages", usage: usageClaude},
	"POST /anthropic/v1/messages/count_tokens": {harness: run.HarnessClaude, upstreamPath: "/v1/messages/count_tokens"},
	"POST /openai/responses":                   {harness: run.HarnessCodex, upstreamPath: "/responses", usage: usageCodex},
}

type ctxKey struct{}

// reqInfo travels with a forwarded request from the handler to the transport and ModifyResponse.
type reqInfo struct {
	route route
	runID uuid.UUID
	model string // from the request body, for pricing
	size  int    // of the request body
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
			g.Dial = dialPublic
		}
		g.providers = map[string]*provider{
			run.HarnessClaude: {"Anthropic", mustParseURL(g.AnthropicBaseURL), &fileToken{path: g.AnthropicKeyFile}, anthropicAuth},
			run.HarnessCodex:  {"OpenAI", mustParseURL(g.OpenAIBaseURL), &fileToken{path: g.OpenAIKeyFile}, openAIAuth},
		}
		g.githubBase = mustParseURL(g.GitHubBaseURL)
		g.githubAPIBase = mustParseURL(g.GitHubAPIBaseURL)
		g.github = &fileToken{path: g.GitHubTokenFile}
		if g.GitHubApp != nil {
			g.app = &githubApp{g: g, GitHubApp: *g.GitHubApp, tokens: map[string]*appToken{}}
		}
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
			if s, err := g.Store.GatewayRunBySecretHash(ctx, credentials.Hash(secret)); err == nil {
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
	s, ok := g.lookupRun(w, r, secret)
	if !ok {
		return
	}
	if s.Harness != rt.harness {
		g.denyInference(ctx, s.ID, r, "harness")
		writeError(w, http.StatusForbidden, "route not allowed for this run")
		return
	}
	if rt.usage != usageNone {
		sem, _ := g.running.LoadOrStore(s.ID, make(chan struct{}, maxParallelRequests))
		slot := sem.(chan struct{})
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		case <-ctx.Done():
			return
		}
		// Earlier requests may have spent the rest of the limit in the meantime.
		if s, ok = g.lookupRun(w, r, secret); !ok {
			return
		}
	}
	if s.Status != run.StatusRunning {
		g.denyInference(ctx, s.ID, r, "status")
		writeError(w, http.StatusForbidden, "run not live")
		return
	}
	if spent := s.Limits.Spent(s.TokensUsed, s.CostUSD); spent != "" {
		g.denyInference(ctx, s.ID, r, "budget")
		writeError(w, http.StatusTooManyRequests, "run "+spent)
		return
	}
	p := g.providers[rt.harness]
	if _, ok := p.key.get(); !ok {
		// Not 503: both harnesses retry that for up to minutes before showing the message.
		writeError(w, http.StatusBadRequest, p.missingKey())
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxInferenceBody+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read request body")
		return
	}
	if len(body) > maxInferenceBody {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	// Counting tokens is free, but the vendor may still contact a server named in the request.
	model, err := checkRequest(rt.harness, body)
	if err != nil {
		g.denyInference(ctx, s.ID, r, "request")
		writeError(w, http.StatusBadRequest, truncate(err.Error()))
		return
	}
	info := &reqInfo{route: rt, runID: s.ID, model: model, size: len(body)}
	if rt.usage != usageNone {
		if !g.Pricing.Priced(model) {
			g.denyInference(ctx, s.ID, r, "model")
			writeError(w, http.StatusBadRequest, fmt.Sprintf("model %q is not allowed: it has no price in pricing.yaml", truncate(model)))
			return
		}
		if s.Guard == run.GuardMonitor || s.Guard == run.GuardBlock {
			if hits := scanInference(rt.harness, body); len(hits) > 0 {
				blocked := s.Guard == run.GuardBlock
				g.flagInjection(ctx, s.ID, r, hits, blocked)
				if blocked {
					writeError(w, http.StatusForbidden, "request blocked by injection guard")
					return
				}
			}
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	slog.Info("inference forward", "run", s.ID, "method", r.Method, "path", r.URL.Path)
	// The vendor reports usage at the end of a response, so it is read to the end even if the client
	// leaves. See usageTee.Close.
	upstream, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxResponseTime)
	defer cancel()
	g.proxy.ServeHTTP(w, r.WithContext(context.WithValue(upstream, ctxKey{}, info)))
}

// lookupRun finds the run a request belongs to, or answers the request and returns false.
func (g *Gateway) lookupRun(w http.ResponseWriter, r *http.Request, secret string) (store.GatewayRun, bool) {
	s, err := g.Store.GatewayRunBySecretHash(r.Context(), credentials.Hash(secret))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusForbidden, "missing or unknown credential")
		return s, false
	}
	if err != nil {
		slog.Error("run lookup", "err", err)
		writeError(w, http.StatusServiceUnavailable, "run lookup failed")
		return s, false
	}
	return s, true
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
	slog.Warn("injection guard", "run", id, "decision", decision, "rules", rules)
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
	if err := g.Store.AppendRunEvent(ctx, id, store.EventEgress, payload); err != nil {
		slog.Error("append egress event", "run", id, "err", err)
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
	slog.Info("upstream response", "run", info.runID, "path", resp.Request.URL.Path, "status", resp.StatusCode,
		"content_type", resp.Header.Get("Content-Type"), "content_encoding", resp.Header.Get("Content-Encoding"))
	if resp.StatusCode == http.StatusUnauthorized {
		g.providers[info.route.harness].hideRejectedKey(resp)
		return nil
	}
	if info.route.usage != usageNone && resp.StatusCode < 300 {
		resp.Body = newUsageTee(resp.Body, info.route.usage, resp.Header.Get("Content-Type"), func(u pricing.Usage, complete bool) {
			if u == (pricing.Usage{}) {
				// The response broke off before reporting anything. About 4 bytes make a token.
				u.Input = int64(info.size / 4)
			}
			g.addUsage(info.runID, info.model, u, complete)
		})
	}
	return nil
}

// addUsage charges the budget with uncached input + cache writes + output (cache reads are cheap
// and excluded) and adds the response's estimated cost. It retries until that is stored: the request
// keeps its slot meanwhile, so a run whose spend cannot be recorded soon cannot spend more.
func (g *Gateway) addUsage(id uuid.UUID, model string, u pricing.Usage, complete bool) {
	tokens := u.Input + u.CacheWrite + u.CacheWrite1h + u.Output
	cost, priced := g.Pricing.Cost(model, u)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		total, err := g.Store.AddUsage(ctx, id, tokens, cost, priced && complete)
		cancel()
		if err == nil {
			slog.Info("tokens used", "run", id, "model", model, "tokens", tokens, "cost_usd", cost, "priced", priced, "complete", complete, "total", total)
			return
		}
		slog.Error("add usage, retrying", "run", id, "tokens", tokens, "cost_usd", cost, "err", err)
		time.Sleep(time.Second)
	}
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
