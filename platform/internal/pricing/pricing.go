// Package pricing estimates the cost of one model response from list prices (config/pricing.yaml).
package pricing

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Rates are USD per 1M tokens.
type Rates struct {
	Input      float64 `yaml:"input"`
	Output     float64 `yaml:"output"`
	CacheWrite float64 `yaml:"cache_write"`
	CacheRead  float64 `yaml:"cache_read"`
}

// complete reports whether every rate is set. No model has a free rate, so 0 means a missing one.
func (r Rates) complete() bool {
	return r.Input > 0 && r.Output > 0 && r.CacheWrite > 0 && r.CacheRead > 0
}

type modelPrice struct {
	Rates `yaml:",inline"`
	Long  *struct {
		Above int64 `yaml:"above"`
		Rates `yaml:",inline"`
	} `yaml:"long"`
}

type Table struct {
	models map[string]modelPrice
}

// Load is strict because a rate it does not understand would count as $0 against a run's cost limit.
func Load(path string) (*Table, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f struct {
		Models map[string]modelPrice `yaml:"models"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	// Decode reads one document, so prices in a later one would be silently ignored.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: expected exactly one YAML document", path)
	}
	if len(f.Models) == 0 {
		return nil, fmt.Errorf("%s: no models", path)
	}
	for name, p := range f.Models {
		if !p.complete() || (p.Long != nil && (!p.Long.complete() || p.Long.Above <= 0)) {
			return nil, fmt.Errorf("%s: model %q: input, output, cache_write and cache_read are required and must be positive, also in long, which needs above too", path, name)
		}
	}
	return &Table{models: f.Models}, nil
}

// Usage is one response's token counts, each category counted once (input excludes cached and
// cache-written tokens).
type Usage struct {
	Input, CacheWrite, CacheWrite1h, CacheRead, Output int64
}

// Cost returns the USD estimate and whether the model was priced.
func (t *Table) Cost(model string, u Usage) (float64, bool) {
	p, ok := t.lookup(model)
	if !ok {
		return 0, false
	}
	r := p.Rates
	if p.Long != nil && u.Input+u.CacheRead+u.CacheWrite+u.CacheWrite1h > p.Long.Above {
		r = p.Long.Rates
	}
	// Anthropic charges twice the input rate for 1-hour cache writes on every model.
	return (float64(u.Input)*r.Input + float64(u.CacheWrite)*r.CacheWrite + float64(u.CacheWrite1h)*2*r.Input +
		float64(u.CacheRead)*r.CacheRead + float64(u.Output)*r.Output) / 1e6, true
}

// Priced reports whether the table has a price for the model.
func (t *Table) Priced(model string) bool {
	_, ok := t.lookup(model)
	return ok
}

// releaseDate ends the dated ids of a model: claude-haiku-4-5-20251001, gpt-5.5-2026-04-23.
var releaseDate = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)

// lookup ignores Claude Code's "[1m]" suffix and a release date. Anything else after a known name is
// another model, whose price can differ.
func (t *Table) lookup(model string) (modelPrice, bool) {
	if t == nil {
		return modelPrice{}, false
	}
	model = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(model)), "[1m]")
	p, ok := t.models[model]
	if !ok {
		p, ok = t.models[releaseDate.ReplaceAllString(model, "")]
	}
	return p, ok
}
