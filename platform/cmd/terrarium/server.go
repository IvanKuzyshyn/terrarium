package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/log"
	"golang.org/x/sync/errgroup"

	"terrarium/internal/api"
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
	key, err := readSessionKey(cfg.SessionKeyFile)
	if err != nil {
		return err
	}
	cat, err := catalog.Load(cfg.PresetsFile)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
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
			Store: st, Catalog: cat, SessionKey: key, Workflows: orchestration.Runs{Client: tc},
			LoginHosts: cfg.LoginAllowedHosts, Log: slog.Default(), EventPoll: 500 * time.Millisecond,
			DenyNet: sandboxNet, Repos: cfg.GitHubRepos,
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
