// Package catalog loads the files for sandboxes, network policies and triggers and resolves them into a frozen run.Spec.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"terrarium/internal/run"
)

// Every kind of file has its own directory, and a file's name without .yaml is the name of what it describes.
const (
	sandboxDir = "sandboxes"
	policyDir  = "network-policies"
	triggerDir = "triggers"
	// pricingFile is read by package pricing.
	pricingFile = "pricing.yaml"
)

// The descriptions of the fields are shown by editors (docs/schemas). Fields without omitempty are required.
type sandboxFile struct {
	Image         text   `json:"image" jsonschema:"Docker image of the sandbox. It must have sandboxd, bash, git and the agents, like terrarium-agent:local."`
	Setup         []text `json:"setup,omitempty" jsonschema:"Commands that bash runs in the working directory before the agent starts, one after the other. If one fails, the run fails. They run again in every follow-up."`
	NetworkPolicy text   `json:"network_policy,omitempty" jsonschema:"Name of the network policy. Without one the sandbox reaches only the model API and the run's repository."`
	Resources     struct {
		CPUs     quantity `json:"cpus" jsonschema:"Number of CPUs; can be a fraction."`
		MemoryMB count    `json:"memory_mb" jsonschema:"Memory in MB."`
		PIDs     count    `json:"pids" jsonschema:"Processes and threads at once. About 70 are sandboxd's."`
	} `json:"resources" jsonschema:"What the sandbox may use of the machine."`
	Limits struct {
		MaxAgentSteps count    `json:"max_agent_steps" jsonschema:"Steps of the agent. Claude Code only."`
		TokenBudget   count    `json:"token_budget" jsonschema:"Uncached input, cache writes and output tokens."`
		CostUSD       quantity `json:"cost_usd" jsonschema:"Model cost in US dollars, estimated from list prices."`
		TTLSeconds    count    `json:"ttl_seconds" jsonschema:"How long a run may take, with the creation of the sandbox and the setup commands."`
	} `json:"limits" jsonschema:"Where a run is stopped."`
	Guard        guard `json:"guard" jsonschema:"What the gateway does when tool output looks like a prompt injection: off, monitor (record an event) or block (refuse the model request)."`
	Instructions text  `json:"instructions,omitempty" jsonschema:"Added to the agent's system prompt. Claude Code only."`
}

type file[T any] struct {
	path  string
	value T
	lines map[string]int // by field
}

type Catalog struct {
	sandboxes map[string]file[sandboxFile]
	policies  map[string]file[policyFile]
	choices   file[choices]
	triggers  map[string]file[triggerFile]
	digest    string
}

// Load reads the files in dirs. A file replaces the one with the same name in an earlier directory. The error
// lists everything that is wrong.
func Load(dirs ...string) (*Catalog, error) { return LoadWithSources(sources, dirs...) }

// LoadWithSources is Load for triggers with other sources than those of this version.
func LoadWithSources(sources map[string]Source, dirs ...string) (*Catalog, error) {
	var errs []error
	for i, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name, misplaced := e.Name(), e.IsDir()
			if ext := filepath.Ext(name); ext == ".yaml" || ext == ".yml" {
				misplaced = true
			}
			// Ignoring it would leave a shipped file in force that the operator wanted to replace.
			if misplaced && name != sandboxDir && name != policyDir && name != triggerDir && name != choicesFile && !hidden(name) && !(i == 0 && name == pricingFile) {
				errs = append(errs, fmt.Errorf("%s: not expected here; files belong in %s, %s or %s, except %s", filepath.Join(dir, name), sandboxDir, policyDir, triggerDir, choicesFile))
			}
		}
	}
	digest := sha256.New()
	sandboxes, err := read[sandboxFile](dirs, sandboxDir, digest)
	errs = append(errs, err)
	policies, err := read[policyFile](dirs, policyDir, digest)
	errs = append(append(errs, err), checkExtends(policies)...)
	triggers, err := read[triggerFile](dirs, triggerDir, digest)
	errs = append(errs, err, checkTriggers(triggers, sandboxes, sources))
	for _, name := range slices.Sorted(maps.Keys(sandboxes)) {
		s := sandboxes[name]
		if p := string(s.value.NetworkPolicy); p != "" && policies[p].path == "" {
			errs = append(errs, unknownPolicy(s.path, s.lines["network_policy"], "network_policy", p, policies))
		}
	}
	c := &Catalog{sandboxes: sandboxes, policies: policies, triggers: triggers}
	var data []byte
	c.choices, data, err = loadChoices(dirs, c)
	errs = append(errs, err)
	if c.choices.path != "" {
		fmt.Fprintf(digest, "%s %d\n%s", choicesFile, len(data), data)
	}
	if sandboxes["default"].path == "" {
		errs = append(errs, fmt.Errorf("%s: the sandbox \"default\" is required", filepath.Join(dirs[0], sandboxDir, "default.yaml")))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	c.digest = hex.EncodeToString(digest.Sum(nil))
	return c, nil
}

