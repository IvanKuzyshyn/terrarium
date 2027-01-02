package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"terrarium/internal/config"
	"terrarium/internal/gateway"
	"terrarium/internal/pricing"
	"terrarium/internal/store"
)

func runGateway(ctx context.Context) error {
	cfg, err := config.Load[config.Gateway]()
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	prices, err := pricing.Load(cfg.PricingFile)
	if err != nil {
		// A wrong price would silently loosen every run's cost limit.
		return err
	}
	gw := &gateway.Gateway{
		Store:            st,
		Pricing:          prices,
		AnthropicKeyFile: cfg.AnthropicKeyFile,
		OpenAIKeyFile:    cfg.OpenAIKeyFile,
		GitHubTokenFile:  cfg.GitHubTokenFile,
		GitHubRepos:      cfg.GitHubRepos,
	}
	if gw.GitHubApp, err = githubApp(cfg); err != nil {
		return fmt.Errorf("GitHub App: %w", err)
	}
	if gw.GitHubApp != nil {
		go gw.ServeMentions(ctx, st)
	}
	servers := []*http.Server{
		{Addr: cfg.Addr, Handler: gw.Handler(), ReadHeaderTimeout: 10 * time.Second},
		{Addr: cfg.ProxyAddr, Handler: gw.ProxyHandler(), ReadHeaderTimeout: 10 * time.Second},
	}
	errc := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			slog.Info("gateway listening", "addr", srv.Addr)
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, srv := range servers {
		// Shutdown does not track hijacked CONNECT tunnels; they end with the process.
		if serr := srv.Shutdown(shutdownCtx); serr != nil {
			srv.Close()
		}
	}
	return err
}

// githubApp returns nil if none is set up.
func githubApp(cfg config.Gateway) (*gateway.GitHubApp, error) {
	key, err := os.ReadFile(cfg.GitHubAppKeyFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(bytes.TrimSpace(key)) == 0 {
		if cfg.GitHubAppClientID != "" {
			return nil, errors.New("there is a client ID, but no private key")
		}
		return nil, nil
	}
	return gateway.ParseGitHubApp(cfg.GitHubAppClientID, key)
}
