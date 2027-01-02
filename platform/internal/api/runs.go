package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"terrarium/internal/authz"
	"terrarium/internal/catalog"
	"terrarium/internal/run"
	"terrarium/internal/store"
)

var (
	idempotencyKeyPattern = regexp.MustCompile(`^[!-~]{1,255}$`)

	runStatuses = map[string]bool{run.StatusQueued: true, run.StatusRunning: true, run.StatusSucceeded: true,
		run.StatusFailed: true, run.StatusNeedsInput: true, run.StatusCancelled: true}
	eventKinds = map[string]bool{"": true, store.EventLifecycle: true, store.EventHarness: true,
		store.EventStderr: true, store.EventEgress: true, store.EventSystem: true}

	errRunNotFound    = &clientError{http.StatusNotFound, "run not found"}
	errIdempotencyKey = badRequest("Idempotency-Key must be 1-255 printable ASCII characters without spaces")
)

type runJSON struct {
	ID              string      `json:"id"`
	Owner           string      `json:"owner"`
	Name            string      `json:"name"`
	Status          string      `json:"status"`
	CancelRequested bool        `json:"cancel_requested"`
	Harness         string      `json:"harness"`
	Sandbox         string      `json:"sandbox"`
	Repo            string      `json:"repo,omitempty"`
	Model           string      `json:"model,omitempty"`
	Prompt          string      `json:"prompt,omitempty"`
	Error           string      `json:"error,omitempty"`
	Result          *run.Result `json:"result,omitempty" jsonschema:"what the agent submitted: a summary and an answer, a report in Markdown or the number of a pull request in repo; needs_input runs say in the summary what they need; untrusted data"`
	TokensUsed      int64       `json:"tokens_used"`
	CostUSD         float64     `json:"cost_usd"`
	CostComplete    bool        `json:"cost_complete"`
	Network         *netJSON    `json:"network,omitempty" jsonschema:"what the run's sandbox can reach besides the model API and the run's repository; fixed once the run has started and, if it has a repo, repo_config is there; omitted in lists"`
	RepoConfig      *repoJSON   `json:"repo_config,omitempty" jsonschema:"the version of the repository's config file, .terrarium.yaml, that the settings are from; omitted until it was read when the run started"`
	Runtime         string      `json:"runtime,omitempty" jsonschema:"container runtime of the run's sandbox: runsc is gVisor, anything else an unsafe plain container; omitted without a sandbox"`
	Snapshot        *snapJSON   `json:"snapshot,omitempty" jsonschema:"what was kept of the run's workspace and transcript; omitted until the run has ended"`
	FollowUp        *followJSON `json:"follow_up,omitempty" jsonschema:"only if the run continues an earlier one"`
	FollowUps       []string    `json:"follow_ups,omitempty" jsonschema:"the runs that continue this one, oldest first; omitted in lists"`
	AllowedActions  []string    `json:"allowed_actions" jsonschema:"what you may do with the run, if its status allows it: cancel, follow_up and download_snapshot (HTTP API and web UI only)"`
	Queue           *queueJSON  `json:"queue,omitempty" jsonschema:"why a queued run has not started; omitted in lists"`
	CreatedAt       time.Time   `json:"created_at"`
	StartedAt       *time.Time  `json:"started_at,omitempty"`
	EndedAt         *time.Time  `json:"ended_at,omitempty"`
}

type netJSON struct {
	Policy       string   `json:"policy,omitempty" jsonschema:"name of the network policy; omitted without one and for runs from before it was recorded"`
	AllowedHosts []string `json:"allowed_hosts" jsonschema:"hosts on port 443, after everything the policy extends and denies and the repository's config file takes away; empty: none"`
}

type repoJSON struct {
	Commit string `json:"commit,omitempty" jsonschema:"head of the default branch when the file was read; omitted if the repository had no commits"`
	Found  bool   `json:"found" jsonschema:"false: there is no such file, so the settings are the deployment's own"`
}

type queueJSON struct {
	WaitsFor string `json:"waits_for" jsonschema:"slot (its turn), snapshot (the earlier run's is still being saved) or daily_limit (the owner's running runs may use up the rest of today's limit)"`
	Position int    `json:"position,omitempty" jsonschema:"place among the runs that wait for a slot; 1 is next"`
}

