package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"terrarium/internal/credentials"
	"terrarium/internal/pullrequest"
	"terrarium/internal/run"
	"terrarium/internal/store"
)

// Production GitHub upstreams.
const (
	DefaultGitHubBaseURL    = "https://github.com"
	DefaultGitHubAPIBaseURL = "https://api.github.com"
)

const (
	maxPRBody         = 1 << 20
	maxGitHubResponse = 5 << 20
	maxPushCommands   = 1 << 20
)

// githubTimeout bounds the gateway's own requests to GitHub.
const githubTimeout = 15 * time.Second

// githubHeaders are the sandbox's headers that reach GitHub: what git needs, and nothing that could
// change what a request means, such as X-HTTP-Method-Override.
var githubHeaders = []string{"Accept", "Accept-Encoding", "Content-Encoding", "Content-Type", "Git-Protocol", "User-Agent"}

type githubKind int

const (
	githubFetch githubKind = iota
	githubPushRefs
	githubPush
	githubPR
	githubCheckPR
	githubConfig
	githubOwn // the gateway's own requests, for the GitHub App and for mentions
)

type githubReq struct {
	kind     githubKind
	upstream *url.URL
	number   int // githubCheckPR
	auth     githubAuth
}

type githubCtxKey struct{}

// serveGitHub handles /github/: git smart HTTP for the run's repository, and creating and checking
// draft PRs on it; and for the worker the repository's config file. The sandbox authenticates with Basic terrarium:<secret>; the gateway's GitHub credential is
// attached only after the repository, branch and run checks pass.
func (g *Gateway) serveGitHub(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	secret, ok := proxySecret(r.Header.Get("Authorization"))
	if !ok {
		// git sends credentials only after a 401 challenge.
		w.Header().Set("WWW-Authenticate", `Basic realm="terrarium"`)
		writeError(w, http.StatusUnauthorized, "credential required")
		return
	}
	s, err := g.Store.GatewayRunBySecretHash(ctx, credentials.Hash(secret))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusForbidden, "missing or unknown credential")
		return
	}
	if err != nil {
		slog.Error("run lookup", "err", err)
		writeError(w, http.StatusServiceUnavailable, "run lookup failed")
		return
	}
	if s.Status != run.StatusRunning {
		g.denyGitHub(ctx, s, r, "status")
		writeError(w, http.StatusForbidden, "run not live")
		return
	}
	if s.Repo != "" && !g.GitHubRepos.Allows(s.Repo) {
		g.denyGitHub(ctx, s, r, "repository")
		writeError(w, http.StatusForbidden, "repository not allowed by this deployment")
		return
	}
	gr, ok := g.matchGitHub(r, s.Repo)
	// The worker reads the config file before there is a sandbox, so no sandbox can use this route.
	if !ok || (gr.kind == githubConfig && s.Configured) {
		g.denyGitHub(ctx, s, r, "route")
		writeError(w, http.StatusForbidden, "route not allowed")
		return
	}
	if gr.auth, err = g.githubAuthFor(ctx, s.Repo); err != nil {
		slog.Error("github credential", "run", s.ID, "repo", s.Repo, "err", err)
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	hasToken := gr.auth.token != ""
	if gr.kind == githubCheckPR && !hasToken {
		// Not 503: waiting does not help.
		writeError(w, http.StatusUnprocessableEntity, "this deployment has no GitHub credential for this repository")
		return
	}
	if gr.kind != githubFetch && gr.kind != githubConfig && !hasToken {
		writeError(w, http.StatusServiceUnavailable, "github credential unavailable")
		return
	}

	branches := branchesOf(s)
	switch gr.kind {
	case githubPush:
		if r.Header.Get("Content-Encoding") != "" {
			g.denyGitHub(ctx, s, r, "encoding")
			writeError(w, http.StatusUnsupportedMediaType, "encoded push bodies are not supported")
			return
		}
		refs, head, err := readPushCommands(r.Body)
		if err != nil {
			g.denyGitHub(ctx, s, r, "push: "+err.Error())
			writeError(w, http.StatusBadRequest, "malformed push")
			return
		}
		for _, c := range refs {
			if msg := pushAllowed(c, branches); msg != "" {
				g.denyGitHub(ctx, s, r, "push to "+truncate(c.ref)+": "+msg)
				writeError(w, http.StatusForbidden, msg)
				return
			}
		}
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head), r.Body))
		r.ContentLength = -1
		g.allowGitHub(ctx, s, r, map[string]any{"refs": refNames(refs)})
	case githubPR:
		body, err := io.ReadAll(io.LimitReader(r.Body, maxPRBody+1))
		if err != nil || len(body) > maxPRBody {
			writeError(w, http.StatusBadRequest, "read request body")
			return
		}
		pr, err := parseNewPR(body, branches)
		if err != nil {
			g.denyGitHub(ctx, s, r, truncate("pull request: "+err.Error()))
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		// Encoded again, so GitHub cannot read anything else than what was checked.
		if body, err = json.Marshal(pr); err != nil {
			writeError(w, http.StatusInternalServerError, "encode pull request")
			return
		}
		r.Header.Set("Content-Type", "application/json")
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		g.allowGitHub(ctx, s, r, map[string]any{"head": pr.Head})
	case githubCheckPR:
		g.checkPR(w, r, s, gr)
		return
	case githubConfig:
		g.serveConfig(w, r, s, gr.auth)
		return
	}
	slog.Info("github forward", "run", s.ID, "method", r.Method, "path", r.URL.Path)
	g.githubProxy.ServeHTTP(w, r.WithContext(context.WithValue(ctx, githubCtxKey{}, gr)))
}

