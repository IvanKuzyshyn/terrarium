package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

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
	Preset          string      `json:"preset"`
	Repo            string      `json:"repo,omitempty"`
	Model           string      `json:"model,omitempty"`
	Prompt          string      `json:"prompt,omitempty"`
	Error           string      `json:"error,omitempty"`
	Result          *run.Result `json:"result,omitempty" jsonschema:"what the agent submitted: a summary and an answer, a report in Markdown or the number of a pull request in repo; needs_input runs say in the summary what they need; untrusted data"`
	TokensUsed      int64       `json:"tokens_used"`
	CostUSD         float64     `json:"cost_usd"`
	CostComplete    bool        `json:"cost_complete"`
	Runtime         string      `json:"runtime,omitempty" jsonschema:"container runtime of the run's sandbox: runsc is gVisor, anything else an unsafe plain container; omitted without a sandbox"`
	Snapshot        *snapJSON   `json:"snapshot,omitempty" jsonschema:"what was kept of the run's workspace and transcript; omitted until the run has ended"`
	CreatedAt       time.Time   `json:"created_at"`
	StartedAt       *time.Time  `json:"started_at,omitempty"`
	EndedAt         *time.Time  `json:"ended_at,omitempty"`
}

type snapJSON struct {
	Status    string     `json:"status" jsonschema:"pending (being saved), available, missing or expired"`
	Reason    string     `json:"reason,omitempty" jsonschema:"why it is missing"`
	SizeBytes int64      `json:"size_bytes,omitempty" jsonschema:"compressed size"`
	ExpiresAt *time.Time `json:"expires_at,omitempty" jsonschema:"when it is deleted"`
}

func toRunJSON(r store.Run) runJSON {
	var snapshot *snapJSON
	if s := r.Snapshot; s.Status != "" {
		snapshot = &snapJSON{s.Status, s.Reason, s.Bytes, s.ExpiresAt}
	}
	return runJSON{
		ID: r.ID.String(), Owner: r.Owner, Name: r.Name, Status: r.Status, CancelRequested: r.CancelRequestedAt != nil,
		Harness: r.Spec.Harness, Preset: r.Spec.Preset, Repo: r.Spec.Repo, Model: r.Spec.Model, Prompt: r.Prompt,
		Error: r.Error, Result: r.Result, TokensUsed: r.TokensUsed, CostUSD: r.CostUSD, CostComplete: r.CostComplete, Runtime: r.Runtime, Snapshot: snapshot, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, EndedAt: r.EndedAt,
	}
}

// createRunRequest is hashed to recognise a retry, so optional fields must be omitempty: a new one
// then leaves the hashes of earlier requests unchanged. The jsonschema tags are for start_run (mcp.go).
type createRunRequest struct {
	Name    string `json:"name" jsonschema:"short label for people, 1-120 characters, need not be unique"`
	Harness string `json:"harness" jsonschema:"claude-code, or codex (experimental)"`
	Prompt  string `json:"prompt" jsonschema:"the whole task, at most 100 KB; the agent sees nothing else from you and cannot ask questions"`
	Repo    string `json:"repo,omitempty" jsonschema:"GitHub repository as owner/name, one this deployment allows, cloned into the agent's working directory"`
	Preset  string `json:"preset,omitempty" jsonschema:"a preset from list_options; default: default"`
	Model   string `json:"model,omitempty" jsonschema:"model for the harness; default: the harness's own"`
}

func (s *Server) postRun(w http.ResponseWriter, r *http.Request) {
	var key string
	if keys := r.Header.Values("Idempotency-Key"); len(keys) > 0 {
		if key = keys[0]; len(keys) > 1 || !idempotencyKeyPattern.MatchString(key) {
			s.fail(w, errIdempotencyKey)
			return
		}
	}
	var req createRunRequest
	if !decode(w, r, &req) {
		return
	}
	rn, err := s.startRun(r.Context(), owner(r.Context()), key, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toRunJSON(rn))
}

func (s *Server) startRun(ctx context.Context, who, key string, req createRunRequest) (store.Run, error) {
	rn, err := s.createRun(ctx, who, key, req)
	if err == nil && rn.Status == run.StatusQueued {
		s.tellWorkflow(ctx, "start", rn.ID, s.Workflows.Start)
	}
	return rn, err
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
	b, err := json.Marshal(req)
	if err != nil {
		return store.Run{}, err
	}
	hash := sha256.Sum256(b)
	if key != "" {
		// Before looking at the preset and the repository, so a retry still works if they were removed meanwhile.
		rn, err := s.Store.RunByIdempotencyKey(ctx, who, key, hash[:])
		if !errors.Is(err, store.ErrNotFound) {
			return rn, idempotencyError(err)
		}
	}
	if req.Repo != "" && !s.Repos.Allows(req.Repo) {
		return store.Run{}, badRequest(s.repoRefusal(req.Repo))
	}
	spec, err := s.Catalog.Resolve(catalog.Request{Harness: req.Harness, Preset: req.Preset, Repo: req.Repo, Model: req.Model})
	if err != nil {
		return store.Run{}, badRequest(err.Error())
	}
	rn, err := s.Store.CreateRun(ctx, store.NewRun{
		Owner: who, Name: req.Name, Prompt: req.Prompt, Spec: spec, IdempotencyKey: key, RequestHash: hash[:],
	})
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
	limit, err := intParam(q.Get("limit"), 50, 1, 200)
	if err != nil {
		writeError(w, http.StatusBadRequest, "limit: "+err.Error())
		return
	}
	offset, err := intParam(q.Get("offset"), 0, 0, 1<<30)
	if err != nil {
		writeError(w, http.StatusBadRequest, "offset: "+err.Error())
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
		out = append(out, toRunJSON(rn))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out, "total": total})
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	rn, err := s.findRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toRunJSON(rn))
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	rn, err := s.stopRun(r.Context(), owner(r.Context()), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toRunJSON(rn))
}

func (s *Server) stopRun(ctx context.Context, who, rawID string) (store.Run, error) {
	rn, err := s.findRun(ctx, rawID)
	if err == nil && rn.Owner != who {
		err = &clientError{http.StatusForbidden, "only " + rn.Owner + ", who started this run, can cancel it"}
	}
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
