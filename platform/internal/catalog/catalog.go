// Package catalog loads presets and resolves them into a frozen run.Spec.
package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"gopkg.in/yaml.v3"

	"terrarium/internal/run"
)

type presetFile struct {
	Defaults preset            `yaml:"defaults"`
	Presets  map[string]preset `yaml:"presets"`
}

type preset struct {
	Image     string `yaml:"image"`
	Resources struct {
		CPUs     float64 `yaml:"cpus"`
		MemoryMB int64   `yaml:"memory_mb"`
		PIDs     int64   `yaml:"pids"`
	} `yaml:"resources"`
	Network struct {
		Allow []string `yaml:"allow"`
	} `yaml:"network"`
	Limits struct {
		MaxAgentSteps int     `yaml:"max_agent_steps"`
		TokenBudget   int64   `yaml:"token_budget"`
		CostUSD       float64 `yaml:"cost_usd"`
		TTLSeconds    int     `yaml:"ttl_seconds"`
	} `yaml:"limits"`
	Instructions string `yaml:"instructions"`
	Guard        string `yaml:"guard"`
}

type Catalog struct {
	file   presetFile
	digest string
}

func Load(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f presetFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	// A misspelled key would otherwise fall back to the defaults, which can widen network access.
	dec.KnownFields(true)
	// An empty file is EOF here; the required preset check below reports it more clearly.
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	// Decode reads one document, so settings in a later one would be silently ignored.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: expected exactly one YAML document", path)
	}
	if _, ok := f.Presets["default"]; !ok {
		return nil, fmt.Errorf("%s: preset %q is required", path, "default")
	}
	sum := sha256.Sum256(b)
	return &Catalog{file: f, digest: hex.EncodeToString(sum[:])}, nil
}

func (c *Catalog) Names() []string {
	names := make([]string, 0, len(c.file.Presets))
	for n := range c.file.Presets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

type Request struct {
	Harness string
	Preset  string
	Repo    string
	Model   string
}

// Resolve merges defaults with the named preset and freezes the result. Preset values override
// defaults field by field; a preset's network.allow replaces the default list.
func (c *Catalog) Resolve(r Request) (run.Spec, error) {
	if r.Harness != run.HarnessClaude && r.Harness != run.HarnessCodex {
		return run.Spec{}, fmt.Errorf("unknown harness %q", r.Harness)
	}
	name := r.Preset
	if name == "" {
		name = "default"
	}
	p, ok := c.file.Presets[name]
	if !ok {
		return run.Spec{}, fmt.Errorf("unknown preset %q", name)
	}
	d := c.file.Defaults
	spec := run.Spec{
		Harness:      r.Harness,
		Preset:       name,
		Image:        pick(p.Image, d.Image),
		Repo:         r.Repo,
		Model:        r.Model,
		Instructions: pick(p.Instructions, d.Instructions),
		Resources: run.Resources{
			CPUs:     pick(p.Resources.CPUs, d.Resources.CPUs),
			MemoryMB: pick(p.Resources.MemoryMB, d.Resources.MemoryMB),
			PIDs:     pick(p.Resources.PIDs, d.Resources.PIDs),
		},
		Network: run.Network{Allow: d.Network.Allow},
		Limits: run.Limits{
			MaxAgentSteps: pick(p.Limits.MaxAgentSteps, d.Limits.MaxAgentSteps),
			TokenBudget:   pick(p.Limits.TokenBudget, d.Limits.TokenBudget),
			CostUSD:       pick(p.Limits.CostUSD, d.Limits.CostUSD),
			TTLSeconds:    pick(p.Limits.TTLSeconds, d.Limits.TTLSeconds),
		},
		Guard:         pick(p.Guard, d.Guard),
		CatalogDigest: c.digest,
	}
	if !run.ValidGuard(spec.Guard) {
		return run.Spec{}, fmt.Errorf("preset %q: guard must be %q, %q or %q, got %q", name, run.GuardOff, run.GuardMonitor, run.GuardBlock, spec.Guard)
	}
	if p.Network.Allow != nil {
		spec.Network.Allow = p.Network.Allow
	}
	if spec.Image == "" || spec.Limits.TTLSeconds <= 0 || spec.Limits.TokenBudget <= 0 || !(spec.Limits.CostUSD > 0) {
		return run.Spec{}, fmt.Errorf("preset %q: image, ttl_seconds, token_budget and cost_usd are required", name)
	}
	// Docker treats a zero limit as unlimited.
	if spec.Resources.CPUs <= 0 || spec.Resources.MemoryMB <= 0 || spec.Resources.PIDs <= 0 {
		return run.Spec{}, fmt.Errorf("preset %q: resources.cpus, memory_mb and pids must be positive", name)
	}
	return spec, nil
}

func pick[T comparable](v, fallback T) T {
	var zero T
	if v != zero {
		return v
	}
	return fallback
}
