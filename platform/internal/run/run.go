// Package run holds the run domain: one request with a frozen Spec and at most one outcome.
package run

import (
	"fmt"
	"strings"
)

// Harness identifiers.
const (
	HarnessClaude = "claude-code"
	HarnessCodex  = "codex"
)

func ValidHarness(h string) bool { return h == HarnessClaude || h == HarnessCodex }

// No user name can have a colon (auth.CheckUserName and the table users), so no user is ever taken for the
// owner of a trigger's run.
const triggerOwner = "trigger:"

// TriggerOwner is the owner of the runs that a trigger starts.
func TriggerOwner(trigger string) string { return triggerOwner + trigger }

func OwnedByTrigger(owner string) bool { return strings.HasPrefix(owner, triggerOwner) }

// Injection guard modes: what the gateway does when new tool output in an inference request
// matches an injection rule.
const (
	GuardOff     = "off"
	GuardMonitor = "monitor" // record a flagged egress event and forward the request
	GuardBlock   = "block"   // record a denied egress event and refuse the request
)

func ValidGuard(m string) bool { return m == GuardOff || m == GuardMonitor || m == GuardBlock }

// BranchPrefix is the only namespace a run may create branches in.
func BranchPrefix(runID string) string { return "terrarium/" + runID + "/" }

// Run statuses.
const (
	StatusQueued  = "queued"
	StatusRunning = "running"
	// Terminal statuses. Continuing after one of them takes a new run.
	StatusSucceeded  = "succeeded"
	StatusFailed     = "failed"
	StatusNeedsInput = "needs_input"
	StatusCancelled  = "cancelled"
)

// Predecessors maps each status to the statuses a run may enter it from. It is the only definition
// of the legal transitions; the store applies it in the WHERE clause of every status change.
var Predecessors = map[string][]string{
	StatusRunning:    {StatusQueued},
	StatusSucceeded:  {StatusRunning},
	StatusFailed:     {StatusQueued, StatusRunning}, // queued: the run could not be started
	StatusNeedsInput: {StatusRunning},
	StatusCancelled:  {StatusQueued, StatusRunning},
}

// Terminal reports whether a run has ended.
func Terminal(status string) bool {
	switch status {
	case StatusSucceeded, StatusFailed, StatusNeedsInput, StatusCancelled:
		return true
	}
	return false
}

// Spec is resolved from the configuration files once, when the run is created, so later edits affect
// only new runs. The config file of the repository is applied once, when the run has started.
type Spec struct {
	Harness string `json:"harness"`
	Sandbox string `json:"sandbox"` // the name of its file
	// SandboxOpen: the request named no sandbox, so the repository's config file may choose one.
	SandboxOpen   bool      `json:"sandbox_open,omitempty"`
	Image         string    `json:"image"`
	Repo          string    `json:"repo,omitempty"`
	Model         string    `json:"model,omitempty"`
	Setup         []string  `json:"setup,omitempty"` // commands that run before the agent
	Instructions  string    `json:"instructions,omitempty"`
	Resources     Resources `json:"resources"`
	Network       Network   `json:"network"`
	Limits        Limits    `json:"limits"`
	Guard         string    `json:"guard"`
	CatalogDigest string    `json:"catalog_digest"`
	// RepoConfig is nil until the repository's config file was applied or found missing.
	RepoConfig *RepoConfig `json:"repo_config,omitempty"`
}

// RepoConfig says which version of the repository's config file the settings are from.
type RepoConfig struct {
	// Commit was the head of the default branch. Empty: the repository had no commits.
	Commit string `json:"commit,omitempty"`
	// Found is false if that commit has no config file.
	Found bool `json:"found"`
}

type Resources struct {
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	PIDs     int64   `json:"pids"`
}

// Network lists the hosts the sandbox may reach on port 443, after everything its policy extends and denies.
type Network struct {
	// Policy is the name of its file. Empty: none, or the run was created before it was recorded.
	Policy string   `json:"policy,omitempty"`
	Allow  []string `json:"allow"`
}

type Limits struct {
	// MaxAgentSteps caps the agent's internal loop (Claude --max-turns).
	MaxAgentSteps int `json:"max_agent_steps"`
	// TokenBudget caps input and output tokens; the gateway enforces it.
	TokenBudget int64 `json:"token_budget"`
	// CostUSD caps the estimated cost; the gateway enforces it. Runs created before this limit
	// existed have 0, which allows no model requests.
	CostUSD float64 `json:"cost_usd"`
	// TTLSeconds is how long a run may take, from creating the sandbox to the agent's exit.
	TTLSeconds int `json:"ttl_seconds"`
}

// Spent says which spending limit a run has reached; empty means it may go on.
func (l Limits) Spent(tokens int64, costUSD float64) string {
	switch {
	case l.CostUSD <= 0:
		return "no cost limit set: created before cost limits existed, start a new run"
	case costUSD >= l.CostUSD:
		return fmt.Sprintf("cost limit of $%.2f reached", l.CostUSD)
	case tokens >= l.TokenBudget:
		return "token budget exhausted"
	}
	return ""
}