// matchGitHub allows git fetch and push of exactly the run's repository, and creating and checking PRs
// on it. GitHub names are case-insensitive.
func (g *Gateway) matchGitHub(r *http.Request, repo string) (githubReq, bool) {
	if repo == "" || r.URL.RawPath != "" {
		return githubReq{}, false
	}
	p := strings.TrimPrefix(r.URL.Path, "/github/")
	if rest, ok := strings.CutPrefix(p, "api/repos/"); ok {
		if r.Method == http.MethodPost && strings.EqualFold(rest, repo+"/pulls") && r.URL.RawQuery == "" {
			return githubReq{kind: githubPR, upstream: g.githubURL(g.githubAPIBase, "/repos/"+repo+"/pulls", "")}, true
		}
		return githubReq{}, false
	}
	if number, ok := strings.CutPrefix(p, "check/pulls/"); ok {
		n, err := strconv.Atoi(number)
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || err != nil || n < 1 {
			return githubReq{}, false
		}
		return githubReq{kind: githubCheckPR, upstream: g.githubURL(g.githubAPIBase, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), ""), number: n}, true
	}
	if p == "config" {
		return githubReq{kind: githubConfig}, r.Method == http.MethodGet && r.URL.RawQuery == ""
	}
	var name, op string
	for _, suffix := range []string{"/info/refs", "/git-upload-pack", "/git-receive-pack"} {
		if n, ok := strings.CutSuffix(p, suffix); ok {
			name, op = strings.TrimSuffix(n, ".git"), suffix
		}
	}
	if !strings.EqualFold(name, repo) {
		return githubReq{}, false
	}
	upstreamPath := "/" + repo + ".git" + op
	switch {
	case op == "/info/refs" && r.Method == http.MethodGet:
		q := r.URL.Query()
		svc := q.Get("service")
		if len(q) != 1 || (svc != "git-upload-pack" && svc != "git-receive-pack") {
			return githubReq{}, false
		}
		kind := githubFetch
		if svc == "git-receive-pack" {
			kind = githubPushRefs
		}
		return githubReq{kind: kind, upstream: g.githubURL(g.githubBase, upstreamPath, "service="+svc)}, true
	case op == "/git-upload-pack" && r.Method == http.MethodPost && r.URL.RawQuery == "":
		return githubReq{kind: githubFetch, upstream: g.githubURL(g.githubBase, upstreamPath, "")}, true
	case op == "/git-receive-pack" && r.Method == http.MethodPost && r.URL.RawQuery == "":
		return githubReq{kind: githubPush, upstream: g.githubURL(g.githubBase, upstreamPath, "")}, true
	}
	return githubReq{}, false
}

func (g *Gateway) githubURL(base *url.URL, path, query string) *url.URL {
	u := *base
	u.Path = strings.TrimSuffix(base.Path, "/") + path
	u.RawQuery = query
	return &u
}

// branches are those a run may push to and open pull requests from: all under its own prefix, and for a
// follow-up the one with the earlier run's work, so that it can continue that and its pull request.
type branches struct{ prefix, inherited string }

func branchesOf(s store.GatewayRun) branches {
	return branches{run.BranchPrefix(s.ID.String()), s.Branch}
}

func (b branches) contain(branch string) bool {
	return strings.HasPrefix(branch, b.prefix) || (b.inherited != "" && branch == b.inherited)
}

func (b branches) String() string {
	if b.inherited == "" {
		return b.prefix + "..."
	}
	return b.prefix + "... or " + b.inherited
}

type pushCommand struct{ oldOID, newOID, ref string }

