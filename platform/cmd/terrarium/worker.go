package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"

	"terrarium/internal/config"
	"terrarium/internal/orchestration"
)

func runWorker(ctx context.Context) error {
	cfg, err := config.Load[config.Worker]()
	if err != nil {
		return err
	}
	c, err := client.DialContext(ctx, client.Options{
		HostPort: cfg.TemporalAddress,
		Logger:   log.NewStructuredLogger(slog.Default()),
	})
	if err != nil {
		return fmt.Errorf("temporal: %w", err)
	}
	defer c.Close()
	if err := orchestration.EnsureNamespace(ctx, c.WorkflowService()); err != nil {
		return err
	}

	errc := make(chan error, 2)
	w := worker.New(c, orchestration.TaskQueue, worker.Options{OnFatalError: func(err error) { errc <- err }})
	w.RegisterWorkflow(orchestration.Ping)
	if err := w.Start(); err != nil {
		return fmt.Errorf("start worker: %w", err)
	}
	defer w.Stop()
	if err := ping(ctx, c); err != nil {
		return fmt.Errorf("ping workflow: %w", err)
	}

	// Listening only after the ping keeps the container unhealthy until a workflow has run.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, r *http.Request) {
		if _, err := c.CheckHealth(r.Context(), nil); err != nil {
			http.Error(rw, "temporal unreachable", http.StatusServiceUnavailable)
		}
	})
	srv := &http.Server{Addr: cfg.Addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	defer srv.Close()
	go func() {
		slog.Info("worker ready", "taskQueue", orchestration.TaskQueue, "addr", srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

func ping(ctx context.Context, c client.Client) error {
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		TaskQueue:                orchestration.TaskQueue,
		WorkflowExecutionTimeout: time.Minute,
	}, orchestration.Ping, time.Duration(0))
	if err != nil {
		return err
	}
	return run.Get(ctx, nil)
}
