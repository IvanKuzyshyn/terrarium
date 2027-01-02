package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/log"
	"golang.org/x/sync/errgroup"

	"terrarium/internal/api"
	"terrarium/internal/auth"
	"terrarium/internal/authz"
	"terrarium/internal/bucket"
	"terrarium/internal/catalog"
	"terrarium/internal/config"
	"terrarium/internal/orchestration"
	"terrarium/internal/store"
)

func runServer(ctx context.Context) error {
	cfg, err := config.Load[config.Server]()
	if err != nil {
		return err
	}
	_, sandboxNet, err := net.ParseCIDR(cfg.SandboxSubnet)
	if err != nil {
		return fmt.Errorf("TERRARIUM_SANDBOX_SUBNET: %w", err)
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
	passwords, err := auth.NewPassword(st)
	if err != nil {
		return err
	}
	// As in the worker, nothing checks here that the service works.
	snapshots, err := bucket.Open(ctx, cfg.SnapshotBucket, cfg.SnapshotRegion, cfg.SnapshotEndpoint, cfg.StorageKeyFile, cfg.SnapshotCredentialsFile)
	if err != nil {
		return fmt.Errorf("snapshot bucket: %w", err)
	}
	// Lazy: runs are accepted while Temporal is down, and the worker starts them later.
	tc, err := client.NewLazyClient(client.Options{
		HostPort: cfg.TemporalAddress,
		Logger:   log.NewStructuredLogger(slog.Default()),
	})
	if err != nil {
		return fmt.Errorf("temporal: %w", err)
	}
	defer tc.Close()

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: (&api.Server{
			Store: st, Catalog: cat, Workflows: orchestration.Runs{Client: tc},
			Providers: map[string]auth.Provider{"password": passwords}, Passwords: passwords, AuthRecheck: 10 * time.Second,
			Policy: authz.OwnerOrAdmin{}, Snapshots: snapshots,
			LoginHosts: cfg.LoginAllowedHosts, Log: slog.Default(), EventPoll: 500 * time.Millisecond,
			DenyNet: sandboxNet, Repos: cfg.GitHubRepos, DailyLimitUSD: float64(cfg.UserDailyLimit),
		}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	g, gctx := errgroup.WithContext(ctx)
	// Request contexts derive from gctx so open SSE streams end when the server shuts down.
	srv.BaseContext = func(net.Listener) context.Context { return gctx }
	g.Go(func() error {
		slog.Info("api listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	g.Go(func() error {
		<-gctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	})
	return g.Wait()
}
