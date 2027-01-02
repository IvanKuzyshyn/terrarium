package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/catalog"
	"terrarium/internal/credentials"
	"terrarium/internal/harness"
	"terrarium/internal/pullrequest"
	"terrarium/internal/run"
	"terrarium/internal/sandbox"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
)

const (
	cloneTimeout       = 10 * time.Minute
	maxChunk           = 1 << 20
	maxStderrLineBytes = 4096
	// queueInterval is how often a queued run checks whether it may start.
	queueInterval = 2 * time.Second

	// Commands are started at most once per id in a sandbox.
	cloneCommand = "clone"
	agentCommand = "agent"
)

// SandboxAPI is the subset of the sandboxd client the activities use.
type SandboxAPI interface {
	Health(ctx context.Context) error
	PutFile(ctx context.Context, path string, data []byte, mode fs.FileMode) error
	GetFile(ctx context.Context, path string, limit int64) ([]byte, error)
	StartCommand(ctx context.Context, req sandboxclient.CommandRequest) (sandboxclient.Command, error)
	Command(ctx context.Context, id string) (sandboxclient.Command, error)
	Logs(ctx context.Context, id, stream string, offset int64) ([]byte, int64, string, error)
	Signal(ctx context.Context, id, signal string) error
	GetSnapshot(ctx context.Context) (io.ReadCloser, error)
	PutSnapshot(ctx context.Context, archive io.Reader) error
}

// Activities are the steps of RunWorkflow. Each can be repeated, also after an attempt that took
// effect but was lost.
type Activities struct {
	Store      *store.Store
	Catalog    *catalog.Catalog // for what the config files of repositories choose
	Sandboxes  sandbox.Provider
	Snapshots  Bucket
	NewClient  func(endpoint, token string) SandboxAPI
	Gateway    harness.Gateway
	SessionKey []byte

	// PollInterval is how often sandboxd is asked for news when there is no new output.
	PollInterval time.Duration
	// StopGrace is how long a TERM'd agent gets before KILL.
	StopGrace time.Duration
	// SnapshotSlots limits, by its capacity, how many snapshots take up temporary disk space at once.
	SnapshotSlots chan struct{}
	Limits        store.Limits
}

func (a *Activities) client(sb sandbox.Sandbox) SandboxAPI {
	return a.NewClient(sb.Endpoint, credentials.SandboxToken(a.SessionKey, sb.RunID.String()))
}

// Begin marks the run as running and returns how long it may take, or 0 if it has already ended. While the run
// has to stay queued, Begin returns an error that is worth another attempt, so waiting takes none of its time.
func (a *Activities) Begin(ctx context.Context, id uuid.UUID) (time.Duration, error) {
	secret := credentials.GatewaySecret(a.SessionKey, id.String())
	waits, err := a.Store.StartRun(ctx, id, credentials.Hash(secret), a.Limits)
	if err != nil {
		return 0, err
	}
	if waits {
		return 0, temporal.NewApplicationErrorWithOptions("the run has to wait", "",
			temporal.ApplicationErrorOptions{NextRetryDelay: queueInterval})
	}
	// A retry after a committed attempt changes nothing either, so the status decides.
	r, err := a.Store.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return 0, temporal.NewNonRetryableApplicationError("run not found", "", err)
	}
	if err != nil || r.Status != run.StatusRunning {
		return 0, err
	}
	return time.Duration(r.Spec.Limits.TTLSeconds) * time.Second, nil
}

