package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"

	"terrarium/internal/bucket"
	"terrarium/internal/catalog"
	"terrarium/internal/config"
	"terrarium/internal/harness"
	"terrarium/internal/orchestration"
	"terrarium/internal/sandbox"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
	"terrarium/internal/trigger"
	"terrarium/internal/trigger/schedule"
)

func runWorker(ctx context.Context) error {
	cfg, err := config.Load[config.Worker]()
	if err != nil {
		return err
	}
	if cfg.MaxRuns < 1 {
		return errors.New("TERRARIUM_MAX_RUNS must be at least 1")
	}
	runtime, err := sandbox.ParseRuntime(cfg.SandboxRuntime)
	if err != nil {
		return err
	}
	key, err := readSessionKey(cfg.SessionKeyFile)
	if err != nil {
		return err
	}
	cat, err := catalog.Load(cfg.ConfigDirs...)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	sandboxes := sandbox.NewDocker(cfg.DockerSocket, cfg.SandboxNetwork, cfg.Instance, runtime, cfg.SandboxHosts)
	if err := sandboxes.CheckNetwork(ctx); err != nil {
		return err
	}
	if err := sandboxes.CheckRuntime(ctx); err != nil {
		return err
	}

	// Nothing checks here that the service works: runs do not depend on it.
	snapshots, err := bucket.Open(ctx, cfg.SnapshotBucket, cfg.SnapshotRegion, cfg.SnapshotEndpoint, cfg.StorageKeyFile, cfg.SnapshotCredentialsFile)
	if err != nil {
		return fmt.Errorf("snapshot bucket: %w", err)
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
	w := worker.New(c, orchestration.TaskQueue, worker.Options{
		OnFatalError: func(err error) { errc <- err },
		// Activities learn about a cancellation from heartbeats, which are otherwise held back for most
		// of the heartbeat timeout.
		MaxHeartbeatThrottleInterval: 2 * time.Second,
	})
	w.RegisterWorkflow(orchestration.Ping)
	w.RegisterWorkflow(orchestration.RunWorkflow)
	w.RegisterActivity(&orchestration.Activities{
		Store:     st,
		Catalog:   cat,
		Sandboxes: sandboxes,
		Snapshots: snapshots,
		NewClient: func(endpoint, token string) orchestration.SandboxAPI {
			return sandboxclient.New(endpoint, token, nil)
		},
		Gateway:      harness.Gateway{URL: cfg.GatewayURL, ProxyHost: cfg.GatewayProxy, GitName: cfg.GitUserName, GitEmail: cfg.GitUserEmail},
		SessionKey:   key,
		PollInterval: 500 * time.Millisecond,
		StopGrace:    10 * time.Second,
		// Each may take up snapshot.MaxBytes.
		SnapshotSlots: make(chan struct{}, 2),
		Limits:        store.Limits{MaxRuns: cfg.MaxRuns, DailyUSD: float64(cfg.UserDailyLimit)},
	})
	ticks := &trigger.Receiver{Store: st, Catalog: cat, Repos: cfg.GitHubRepos, Start: orchestration.Runs{Client: c}.Start, Log: slog.Default()}
	w.RegisterWorkflow(schedule.Tick)
	w.RegisterActivity(&schedule.Ticks{Receiver: ticks})
	// `mise run up` shows these to the operator.
	for name := range cat.Schedules() {
		if problem := ticks.RepoProblem(name); problem != "" {
			slog.Warn(problem)
		}
	}
	if err := w.Start(); err != nil {
		return fmt.Errorf("start worker: %w", err)
	}
	defer w.Stop()
	if err := ping(ctx, c); err != nil {
		return fmt.Errorf("ping workflow: %w", err)
	}
	if err := schedule.Sync(ctx, c.ScheduleClient(), cfg.Instance, cat.Schedules(), slog.Default()); err != nil {
		return err
	}

	reconciler := &orchestration.Reconciler{Store: st, Sandboxes: sandboxes, Snapshots: snapshots, Runs: orchestration.Runs{Client: c}, Log: slog.Default()}
	go orchestration.Loop(ctx, 30*time.Second, reconciler.Reconcile)
	go orchestration.Loop(ctx, time.Hour, reconciler.SweepSnapshots)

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
		slog.Info("worker ready", "taskQueue", orchestration.TaskQueue, "addr", srv.Addr, "sandboxRuntime", cfg.SandboxRuntime,
			"maxRuns", cfg.MaxRuns, "userDailyLimitUSD", cfg.UserDailyLimit)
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

func readSessionKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	key := []byte(strings.TrimSpace(string(b)))
	if len(key) < 32 {
		return nil, errors.New("session key must be at least 32 bytes")
	}
	return key, nil
}
