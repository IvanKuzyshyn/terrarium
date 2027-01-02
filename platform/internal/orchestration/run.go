package orchestration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"terrarium/internal/run"
)

const (
	heartbeatTimeout = 15 * time.Second
	// drainTimeout is how long a stopped agent's last output may take to be collected.
	drainTimeout = 30 * time.Second
	// snapshotTimeout is how long an ended run may keep its sandbox for the snapshot, retries included.
	snapshotTimeout = 10 * time.Minute
)

// Outcome is the status a run ends with and why.
type Outcome struct {
	Status string
	Reason string
}

func failed(reason string) Outcome { return Outcome{run.StatusFailed, reason} }

// RunWorkflow executes one run: it applies the config file of the repository, provisions a sandbox, runs its setup commands and the agent once, records the outcome,
// keeps a snapshot of the workspace and always removes the sandbox. Cancelling the workflow cancels the run.
func RunWorkflow(ctx workflow.Context, id uuid.UUID) error {
	// Recording the outcome and cleaning up must also happen after a cancellation, and are retried
	// until they succeed.
	always, _ := workflow.NewDisconnectedContext(ctx)
	always = workflow.WithActivityOptions(always, workflow.ActivityOptions{StartToCloseTimeout: 3 * time.Minute})

	var a *Activities
	var timeout time.Duration
	begin := workflow.WithActivityOptions(always, workflow.ActivityOptions{
		// A queued run that is next in line holds a place, so a lost worker or a database that was down must not
		// keep it waiting for long.
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy:         &temporal.RetryPolicy{MaximumInterval: 10 * time.Second},
	})
	if err := workflow.ExecuteActivity(begin, a.Begin, id).Get(always, &timeout); err != nil || timeout == 0 {
		return err
	}
	outcome := execute(ctx, always, id, timeout)
	// The outcome first: it revokes the sandbox's access to the gateway.
	err := workflow.ExecuteActivity(always, a.Finish, id, outcome).Get(always, nil)
	saved := workflow.ExecuteActivity(workflow.WithActivityOptions(always, workflow.ActivityOptions{
		ScheduleToCloseTimeout: snapshotTimeout,
		StartToCloseTimeout:    snapshotTimeout / 2,
		HeartbeatTimeout:       heartbeatTimeout,
		RetryPolicy:            &temporal.RetryPolicy{MaximumInterval: 30 * time.Second},
	}), a.SaveSnapshot, id).Get(always, nil)
	if saved != nil {
		err = errors.Join(err, workflow.ExecuteActivity(always, a.GiveUpSnapshot, id, message(saved)).Get(always, nil))
	}
	return errors.Join(err, workflow.ExecuteActivity(always, a.RemoveSandbox, id).Get(always, nil))
}