type snapJSON struct {
	Status    string     `json:"status" jsonschema:"pending (being saved), available, missing or expired"`
	Reason    string     `json:"reason,omitempty" jsonschema:"why it is missing"`
	SizeBytes int64      `json:"size_bytes,omitempty" jsonschema:"compressed size"`
	ExpiresAt *time.Time `json:"expires_at,omitempty" jsonschema:"when it is deleted"`
}

type followJSON struct {
	Of         string `json:"of" jsonschema:"the earlier run"`
	StartClean bool   `json:"start_clean" jsonschema:"the earlier run's snapshot was not wanted"`
	Branch     string `json:"branch,omitempty" jsonschema:"the earlier run's branch, which this run may push to"`
	Inherited  string `json:"inherited,omitempty" jsonschema:"what the run started with: conversation (the agent went on in the same conversation and workspace), workspace (the files without the conversation) or result (only the earlier result and branch); omitted until its sandbox is ready"`
	Reason     string `json:"reason,omitempty" jsonschema:"why it is less than the conversation although start_clean is false"`
}

// toRunJSON shows a run to the caller. It leaves out Network, FollowUps and Queue (see oneRun).
func (s *Server) toRunJSON(ctx context.Context, r store.Run) runJSON {
	allowed := []string{}
	for _, action := range authz.Actions {
		if s.Policy.Check(caller(ctx).user, action, r) == nil {
			allowed = append(allowed, string(action))
		}
	}
	var snapshot *snapJSON
	if s := r.Snapshot; s.Status != "" {
		snapshot = &snapJSON{s.Status, s.Reason, s.Bytes, s.ExpiresAt}
	}
	var followUp *followJSON
	if f := r.FollowUp; f != nil {
		followUp = &followJSON{f.Of.String(), f.StartClean, f.Branch, f.Inherited, f.Reason}
	}
	var repoConfig *repoJSON
	if c := r.Spec.RepoConfig; c != nil {
		repoConfig = &repoJSON{c.Commit, c.Found}
	}
	return runJSON{
		ID: r.ID.String(), Owner: r.Owner, Name: r.Name, Status: r.Status, CancelRequested: r.CancelRequestedAt != nil,
		Harness: r.Spec.Harness, Sandbox: r.Spec.Sandbox, Repo: r.Spec.Repo, Model: r.Spec.Model, Prompt: r.Prompt,
		Error: r.Error, Result: r.Result, TokensUsed: r.TokensUsed, CostUSD: r.CostUSD, CostComplete: r.CostComplete, Runtime: r.Runtime, RepoConfig: repoConfig, Snapshot: snapshot, FollowUp: followUp, AllowedActions: allowed, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, EndedAt: r.EndedAt,
	}
}

func (s *Server) oneRun(ctx context.Context, r store.Run) (runJSON, error) {
	out := s.toRunJSON(ctx, r)
	out.Network = &netJSON{r.Spec.Network.Policy, append([]string{}, r.Spec.Network.Allow...)}
	ids, err := s.Store.FollowUps(ctx, r.ID)
	for _, id := range ids {
		out.FollowUps = append(out.FollowUps, id.String())
	}
	if err != nil || r.Status != run.StatusQueued {
		return out, err
	}
	w, err := s.Store.Waiting(ctx, r.ID, s.DailyLimitUSD)
	if errors.Is(err, store.ErrNotFound) { // it has started since r was read
		return out, nil
	}
	out.Queue = &queueJSON{w.For, w.Position}
	return out, err
}

// writeRun answers with one run, or with err.
func (s *Server) writeRun(w http.ResponseWriter, r *http.Request, status int, rn store.Run, err error) {
	var out runJSON
	if err == nil {
		out, err = s.oneRun(r.Context(), rn)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, status, out)
}

// createRunRequest is hashed to recognise a retry, so optional fields must be omitempty: a new one
// then leaves the hashes of earlier requests unchanged. The jsonschema tags are for start_run (mcp.go).
type createRunRequest struct {
	Name    string `json:"name" jsonschema:"short label for people, 1-120 characters, need not be unique"`
	Harness string `json:"harness" jsonschema:"claude-code, or codex (experimental)"`
	Prompt  string `json:"prompt" jsonschema:"the whole task, at most 100 KB; the agent sees nothing else from you and cannot ask questions"`
	Repo    string `json:"repo,omitempty" jsonschema:"GitHub repository as owner/name, one this deployment allows, cloned into the agent's working directory"`
	Sandbox string `json:"sandbox,omitempty" jsonschema:"a sandbox from list_options; default: the one that the repository's config file chooses, else default"`
	Model   string `json:"model,omitempty" jsonschema:"model for the harness; default: the harness's own"`
}

