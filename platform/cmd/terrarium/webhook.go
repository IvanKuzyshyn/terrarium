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

	"terrarium/internal/catalog"
	"terrarium/internal/config"
	"terrarium/internal/orchestration"
	"terrarium/internal/store"
	"terrarium/internal/trigger"
	"terrarium/internal/trigger/github"
	"terrarium/internal/trigger/listener"
	"terrarium/internal/trigger/webhook"
)

func runWebhook(ctx context.Context) error {
	cfg, err := config.Load[config.Webhook]()
	if err != nil {
		return err
	}
	cat, err := catalog.Load(cfg.ConfigDirs...)
	if err != nil {
		return err
	}
	var st *store.Store
	receiver := &trigger.Receiver{
		Catalog: cat, Repos: cfg.GitHubRepos, Log: slog.Default(),
		Sources: map[string]trigger.Source{
			"webhook": webhook.Source{},
			catalog.GitHubSource: github.Source{CanWrite: func(ctx context.Context, repo, login string, id int64) (bool, error) {
				return st.CanWrite(ctx, repo, login, id)
			}},
		},
	}
	if len(receiver.Triggers()) == 0 {
		slog.Info("no trigger uses webhooks, so there is nothing to listen for")
		return nil
	}
	file, err := os.ReadFile(cfg.TriggerSecretsFile)
	if err != nil {
		return fmt.Errorf("trigger secrets: %w", err)
	}
	receiver.Secrets = triggerSecrets(string(file))
	// `mise run up` shows these to the operator.
	for _, problem := range receiver.Problems() {
		slog.Warn(problem)
	}
	st, err = store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	receiver.Store = st
	// Lazy: events are accepted while Temporal is down, and the worker starts their runs later.
	tc, err := client.NewLazyClient(client.Options{
		HostPort: cfg.TemporalAddress,
		Logger:   log.NewStructuredLogger(slog.Default()),
	})
	if err != nil {
		return fmt.Errorf("temporal: %w", err)
	}
	defer tc.Close()
	receiver.Start = orchestration.Runs{Client: tc}.Start

	srv := listener.New(cfg.Addr, receiver)
	errc := make(chan error, 1)
	go func() {
		slog.Info("webhook listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// triggerSecrets reads lines of name=value.
func triggerSecrets(file string) map[string]string {
	secrets := map[string]string{}
	for line := range strings.Lines(file) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		secrets[name] = value
	}
	return secrets
}
