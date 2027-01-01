package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"terrarium/internal/run"
)

// GatewayRun is what the gateway needs to authorise one request.
type GatewayRun struct {
	ID          uuid.UUID
	Status      string
	Harness     string
	Allow       []string
	Repo        string
	TokenBudget int64
	TokensUsed  int64
	Guard       string
}

// GatewayRunBySecretHash resolves a run from sha256(gateway secret). The gateway must still check
// that the run is running before using any real credential.
func (s *Store) GatewayRunBySecretHash(ctx context.Context, hash []byte) (GatewayRun, error) {
	var (
		g    GatewayRun
		spec []byte
	)
	err := s.pool.QueryRow(ctx, `SELECT id, status, spec, tokens_used FROM runs WHERE gateway_secret_hash = $1`, hash).
		Scan(&g.ID, &g.Status, &spec, &g.TokensUsed)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, ErrNotFound
	}
	if err != nil {
		return g, err
	}
	var sp run.Spec
	if err := json.Unmarshal(spec, &sp); err != nil {
		return g, err
	}
	g.Harness = sp.Harness
	g.Allow = sp.Network.Allow
	g.Repo = sp.Repo
	g.TokenBudget = sp.Limits.TokenBudget
	g.Guard = sp.Guard
	return g, nil
}

// AddUsage records one upstream response: tokens against the budget and its cost estimate.
// priced is false when the model has no list price. It returns the run's new token total.
func (s *Store) AddUsage(ctx context.Context, id uuid.UUID, tokens int64, costUSD float64, priced bool) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `
		UPDATE runs SET tokens_used = tokens_used + $2, cost_usd = cost_usd + $3,
			cost_complete = cost_complete AND $4
		WHERE id = $1 RETURNING tokens_used`, id, tokens, costUSD, priced).Scan(&total)
	return total, err
}