// Provision creates the sandbox, waits for sandboxd, writes the harness config and clones the repo. For a
// follow-up it first restores what the earlier run left, which replaces the clone if it succeeds.
func (a *Activities) Provision(ctx context.Context, id uuid.UUID) error {
	defer heartbeat(ctx)()
	r, err := a.Store.GetRun(ctx, id)
	if err != nil {
		return err
	}
	sb, err := a.Sandboxes.Create(ctx, sandbox.CreateRequest{
		RunID:        id,
		Image:        r.Spec.Image,
		Env:          harness.ContainerEnv(id.String(), r.Spec, a.Gateway, credentials.GatewaySecret(a.SessionKey, id.String())),
		Resources:    r.Spec.Resources,
		SandboxToken: credentials.SandboxToken(a.SessionKey, id.String()),
	})
	if err != nil {
		return err
	}
	// Not the configured runtime: an earlier attempt may have created the sandbox under another one.
	if err := a.Store.SetRunRuntime(ctx, id, sb.Runtime); err != nil {
		return err
	}
	c := a.client(sb)
	if err := a.waitHealthy(ctx, c, time.Minute); err != nil {
		return err
	}
	if r.FollowUp != nil {
		if err := a.inherit(ctx, c, r); err != nil {
			return err
		}
		if err := a.earlierRuns(ctx, c, r.FollowUp); err != nil {
			return err
		}
	}
	event, err := a.Store.Event(ctx, id)
	if err != nil {
		return err
	}
	for _, f := range harness.SetupFiles(id.String(), r.Spec, a.Gateway, r.FollowUp, event) {
		if err := c.PutFile(ctx, f.Path, f.Data, fs.FileMode(f.Mode)); err != nil {
			return fmt.Errorf("write %s: %w", f.Path, err)
		}
	}
	if r.Spec.Repo == "" || (r.FollowUp != nil && r.FollowUp.Inherited != run.InheritedResult) {
		return nil
	}
	if err := a.Store.AppendRunEvent(ctx, id, store.EventSystem, map[string]string{"message": "cloning " + r.Spec.Repo}); err != nil {
		return err
	}
	if err := a.clone(ctx, c, r.Spec.Repo); err != nil || r.FollowUp == nil || r.FollowUp.Branch == "" {
		return err
	}
	return a.checkOut(ctx, c, id, r.FollowUp.Branch)
}

func (a *Activities) waitHealthy(ctx context.Context, c SandboxAPI, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		err := c.Health(ctx)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("sandboxd not healthy after %s: %w", timeout, err)
		}
		if err := a.wait(ctx); err != nil {
			return err
		}
	}
}

func (a *Activities) clone(ctx context.Context, c SandboxAPI, repo string) error {
	code, stderr, err := a.command(ctx, c, sandboxclient.CommandRequest{
		ID: cloneCommand,
		// All commits, but of the files only the current versions: all versions of a large repository would take
		// minutes and exceed the limits of a snapshot. git downloads others when a command needs them.
		Argv: []string{"git", "clone", "--filter=blob:none", "https://github.com/" + repo + ".git", harness.WorkDir},
		Cwd:  harness.Home,
	}, cloneTimeout)
	if err == nil && code != 0 {
		err = temporal.NewNonRetryableApplicationError(fmt.Sprintf("git clone exited %d: %s", code, stderr), "", nil)
	}
	return err
}

// command runs a command to its end and returns its exit code and, if that is not 0, its last error line.
func (a *Activities) command(ctx context.Context, c SandboxAPI, req sandboxclient.CommandRequest, timeout time.Duration) (code int, stderr string, err error) {
	cmd, err := c.StartCommand(ctx, req)
	deadline := time.Now().Add(timeout)
	for ; err == nil && cmd.State != sandboxclient.StateExited; cmd, err = c.Command(ctx, req.ID) {
		if time.Now().After(deadline) {
			return 0, "", temporal.NewNonRetryableApplicationError(fmt.Sprintf("%s timed out after %s", req.ID, timeout), "", nil)
		}
		if err := a.wait(ctx); err != nil {
			return 0, "", err
		}
	}
	if err != nil {
		return 0, "", err
	}
	if code = exitCode(cmd); code != 0 {
		out, _, _, _ := c.Logs(ctx, req.ID, "stderr", 0)
		stderr = lastLine(out)
	}
	return code, stderr, nil
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return lines[len(lines)-1]
}

var (
	errNoResult      = errors.New("agent submitted no result")
	errInvalidResult = errors.New("agent submitted an invalid result")
)

