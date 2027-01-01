// Package orchestration holds the Temporal workflows and what the worker needs to run them.
package orchestration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/types/known/durationpb"
)

// TaskQueue is shared by everything that starts Terrarium workflows and the worker that runs them.
const TaskQueue = "terrarium"

// historyRetention is how long Temporal keeps closed workflows, for debugging only.
const historyRetention = 72 * time.Hour

// Ping exists so the worker can prove at startup that it executes workflows, not just that it
// reaches Temporal. A non-zero wait keeps it open, to check that open workflows survive a restart.
func Ping(ctx workflow.Context, wait time.Duration) (string, error) {
	if err := workflow.Sleep(ctx, wait); err != nil {
		return "", err
	}
	return "pong", nil
}

// EnsureNamespace creates the default namespace, which the server image does not do by itself.
func EnsureNamespace(ctx context.Context, svc workflowservice.WorkflowServiceClient) error {
	_, err := svc.RegisterNamespace(ctx, &workflowservice.RegisterNamespaceRequest{
		Namespace:                        client.DefaultNamespace,
		WorkflowExecutionRetentionPeriod: durationpb.New(historyRetention),
	})
	var exists *serviceerror.NamespaceAlreadyExists
	if err != nil && !errors.As(err, &exists) {
		return fmt.Errorf("register namespace: %w", err)
	}
	return nil
}