// followUpRequest is hashed like createRunRequest. The jsonschema tags are for follow_up_run (mcp.go).
type followUpRequest struct {
	Prompt     string `json:"prompt" jsonschema:"what to do next, or the answer to what the agent asked, at most 100 KB"`
	Name       string `json:"name,omitempty" jsonschema:"short label for people; default: the earlier run's"`
	Model      string `json:"model,omitempty" jsonschema:"model for the harness; default: the earlier run's"`
	StartClean bool   `json:"start_clean,omitempty" jsonschema:"start a new conversation in a clean workspace; the agent still gets the earlier prompts and results and the earlier branch"`
}

// idempotencyKey returns false if it has already answered.
func (s *Server) idempotencyKey(w http.ResponseWriter, r *http.Request) (key string, ok bool) {
	if keys := r.Header.Values("Idempotency-Key"); len(keys) > 0 {
		if key = keys[0]; len(keys) > 1 || !idempotencyKeyPattern.MatchString(key) {
			s.fail(w, errIdempotencyKey)
			return "", false
		}
	}
	return key, true
}

func (s *Server) postRun(w http.ResponseWriter, r *http.Request) {
	var req createRunRequest
	key, ok := s.idempotencyKey(w, r)
	if !ok || !decode(w, r, &req) {
		return
	}
	rn, err := s.createRun(r.Context(), owner(r.Context()), key, req)
	s.writeRun(w, r, http.StatusAccepted, rn, err)
}

func (s *Server) followUp(w http.ResponseWriter, r *http.Request) {
	var req followUpRequest
	key, ok := s.idempotencyKey(w, r)
	if !ok || !decode(w, r, &req) {
		return
	}
	rn, err := s.continueRun(r.Context(), owner(r.Context()), key, r.PathValue("id"), req)
	s.writeRun(w, r, http.StatusAccepted, rn, err)
}

func (s *Server) createRun(ctx context.Context, who, key string, req createRunRequest) (store.Run, error) {
	req.Name = strings.Join(strings.Fields(req.Name), " ")
	if req.Name == "" || utf8.RuneCountInString(req.Name) > maxNameRunes {
		return store.Run{}, badRequest(fmt.Sprintf("name is required (1-%d characters)", maxNameRunes))
	}
	if msg := validatePrompt(req.Prompt); msg != "" {
		return store.Run{}, badRequest(msg)
	}
	if req.Repo != "" && !run.ValidRepo(req.Repo) {
		return store.Run{}, badRequest("repo must be owner/name")
	}
	return s.startRun(ctx, req, store.NewRun{Owner: who, Name: req.Name, Prompt: req.Prompt, IdempotencyKey: key},
		catalog.Request{Harness: req.Harness, Sandbox: req.Sandbox, Repo: req.Repo, Model: req.Model})
}

// continueRun starts a run that goes on where an ended one stopped. The harness and the repository stay the
// same, because the conversation and the workspace belong to them. The settings, setup commands included, are
// those the sandbox file has now. If the user named no sandbox for the earlier run, the repository's config file
// chooses again. The new run belongs to who, whoever owns the earlier one.
func (s *Server) continueRun(ctx context.Context, who, key, rawID string, req followUpRequest) (store.Run, error) {
	from, err := s.runFor(ctx, rawID, authz.FollowUp)
	if err != nil {
		return store.Run{}, err
	}
	if !run.Terminal(from.Status) {
		return store.Run{}, &clientError{http.StatusConflict, "the run has not ended yet"}
	}
	req.Name = strings.Join(strings.Fields(req.Name), " ")
	if utf8.RuneCountInString(req.Name) > maxNameRunes {
		return store.Run{}, badRequest(fmt.Sprintf("name is too long (at most %d characters)", maxNameRunes))
	}
	if msg := validatePrompt(req.Prompt); msg != "" {
		return store.Run{}, badRequest(msg)
	}
	hashed := struct {
		Of uuid.UUID `json:"follow_up_of"`
		followUpRequest
	}{from.ID, req}
	sandbox := from.Spec.Sandbox
	if from.Spec.SandboxOpen {
		sandbox = ""
	}
	return s.startRun(ctx, hashed, store.NewRun{
		Owner: who, Name: cmp.Or(req.Name, from.Name), Prompt: req.Prompt, IdempotencyKey: key, FollowUpOf: &from.ID, StartClean: req.StartClean,
	}, catalog.Request{Harness: from.Spec.Harness, Sandbox: sandbox, Repo: from.Spec.Repo, Model: cmp.Or(req.Model, from.Spec.Model)})
}