// RunAgent starts the agent, or attaches to it if an earlier attempt did, stores its output as run
// events until it exits, and returns the outcome. If the agent submitted a result, RunAgent also ends the
// run with it: how the agent exited, or that it was being stopped, no longer matters then.
func (a *Activities) RunAgent(ctx context.Context, id uuid.UUID) (Outcome, error) {
	defer heartbeat(ctx)()
	r, err := a.Store.GetRun(ctx, id)
	if err != nil {
		return Outcome{}, err
	}
	if run.Terminal(r.Status) { // an earlier attempt ended the run, but its answer was lost
		return Outcome{r.Status, r.Error}, nil
	}
	exit, err := a.collect(ctx, r)
	var res run.Result
	if err == nil {
		res, err = a.submitted(ctx, r)
	}
	switch {
	case errors.Is(err, errNoResult):
		return a.outcomeWithoutResult(ctx, id, exit)
	case errors.Is(err, errInvalidResult):
		return failed(err.Error()), nil
	case err != nil:
		if a.lost(ctx, id) {
			return failed(sandboxLost), nil
		}
		return Outcome{}, err
	}
	o := Outcome{res.Status, "agent submitted its result"}
	if res.Status == run.StatusFailed {
		o.Reason = "agent reported failure: " + res.Summary
	}
	_, err = a.Store.FinishRun(ctx, id, res, o.Reason)
	return o, err
}

const sandboxLost = "sandbox lost"

func (a *Activities) lost(ctx context.Context, id uuid.UUID) bool {
	sb, err := a.Sandboxes.Get(ctx, id)
	return errors.Is(err, sandbox.ErrNotFound) || (err == nil && !sb.Running)
}

// submitted reads the result that submit-result left in the sandbox and checks its pull request. The
// agent can write that file without the command, so it can hold anything.
func (a *Activities) submitted(ctx context.Context, r store.Run) (run.Result, error) {
	sb, err := a.Sandboxes.Get(ctx, r.ID)
	if err != nil {
		return run.Result{}, err
	}
	data, err := a.client(sb).GetFile(ctx, run.ResultPath, run.MaxResultBytes)
	switch {
	case errors.Is(err, sandboxclient.ErrNotFound):
		return run.Result{}, errNoResult
	case errors.Is(err, sandboxclient.ErrUnreadable):
		return run.Result{}, fmt.Errorf("%w: %w", errInvalidResult, err)
	case err != nil:
		return run.Result{}, err
	}
	res, err := run.ParseResult(data, r.Spec.Repo != "")
	if err != nil {
		return run.Result{}, fmt.Errorf("%w: %w", errInvalidResult, err)
	}
	if res.PullRequest != nil {
		github := harness.GitHubURL(a.Gateway, credentials.GatewaySecret(a.SessionKey, r.ID.String()))
		checked, err := pullrequest.Check(ctx, github, res.PullRequest.Number)
		switch {
		case errors.Is(err, pullrequest.ErrUnavailable):
			return run.Result{}, err // another attempt asks again
		case err != nil:
			return run.Result{}, fmt.Errorf("%w: %w", errInvalidResult, err)
		}
		res.PullRequest.CheckedCommit, res.PullRequest.CheckedBranch = checked.Commit, checked.Branch
	}
	return res, nil
}

func (a *Activities) collect(ctx context.Context, r store.Run) (exit int, err error) {
	sb, err := a.Sandboxes.Get(ctx, r.ID)
	if err != nil {
		return 0, err
	}
	c := a.client(sb)
	session, err := a.resumed(ctx, r)
	if err != nil {
		return 0, err
	}
	stopped := false
	return a.follow(ctx, c, sandboxclient.CommandRequest{
		ID:   agentCommand,
		Argv: harness.Argv(r.Spec, r.Prompt, session),
		Cwd:  harness.WorkDir,
	}, r.Output, func(at, next store.Offsets, stdout, stderr []byte) error {
		return a.Store.AppendRunOutput(ctx, r.ID, at, next, outputEvents(r.Spec.Harness, stdout, stderr))
	}, func() error {
		// The gateway already refuses inference once a limit is reached, but agents retry for minutes.
		if stopped {
			return nil
		}
		cur, err := a.Store.GetRun(ctx, r.ID)
		if err != nil || spent(cur) == "" {
			return err
		}
		stopped = true
		return a.stop(ctx, c)
	})
}