// zero reports git's all-zero object id (SHA-1 or SHA-256 length), which marks a ref that does
// not exist on one side of the update.
func zero(oid string) bool { return oid != "" && strings.Trim(oid, "0") == "" }

// pushAllowed returns why a ref update is refused, or "". A run may create and update its
// own branches only, so it cannot change what another person or run works on, the default branch included.
func pushAllowed(c pushCommand, own branches) string {
	branch, ok := strings.CutPrefix(c.ref, "refs/heads/")
	switch {
	case !ok:
		return "only branches can be pushed"
	case zero(c.newOID):
		return "deleting branches is not allowed"
	case !own.contain(branch):
		return "only " + own.String() + " can be pushed"
	}
	return ""
}

// newPR has every field of a PR creation that is allowed. GitHub knows more, among them head_repo, which
// takes the branch from a fork, and issue, which turns an existing issue into the PR.
type newPR struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Draft bool   `json:"draft"`
}

func parseNewPR(body []byte, own branches) (newPR, error) {
	var pr newPR
	// This package matches names exactly and refuses duplicates, as opposed to encoding/json.
	if err := json.Unmarshal(body, &pr, json.RejectUnknownMembers(true)); err != nil {
		return pr, fmt.Errorf("the pull request may only have title, body, head, base and draft: %.300s", err)
	}
	// "owner:branch" would name a branch of a fork.
	if !own.contain(pr.Head) || strings.Contains(pr.Head, ":") {
		return pr, errors.New("the pull request's head must be " + own.String())
	}
	if !pr.Draft {
		return pr, errors.New("only draft pull requests are allowed: set draft to true")
	}
	return pr, nil
}

// checkPR answers whether a PR can be the result of the run: 200, 422 with the reason why not, or 503 if
// GitHub gives no answer now.
func (g *Gateway) checkPR(w http.ResponseWriter, r *http.Request, s store.GatewayRun, gr githubReq) {
	pr, status, err := g.fetchPR(r.Context(), gr)
	if err != nil {
		slog.Warn("pull request check", "run", s.ID, "number", gr.number, "err", err)
		writeError(w, status, err.Error())
		return
	}
	if problem := pr.problem(s.Repo, branchesOf(s)); problem != "" {
		slog.Info("pull request refused", "run", s.ID, "number", gr.number, "problem", problem)
		writeError(w, http.StatusUnprocessableEntity, problem)
		return
	}
	writeJSON(w, http.StatusOK, pullrequest.Checked{Commit: pr.Head.SHA, Branch: pr.Head.Ref})
}