// startRun creates the run and its workflow, or returns the run that an earlier attempt of the same request
// created. request is what makes requests the same.
func (s *Server) startRun(ctx context.Context, request any, n store.NewRun, c catalog.Request) (store.Run, error) {
	rn, err := s.storeRun(ctx, request, n, c)
	if err == nil && rn.Status == run.StatusQueued {
		s.tellWorkflow(ctx, "start", rn.ID, s.Workflows.Start)
	}
	return rn, err
}

func (s *Server) storeRun(ctx context.Context, request any, n store.NewRun, c catalog.Request) (store.Run, error) {
	b, err := json.Marshal(request)
	if err != nil {
		return store.Run{}, err
	}
	hash := sha256.Sum256(b)
	// Read before looking for an earlier attempt: that one may use up the limit, and its retry must still succeed.
	spent, err := s.Store.Spending(ctx, n.Owner, s.DailyLimitUSD)
	if err != nil {
		return store.Run{}, err
	}
	if n.IdempotencyKey != "" {
		// Before looking at the sandbox and the repository, so a retry still works if they were removed meanwhile.
		rn, err := s.Store.RunByIdempotencyKey(ctx, n.Owner, n.IdempotencyKey, hash[:])
		if !errors.Is(err, store.ErrNotFound) {
			return rn, idempotencyError(err)
		}
	}
	// Only an early answer. What counts is the check when the run starts, because other runs can spend until then.
	if spent.Reached() {
		return store.Run{}, &clientError{http.StatusTooManyRequests, spent.Refusal(n.Owner)}
	}
	if c.Repo != "" && !s.Repos.Allows(c.Repo) {
		return store.Run{}, badRequest(s.repoRefusal(c.Repo))
	}
	if n.Spec, err = s.Catalog.Resolve(c); err != nil {
		return store.Run{}, badRequest(err.Error())
	}
	n.RequestHash = hash[:]
	rn, err := s.Store.CreateRun(ctx, n)
	return rn, idempotencyError(err)
}

// repoRefusal also says what is allowed: nothing else tells a user or an MCP client.
func (s *Server) repoRefusal(repo string) string {
	if len(s.Repos) == 0 {
		return "no repository can be used yet: the operator has to list the allowed ones in TERRARIUM_GITHUB_REPOS"
	}
	return fmt.Sprintf("repository %s is not on this deployment's list (TERRARIUM_GITHUB_REPOS), which allows: %s", repo, strings.Join(s.Repos, ", "))
}

func idempotencyError(err error) error {
	if errors.Is(err, store.ErrIdempotencyConflict) {
		return &clientError{http.StatusConflict, "Idempotency-Key was already used for a different request"}
	}
	return err
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	statuses, bad := csvParam(q.Get("status"), runStatuses)
	if bad != "" {
		writeError(w, http.StatusBadRequest, "unknown status "+strconv.Quote(bad))
		return
	}
	limit, offset, err := page(q)
	if err != nil {
		s.fail(w, err)
		return
	}
	list, total, err := s.Store.ListRuns(r.Context(), statuses, limit, offset)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := make([]runJSON, 0, len(list))
	for _, rn := range list {
		rn.Prompt, rn.Result = "", nil // up to 100 KB each
		out = append(out, s.toRunJSON(r.Context(), rn))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out, "total": total})
}