// follow starts a command, or attaches to it if an earlier attempt did, and passes on its output from `at`
// until it exits. idle is called when there is no new output.
func (a *Activities) follow(ctx context.Context, c SandboxAPI, req sandboxclient.CommandRequest, at store.Offsets,
	save func(at, next store.Offsets, stdout, stderr []byte) error, idle func() error) (exit int, err error) {
	// sandboxd returns the existing command for a known id, so retries never start a second process.
	if _, err := c.StartCommand(ctx, req); err != nil {
		return 0, err
	}
	for {
		stdout, outDone, err := readLines(ctx, c, req.ID, "stdout", at.Stdout)
		if err != nil {
			return 0, err
		}
		stderr, errDone, err := readLines(ctx, c, req.ID, "stderr", at.Stderr)
		if err != nil {
			return 0, err
		}
		if outDone && errDone {
			cmd, err := c.Command(ctx, req.ID)
			return exitCode(cmd), err
		}
		next := store.Offsets{Stdout: at.Stdout + int64(len(stdout)), Stderr: at.Stderr + int64(len(stderr))}
		if next != at {
			if err := save(at, next, stdout, stderr); err != nil {
				return 0, err
			}
			at = next
			continue
		}
		if err := idle(); err != nil {
			return 0, err
		}
		if err := a.wait(ctx); err != nil {
			return 0, err
		}
	}
}

// readLines returns the complete lines after offset. done means that the command has exited and
// everything it wrote has been read.
func readLines(ctx context.Context, c SandboxAPI, command, stream string, offset int64) (data []byte, done bool, err error) {
	data, _, state, err := c.Logs(ctx, command, stream, offset)
	if err != nil {
		return nil, false, err
	}
	exited := state == sandboxclient.StateExited
	// Only an empty read after the exit proves that the stream is complete (docs/contracts/sandboxd.md).
	if exited && len(data) == 0 {
		return nil, true, nil
	}
	// The unfinished last line is left for the next read, unless it can no longer grow: at the end of
	// the output, or when it fills a whole chunk.
	end := bytes.LastIndexByte(data, '\n') + 1
	if (exited && len(data) < maxChunk) || (end == 0 && len(data) >= maxChunk) {
		end = len(data)
	}
	return data[:end], false, nil
}

// outputEvents treats JSON as an event of the harness, unless harnessName is empty.
func outputEvents(harnessName string, stdout, stderr []byte) []store.NewEvent {
	var events []store.NewEvent
	for line := range bytes.Lines(stdout) {
		switch trimmed := bytes.TrimSpace(line); {
		case len(trimmed) == 0:
		case harnessName != "" && trimmed[0] == '{' && json.Valid(trimmed):
			events = append(events, store.NewEvent{Kind: store.EventHarness, Payload: harnessEvent{harnessName, trimmed}})
		default:
			message := string(bytes.TrimRight(line, "\r\n"))
			events = append(events, store.NewEvent{Kind: store.EventSystem, Payload: map[string]string{"message": message}})
		}
	}
	for line := range bytes.Lines(stderr) {
		if line = bytes.TrimRight(line, "\r\n"); len(bytes.TrimSpace(line)) > 0 {
			line = line[:min(len(line), maxStderrLineBytes)]
			events = append(events, store.NewEvent{Kind: store.EventStderr, Payload: map[string]string{"line": string(line)}})
		}
	}
	return events
}

type harnessEvent struct {
	Harness string          `json:"harness"`
	Event   json.RawMessage `json:"event"`
}