type githubPRState struct {
	State string `json:"state"`
	Draft bool   `json:"draft"`
	Head  struct {
		Ref  string   `json:"ref"`
		SHA  string   `json:"sha"`
		Repo struct { // null if the fork was deleted
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

func (p githubPRState) problem(repo string, own branches) string {
	switch {
	case p.State != "open":
		return "it is not open"
	case !p.Draft:
		return "it is not a draft"
	case !strings.EqualFold(p.Head.Repo.FullName, repo):
		return "its branch is not in " + repo
	case !own.contain(p.Head.Ref):
		return "it is not from a branch of this run (" + own.String() + ")"
	}
	return ""
}

// fetchPR returns the status to answer with if it fails.
func (g *Gateway) fetchPR(ctx context.Context, gr githubReq) (githubPRState, int, error) {
	var pr githubPRState
	status, err := g.getGitHub(ctx, gr, &pr)
	switch {
	case status == http.StatusNotFound:
		return pr, http.StatusUnprocessableEntity, errors.New("it does not exist in this run's repository")
	case err != nil:
		return pr, http.StatusServiceUnavailable, err
	}
	return pr, 0, nil
}

// getGitHub reads from GitHub's API. It returns GitHub's status, or 0 if there was no answer.
func (g *Gateway) getGitHub(ctx context.Context, gr githubReq, into any) (int, error) {
	return g.callGitHub(ctx, http.MethodGet, gr, http.NoBody, into)
}

// postGitHub is like getGitHub. Without an answer, GitHub may still have done what body asks for.
func (g *Gateway) postGitHub(ctx context.Context, gr githubReq, body, into any) (int, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	return g.callGitHub(ctx, http.MethodPost, gr, bytes.NewReader(b), into)
}

func (g *Gateway) callGitHub(ctx context.Context, method string, gr githubReq, body io.Reader, into any) (int, error) {
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, githubCtxKey{}, gr), githubTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, gr.upstream.String(), body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	// Not an http.Client: it would follow a redirect to where a renamed repository is now, which may not
	// be on the allowlist.
	resp, err := githubTransport{g}.RoundTrip(req)
	if err != nil {
		slog.Error("github request", "err", err)
		return 0, errors.New("GitHub is unreachable")
	}
	defer resp.Body.Close()
	ok := resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated
	switch {
	case resp.StatusCode == http.StatusTooManyRequests, resp.Header.Get("Retry-After") != "", resp.Header.Get("X-Ratelimit-Remaining") == "0" && !ok:
		return resp.StatusCode, errors.New("GitHub's rate limit is reached")
	case !ok:
		return resp.StatusCode, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, maxGitHubResponse), into); err != nil {
		return resp.StatusCode, errors.New("GitHub's answer is not readable")
	}
	return resp.StatusCode, nil
}

// readPushCommands reads the receive-pack command list (pkt-lines up to the first flush) and
// returns it with the raw bytes consumed, so they can be replayed upstream before the pack.
// Shallow lines from shallow clones precede the commands.
func readPushCommands(body io.Reader) ([]pushCommand, []byte, error) {
	var raw bytes.Buffer
	br := bufio.NewReader(io.LimitReader(body, maxPushCommands))
	var cmds []pushCommand
	for {
		var n [4]byte
		if _, err := io.ReadFull(br, n[:]); err != nil {
			return nil, nil, fmt.Errorf("read pkt-line: %w", err)
		}
		raw.Write(n[:])
		size, err := strconv.ParseUint(string(n[:]), 16, 16)
		if err != nil {
			return nil, nil, errors.New("bad pkt-line length")
		}
		if size == 0 {
			break
		}
		if size < 4 {
			return nil, nil, errors.New("bad pkt-line length")
		}
		line := make([]byte, size-4)
		if _, err := io.ReadFull(br, line); err != nil {
			return nil, nil, fmt.Errorf("read pkt-line: %w", err)
		}
		raw.Write(line)
		text, _, _ := strings.Cut(strings.TrimSuffix(string(line), "\n"), "\x00")
		if strings.HasPrefix(text, "shallow ") {
			continue
		}
		f := strings.Fields(text)
		if len(f) != 3 {
			return nil, nil, errors.New("bad command")
		}
		cmds = append(cmds, pushCommand{f[0], f[1], f[2]})
	}
	if len(cmds) == 0 {
		return nil, nil, errors.New("no commands")
	}
	// Bytes already buffered past the flush belong to the pack and are replayed too.
	rest, _ := br.Peek(br.Buffered())
	raw.Write(rest)
	return cmds, raw.Bytes(), nil
}

func refNames(cmds []pushCommand) []string {
	names := make([]string, len(cmds))
	for i, c := range cmds {
		names[i] = c.ref
	}
	return names
}

func (g *Gateway) allowGitHub(ctx context.Context, s store.GatewayRun, r *http.Request, extra map[string]any) {
	p := map[string]any{"decision": "allowed", "via": "github", "method": r.Method, "path": truncate(r.URL.Path)}
	for k, v := range extra {
		p[k] = v
	}
	g.event(ctx, s.ID, p)
}

func (g *Gateway) denyGitHub(ctx context.Context, s store.GatewayRun, r *http.Request, reason string) {
	slog.Info("github denied", "run", s.ID, "method", r.Method, "path", truncate(r.URL.Path), "reason", reason)
	g.event(ctx, s.ID, map[string]any{
		"decision": "denied", "via": "github", "method": r.Method, "path": truncate(r.URL.Path), "reason": reason,
	})
}

func (g *Gateway) newGitHubProxy() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			gr := pr.In.Context().Value(githubCtxKey{}).(githubReq)
			pr.Out.URL = gr.upstream
			pr.Out.Host = ""
			for name := range pr.Out.Header {
				if !slices.Contains(githubHeaders, name) {
					pr.Out.Header.Del(name)
				}
			}
		},
		Transport:     githubTransport{g},
		FlushInterval: -1,
		ErrorHandler:  g.proxyError,
	}
}

// githubTransport attaches the token at the last moment, like credentialTransport. Fetches and the
// config file go without a token when none is configured, so public repositories still work.
type githubTransport struct{ g *Gateway }

func (t githubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	gr := req.Context().Value(githubCtxKey{}).(githubReq)
	if token := gr.auth.token; token != "" {
		if gr.kind == githubFetch || gr.kind == githubPushRefs || gr.kind == githubPush {
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	} else if gr.kind != githubFetch && gr.kind != githubConfig {
		return nil, errNoCredential
	}
	resp, err := t.g.Transport.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		t.g.app.forget(gr.auth)
	}
	return resp, err
}
