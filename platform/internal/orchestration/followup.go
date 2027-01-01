package orchestration

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/harness"
	"terrarium/internal/run"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
)

const (
	// maxPendingWait is how long a follow-up waits for the earlier run's snapshot: longer than that run
	// tries to make one.
	maxPendingWait  = snapshotTimeout + 5*time.Minute
	pendingInterval = 2 * time.Second

	maxEarlierRuns = 10

	transcriptCommand = "transcript"
	branchCommand     = "branch"
)

// source returns the run whose snapshot a follow-up continues from. That is the run before it, unless that
// one is a follow-up whose agent never started: then nothing was added to what it should have continued.
func (a *Activities) source(ctx context.Context, f run.FollowUp) (store.Run, error) {
	for {
		r, err := a.Store.GetRun(ctx, f.Of)
		if err != nil || agentStarted(r) || r.FollowUp == nil || r.FollowUp.StartClean {
			return r, err
		}
		f = *r.FollowUp
	}
}

func agentStarted(r store.Run) bool { return r.Output.Stdout > 0 }

// waitForSnapshot returns an error that is worth another attempt while the earlier run's snapshot is still
// being made. The follow-up stays queued meanwhile, so waiting takes none of its time.
func (a *Activities) waitForSnapshot(ctx context.Context, r store.Run) error {
	if r.Status != run.StatusQueued || r.FollowUp == nil || r.FollowUp.StartClean {
		return nil
	}
	from, err := a.source(ctx, *r.FollowUp)
	if err != nil {
		return err
	}
	if from.Snapshot.Status != store.SnapshotPending || time.Since(activity.GetInfo(ctx).ScheduledTime) > maxPendingWait {
		return nil
	}
	return temporal.NewApplicationErrorWithOptions("the earlier run's snapshot is not ready", "",
		temporal.ApplicationErrorOptions{NextRetryDelay: pendingInterval})
}

// inherit fills the new sandbox of a follow-up from the earlier run and records what that was.
func (a *Activities) inherit(ctx context.Context, c SandboxAPI, r store.Run) error {
	f := r.FollowUp
	if f.Inherited != "" { // by an earlier attempt
		return nil
	}
	var err error
	if f.Inherited, f.Reason, err = a.restore(ctx, c, r); err != nil {
		return err
	}
	message := fmt.Sprintf("continuing run %s ", f.Of)
	switch f.Inherited {
	case run.InheritedConversation:
		message += "with its conversation and workspace"
	case run.InheritedWorkspace:
		message += "with its workspace, without its conversation: " + f.Reason
	default:
		message += "in a clean workspace"
		if f.Reason != "" {
			message += ": " + f.Reason
		}
	}
	return a.Store.SetInherited(ctx, r.ID, f.Inherited, f.Reason, message)
}

func (a *Activities) restore(ctx context.Context, c SandboxAPI, r store.Run) (inherited, reason string, err error) {
	if r.FollowUp.StartClean {
		return run.InheritedResult, "", nil
	}
	from, err := a.source(ctx, *r.FollowUp)
	if err != nil {
		return "", "", err
	}
	if !agentStarted(from) {
		return run.InheritedResult, "the earlier run ended before its agent started", nil
	}
	err = a.RestoreSnapshot(ctx, from.ID, r.ID)
	// Other errors are worth another attempt: the storage may be unreachable only now.
	if unusable, ok := errors.AsType[*temporal.ApplicationError](err); ok && unusable.NonRetryable() {
		var empty bytes.Buffer
		if err := tar.NewWriter(&empty).Close(); err != nil {
			return "", "", err
		}
		// It may have been unpacked in part.
		return run.InheritedResult, brief(unusable.Message()), c.PutSnapshot(ctx, &empty)
	}
	if err != nil {
		return "", "", fmt.Errorf("the earlier run's snapshot cannot be restored now; try again later or start clean: %w", err)
	}
	session, err := a.session(ctx, from.ID)
	if err != nil {
		return "", "", err
	}
	if session == "" {
		return run.InheritedWorkspace, "the earlier run has no conversation", nil
	}
	exit, _, err := a.command(ctx, c, sandboxclient.CommandRequest{
		ID: transcriptCommand,
		Argv: []string{"sh", "-c", `find "$HOME/.claude/projects" "$HOME/.codex/sessions" -type f -name "*$1.jsonl" -size +0 | grep -q .`,
			"sh", session},
		Cwd: harness.Home,
	}, time.Minute)
	if err != nil {
		return "", "", err
	}
	if exit != 0 {
		return run.InheritedWorkspace, "the snapshot does not contain it", nil
	}
	return run.InheritedConversation, "", nil
}

// session returns the id of the conversation that a run's agent had, or "".
func (a *Activities) session(ctx context.Context, id uuid.UUID) (string, error) {
	events, err := a.Store.RunEvents(ctx, id, 0, store.EventHarness, 20)
	if err != nil {
		return "", err
	}
	for _, e := range events {
		var p harnessEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", err
		}
		if s := harness.Parse(p.Harness, p.Event).Session; s != "" {
			// The sandbox wrote it, and it becomes an argument of the next agent.
			if _, err := uuid.Parse(s); err != nil || len(s) != 36 {
				return "", nil
			}
			return s, nil
		}
	}
	return "", nil
}

// resumed returns the conversation that the run's agent goes on with, or "" for a new one.
func (a *Activities) resumed(ctx context.Context, r store.Run) (string, error) {
	if r.FollowUp == nil || r.FollowUp.Inherited != run.InheritedConversation {
		return "", nil
	}
	from, err := a.source(ctx, *r.FollowUp)
	if err != nil {
		return "", err
	}
	return a.session(ctx, from.ID)
}

type earlierRun struct {
	ID     uuid.UUID   `json:"id"`
	Status string      `json:"status"`
	Prompt string      `json:"prompt"`
	Error  string      `json:"error,omitempty"`
	Result *run.Result `json:"result,omitempty"`
}

// earlierRuns writes what the last runs before a follow-up were asked and what they answered.
func (a *Activities) earlierRuns(ctx context.Context, c SandboxAPI, f *run.FollowUp) error {
	var runs []earlierRun
	for f != nil && len(runs) < maxEarlierRuns {
		r, err := a.Store.GetRun(ctx, f.Of)
		if err != nil {
			return err
		}
		runs = append(runs, earlierRun{r.ID, r.Status, r.Prompt, r.Error, r.Result})
		f = r.FollowUp
	}
	slices.Reverse(runs)
	data, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		return err
	}
	return c.PutFile(ctx, harness.EarlierRunsPath, data, 0o644)
}

// checkOut switches a fresh clone to the earlier run's branch. That can be gone by now, which the agent and
// the user should know, but the run can go on without it.
func (a *Activities) checkOut(ctx context.Context, c SandboxAPI, id uuid.UUID, branch string) error {
	exit, stderr, err := a.command(ctx, c, sandboxclient.CommandRequest{
		ID: branchCommand,
		Argv: []string{"sh", "-euc", `git remote set-branches --add origin "$1"
			git fetch --depth 1 origin "$1"
			git switch "$1"`, "sh", branch},
		Cwd: harness.WorkDir,
	}, cloneTimeout)
	if err != nil {
		return err
	}
	if exit != 0 {
		return a.Store.AppendRunEvent(ctx, id, store.EventSystem, map[string]string{
			"message": fmt.Sprintf("the earlier run's branch %s could not be checked out: %s", branch, stderr)})
	}
	return nil
}