func hidden(name string) bool { return strings.HasPrefix(name, ".") }

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// read returns the files of one kind by name, also those with errors, so that references to them are not
// reported too.
func read[T any](dirs []string, kind string, digest io.Writer) (map[string]file[T], error) {
	var errs []error
	files := map[string]file[T]{}
	for i, dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(dir, kind))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			if hidden(e.Name()) {
				continue
			}
			path := filepath.Join(dir, kind, e.Name())
			name, ok := strings.CutSuffix(e.Name(), ".yaml")
			versioned := kind == policyDir && versionedPattern.MatchString(name)
			if ok && versioned && i > 0 {
				errs = append(errs, fmt.Errorf("%s: names with a version are kept for the policies that Terrarium ships, which never change; use a name without @, and extends to build on one", path))
				continue
			}
			if !ok || e.IsDir() || !(versioned || namePattern.MatchString(name)) {
				errs = append(errs, fmt.Errorf("%s: expected a file <name>.yaml, with a name of at most 63 of a-z 0-9 - _", path))
				continue
			}
			files[name] = file[T]{path: path, lines: map[string]int{}}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f := files[name]
		data, err := os.ReadFile(f.path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(digest, "%s/%s %d\n%s", kind, name, len(data), data)
		for _, err := range decodeFile(data, &f.value, f.lines) {
			errs = append(errs, fmt.Errorf("%s: %w", f.path, err))
		}
		files[name] = f
	}
	return files, errors.Join(errs...)
}

// Names lists the sandboxes.
func (c *Catalog) Names() []string { return slices.Sorted(maps.Keys(c.sandboxes)) }

// Files lists the files in force.
func (c *Catalog) Files() []string {
	var paths []string
	for _, name := range c.Names() {
		paths = append(paths, c.sandboxes[name].path)
	}
	for _, name := range slices.Sorted(maps.Keys(c.policies)) {
		paths = append(paths, c.policies[name].path)
	}
	for _, name := range slices.Sorted(maps.Keys(c.triggers)) {
		paths = append(paths, c.triggers[name].path)
	}
	if c.choices.path != "" {
		paths = append(paths, c.choices.path)
	}
	return paths
}

type Request struct {
	Harness string
	Sandbox string // empty: the repository's config file chooses, else default
	Repo    string
	Model   string
}

// Resolve freezes the settings that the named sandbox has now.
func (c *Catalog) Resolve(r Request) (run.Spec, error) {
	if !run.ValidHarness(r.Harness) {
		return run.Spec{}, fmt.Errorf("unknown harness %q", r.Harness)
	}
	name := r.Sandbox
	if name == "" {
		name = "default"
	}
	f, ok := c.sandboxes[name]
	if !ok {
		return run.Spec{}, fmt.Errorf("unknown sandbox %q", name)
	}
	s := f.value
	return run.Spec{
		Harness:      r.Harness,
		Sandbox:      name,
		SandboxOpen:  r.Sandbox == "",
		Image:        string(s.Image),
		Repo:         r.Repo,
		Model:        r.Model,
		Setup:        texts(s.Setup),
		Instructions: string(s.Instructions),
		Resources:    run.Resources{CPUs: float64(s.Resources.CPUs), MemoryMB: int64(s.Resources.MemoryMB), PIDs: int64(s.Resources.PIDs)},
		Network:      run.Network{Policy: string(s.NetworkPolicy), Allow: allowed(c.rules(string(s.NetworkPolicy)))},
		Limits: run.Limits{
			MaxAgentSteps: int(s.Limits.MaxAgentSteps),
			TokenBudget:   int64(s.Limits.TokenBudget),
			CostUSD:       float64(s.Limits.CostUSD),
			TTLSeconds:    int(s.Limits.TTLSeconds),
		},
		Guard:         string(s.Guard),
		CatalogDigest: c.digest,
	}, nil
}

func texts[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	return out
}