func page(q url.Values) (limit, offset int, err error) {
	if limit, err = intParam(q.Get("limit"), 50, 1, 200); err != nil {
		return 0, 0, badRequest("limit: " + err.Error())
	}
	if offset, err = intParam(q.Get("offset"), 0, 0, 1<<30); err != nil {
		return 0, 0, badRequest("offset: " + err.Error())
	}
	return limit, offset, nil
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	rn, err := s.findRun(r.Context(), r.PathValue("id"))
	s.writeRun(w, r, http.StatusOK, rn, err)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	rn, err := s.stopRun(r.Context(), owner(r.Context()), r.PathValue("id"))
	s.writeRun(w, r, http.StatusOK, rn, err)
}

// runFor returns a run if the caller may do action with it.
func (s *Server) runFor(ctx context.Context, rawID string, action authz.Action) (store.Run, error) {
	rn, err := s.findRun(ctx, rawID)
	if err != nil {
		return rn, err
	}
	if err := s.Policy.Check(caller(ctx).user, action, rn); err != nil {
		return store.Run{}, &clientError{http.StatusForbidden, err.Error()}
	}
	return rn, nil
}

func (s *Server) stopRun(ctx context.Context, who, rawID string) (store.Run, error) {
	rn, err := s.runFor(ctx, rawID, authz.Cancel)
	if err == nil {
		rn, err = s.Store.CancelRun(ctx, rn.ID, who)
	}
	if err == nil && rn.CancelRequestedAt != nil && !run.Terminal(rn.Status) {
		s.tellWorkflow(ctx, "cancel", rn.ID, s.Workflows.Cancel)
	}
	return rn, err
}

// tellWorkflow does not fail the request: the store already holds what was asked for, and the worker
// repeats calls that did not arrive (orchestration.Reconciler).
func (s *Server) tellWorkflow(ctx context.Context, what string, id uuid.UUID, call func(context.Context, uuid.UUID) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := call(ctx, id); err != nil {
		s.Log.Warn(what+" workflow; the worker will retry", "run", id, "err", err)
	}
}

func (s *Server) findRun(ctx context.Context, rawID string) (store.Run, error) {
	id, err := uuid.Parse(rawID)
	if err != nil {
		return store.Run{}, errRunNotFound
	}
	rn, err := s.Store.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Run{}, errRunNotFound
	}
	return rn, err
}

func (s *Server) runEvents(w http.ResponseWriter, r *http.Request) {
	rn, err := s.findRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	q := r.URL.Query()
	after, err := intParam(q.Get("after"), 0, 0, math.MaxInt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "after: "+err.Error())
		return
	}
	kind := q.Get("kind")
	if !eventKinds[kind] {
		writeError(w, http.StatusBadRequest, "unknown kind "+strconv.Quote(kind))
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		last, err := intParam(r.Header.Get("Last-Event-ID"), 0, 0, math.MaxInt)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Last-Event-ID: "+err.Error())
			return
		}
		// A reconnecting browser repeats the original `after` and adds the newer header.
		s.streamRunEvents(w, r, rn.ID, int64(max(after, last)), kind)
		return
	}
	limit, err := intParam(q.Get("limit"), 500, 1, 1000)
	if err != nil {
		writeError(w, http.StatusBadRequest, "limit: "+err.Error())
		return
	}
	events, err := s.Store.RunEvents(r.Context(), rn.ID, int64(after), kind, limit)
	if err != nil {
		s.internal(w, err)
		return
	}
	next := int64(after)
	if len(events) > 0 {
		next = events[len(events)-1].ID
	} else {
		events = []store.RunEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "next_after": next})
}

func (s *Server) streamRunEvents(w http.ResponseWriter, r *http.Request, id uuid.UUID, after int64, kind string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ctx := r.Context()
	lastWrite := time.Now()
	for {
		// Status before events: a terminal status commits together with its event, so the read that
		// follows cannot miss it.
		rn, err := s.Store.GetRun(ctx, id)
		var events []store.RunEvent
		if err == nil {
			events, err = s.Store.RunEvents(ctx, id, after, kind, 500)
		}
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Error("sse run events", "err", err)
			}
			return
		}
		for _, e := range events {
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.ID, e.Kind, b)
			after = e.ID
		}
		if len(events) > 0 {
			flusher.Flush()
			lastWrite = time.Now()
			continue // drain backlog before sleeping
		}
		if run.Terminal(rn.Status) {
			return
		}
		if time.Since(lastWrite) > 15*time.Second {
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
			lastWrite = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.EventPoll):
		}
	}
}