// Updates reads what the agent reported from the run's stored events, newest first, because the last
// message and the last result are the ones that count. It ends after an error.
func Updates(ctx context.Context, st *store.Store, id uuid.UUID) iter.Seq2[harness.Update, error] {
	return func(yield func(harness.Update, error) bool) {
		for before := int64(math.MaxInt64); ; {
			events, err := st.LatestRunEvents(ctx, id, before, store.EventHarness, 20)
			if err != nil {
				yield(harness.Update{}, err)
				return
			}
			if len(events) == 0 {
				return
			}
			for _, e := range events {
				before = e.ID
				var p harnessEvent
				if err := json.Unmarshal(e.Payload, &p); err != nil {
					yield(harness.Update{}, err)
					return
				}
				if !yield(harness.Parse(p.Harness, p.Event), nil) {
					return
				}
			}
		}
	}
}

// outcomeWithoutResult says why the agent submitted nothing. It reads the stored events, not what this
// attempt collected: the decisive ones may have been collected by a worker that died.
func (a *Activities) outcomeWithoutResult(ctx context.Context, id uuid.UUID, exit int) (Outcome, error) {
	r, err := a.Store.GetRun(ctx, id)
	if err != nil {
		return Outcome{}, err
	}
	var final harness.Update
	for u, err := range Updates(ctx, a.Store, id) {
		if err != nil {
			return Outcome{}, err
		}
		if u.Final {
			final = u
			break
		}
	}
	switch {
	case spent(r) != "":
		return failed(spent(r)), nil
	case final.Failed && strings.HasPrefix(final.Error, "error_max_turns"):
		return failed("max agent steps reached"), nil
	case final.Failed:
		return failed("agent failed: " + final.Error), nil
	}
	return failed(fmt.Sprintf("agent exited %d without submitting a result", exit)), nil
}

func spent(r store.Run) string { return r.Spec.Limits.Spent(r.TokensUsed, r.CostUSD) }

// StopAgent ends the agent's processes: TERM first, KILL after the grace period.
func (a *Activities) StopAgent(ctx context.Context, id uuid.UUID) error {
	sb, err := a.Sandboxes.Get(ctx, id)
	if err != nil {
		return err
	}
	return a.stop(ctx, a.client(sb))
}

func (a *Activities) stop(ctx context.Context, c SandboxAPI) error {
	if err := ignoreExited(c.Signal(ctx, agentCommand, "TERM")); err != nil {
		return err
	}
	for deadline := time.Now().Add(a.StopGrace); time.Now().Before(deadline); {
		if cmd, err := c.Command(ctx, agentCommand); err != nil || cmd.State == sandboxclient.StateExited {
			return err
		}
		if err := a.wait(ctx); err != nil {
			return err
		}
	}
	return ignoreExited(c.Signal(ctx, agentCommand, "KILL"))
}

func ignoreExited(err error) error {
	if errors.Is(err, sandboxclient.ErrExited) {
		return nil
	}
	return err
}

// Finish records the outcome. If the run has already ended, by an earlier attempt or another
// writer, it stays as it is.
func (a *Activities) Finish(ctx context.Context, id uuid.UUID, o Outcome) error {
	_, err := a.Store.TransitionRun(ctx, id, o.Status, o.Reason)
	return err
}

// RemoveSandbox finds the sandbox by name, so it also removes one whose creation was never confirmed.
func (a *Activities) RemoveSandbox(ctx context.Context, id uuid.UUID) error {
	return a.Sandboxes.Delete(ctx, id)
}

func (a *Activities) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(a.PollInterval):
		return nil
	}
}

func exitCode(cmd sandboxclient.Command) int {
	if cmd.ExitCode == nil {
		return -1
	}
	return *cmd.ExitCode
}

// heartbeat tells Temporal that the worker is alive until the returned function is called, so that
// another attempt starts soon after a crash. It is also how a running activity learns that it was
// cancelled.
func heartbeat(ctx context.Context) (stop func()) {
	ctx, stop = context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return stop
}
