package orchestration

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/harness"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
)

// Setup runs the sandbox's setup commands one after the other and stores their output as run events. Another
// attempt goes on where the last one stopped, and attaches to a command that is still running.
func (a *Activities) Setup(ctx context.Context, id uuid.UUID) error {
	defer heartbeat(ctx)()
	r, err := a.Store.GetRun(ctx, id)
	if err != nil || len(r.Spec.Setup) == 0 {
		return err
	}
	err = a.setUp(ctx, r)
	if err != nil && a.lost(ctx, id) {
		return temporal.NewNonRetryableApplicationError(sandboxLost, "", err)
	}
	return err
}

func (a *Activities) setUp(ctx context.Context, r store.Run) error {
	sb, err := a.Sandboxes.Get(ctx, r.ID)
	if err != nil {
		return err
	}
	c, total := a.client(sb), len(r.Spec.Setup)
	// The commands before the one that was started last have succeeded.
	for n := max(r.Setup.Command, 1); n <= total; n++ {
		command := r.Spec.Setup[n-1]
		if r.Setup.Command < n {
			started := store.SetupProgress{Command: n}
			if err := a.Store.AppendSetupOutput(ctx, r.ID, r.Setup, started, []store.NewEvent{{Kind: store.EventSystem,
				Payload: map[string]string{"message": fmt.Sprintf("setup command %d of %d: %s", n, total, command)}}}); err != nil {
				return err
			}
			r.Setup = started
		}
		name := fmt.Sprintf("setup-%d", n)
		exit, err := a.follow(ctx, c, sandboxclient.CommandRequest{
			ID: name,
			// A command can have several lines, and none of them may fail unnoticed.
			Argv: []string{"bash", "-e", "-o", "pipefail", "-c", command},
			Cwd:  harness.WorkDir,
		}, r.Setup.Offsets, func(at, next store.Offsets, stdout, stderr []byte) error {
			to := store.SetupProgress{Command: n, Offsets: next}
			// No harness: a command that prints JSON must not pass for the agent.
			err := a.Store.AppendSetupOutput(ctx, r.ID, store.SetupProgress{Command: n, Offsets: at}, to, outputEvents("", stdout, stderr))
			if err == nil {
				r.Setup = to
			}
			return err
		}, func() error { return nil })
		if err != nil {
			return fmt.Errorf("setup command %d of %d: %w", n, total, err)
		}
		if exit != 0 {
			reason := fmt.Sprintf("setup command %d of %d exited %d", n, total, exit)
			if out, _, _, err := c.Logs(ctx, name, "stderr", max(0, r.Setup.Stderr-maxStderrLineBytes)); err == nil && lastLine(out) != "" {
				reason += ": " + lastLine(out)
			}
			return temporal.NewNonRetryableApplicationError(reason, "", nil)
		}
	}
	return nil
}