func execute(ctx, always workflow.Context, id uuid.UUID, timeout time.Duration) Outcome {
	var a *Activities
	// Workflows that were already past this point when the worker learned about config files keep their settings.
	if workflow.GetVersion(ctx, "repo-config", workflow.DefaultVersion, 1) == 1 {
		configure := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			StartToCloseTimeout: 30 * time.Second,
			// Over a minute for GitHub to come back. A lost worker uses up an attempt too.
			RetryPolicy: &temporal.RetryPolicy{MaximumInterval: 10 * time.Second, MaximumAttempts: 10},
		})
		err := workflow.ExecuteActivity(configure, a.Configure, id).Get(always, &timeout)
		if ctx.Err() != nil {
			return Outcome{run.StatusCancelled, "cancelled"}
		}
		if err != nil {
			return failed(message(err))
		}
	}

	// stop ends when the run is cancelled or its time is up.
	stop, stopNow := workflow.WithCancel(ctx)
	workflow.Go(ctx, func(ctx workflow.Context) {
		if workflow.Sleep(ctx, timeout) == nil {
			stopNow()
		}
	})
	stopped := func() Outcome {
		if ctx.Err() != nil {
			return Outcome{run.StatusCancelled, "cancelled"}
		}
		return failed(fmt.Sprintf("timed out after %s", timeout))
	}

	provision := workflow.WithActivityOptions(stop, workflow.ActivityOptions{
		StartToCloseTimeout: 15 * time.Minute,
		HeartbeatTimeout:    heartbeatTimeout,
		// Otherwise it could still create the sandbox after the cleanup.
		WaitForCancellation: true,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 3},
	})
	err := workflow.ExecuteActivity(provision, a.Provision, id).Get(always, nil)
	if stop.Err() != nil {
		return stopped()
	}
	if err != nil {
		return failed("provisioning failed: " + message(err))
	}

	// Workflows that were already past this point when the worker learned about setup commands have none.
	if workflow.GetVersion(ctx, "setup", workflow.DefaultVersion, 1) == 1 {
		setup := workflow.WithActivityOptions(stop, workflow.ActivityOptions{
			StartToCloseTimeout: timeout + time.Minute,
			HeartbeatTimeout:    heartbeatTimeout,
			// As for the agent below.
			RetryPolicy: &temporal.RetryPolicy{MaximumInterval: 10 * time.Second, MaximumAttempts: 30},
		})
		err := workflow.ExecuteActivity(setup, a.Setup, id).Get(always, nil)
		if stop.Err() != nil {
			return stopped()
		}
		if err != nil {
			return failed(message(err))
		}
	}

	// Not cancelled with the run: it has to collect what the agent prints until it exits.
	collect, abandon := workflow.WithCancel(workflow.WithActivityOptions(always, workflow.ActivityOptions{
		StartToCloseTimeout: timeout + 5*time.Minute,
		HeartbeatTimeout:    heartbeatTimeout,
		// A lost worker uses up an attempt too, so this only ends a run that fails persistently.
		RetryPolicy: &temporal.RetryPolicy{MaximumInterval: 10 * time.Second, MaximumAttempts: 30},
	}))
	agent := workflow.ExecuteActivity(collect, a.RunAgent, id)
	workflow.NewSelector(always).
		AddFuture(agent, func(workflow.Future) {}).
		AddReceive(stop.Done(), func(workflow.ReceiveChannel, bool) {}).
		Select(always)
	interrupted := !agent.IsReady()
	if interrupted {
		// If this fails, removing the sandbox still kills the agent.
		_ = workflow.ExecuteActivity(workflow.WithActivityOptions(always, workflow.ActivityOptions{
			StartToCloseTimeout: time.Minute,
			RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 3},
		}), a.StopAgent, id).Get(always, nil)
		_, _ = workflow.AwaitWithTimeout(always, drainTimeout, agent.IsReady)
		abandon()
	}
	var outcome Outcome
	err = agent.Get(always, &outcome)
	switch {
	case interrupted:
		// If the agent had already submitted a result, RunAgent has ended the run with it and Finish
		// changes nothing.
		return stopped()
	case err != nil:
		return failed("running the agent failed: " + message(err))
	}
	return outcome
}

// message drops what Temporal wraps around an activity's error.
func message(err error) string {
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		return app.Message()
	}
	return err.Error()
}

// Runs starts and cancels run workflows. A run's workflow id is the run id.
type Runs struct{ Client client.Client }

// Start starts a run's workflow. Starting it again changes nothing, even after it has ended.
func (r Runs) Start(ctx context.Context, id uuid.UUID) error {
	_, err := r.Client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                    id.String(),
		TaskQueue:             TaskQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, RunWorkflow, id)
	return err
}

// Cancel asks a run's workflow to stop the agent. A missing or finished workflow is not an error.
func (r Runs) Cancel(ctx context.Context, id uuid.UUID) error {
	return ignoreNotFound(r.Client.CancelWorkflow(ctx, id.String(), ""))
}

// Open reports whether a run's workflow is still executing.
func (r Runs) Open(ctx context.Context, id uuid.UUID) (bool, error) {
	d, err := r.Client.DescribeWorkflowExecution(ctx, id.String(), "")
	if err != nil {
		return false, ignoreNotFound(err)
	}
	return d.GetWorkflowExecutionInfo().GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, nil
}

func ignoreNotFound(err error) error {
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return err
}
