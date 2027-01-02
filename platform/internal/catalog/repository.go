package catalog

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"terrarium/internal/run"
)

// choicesFile lists what the config files of repositories may choose.
const choicesFile = "repositories.yaml"

type choices struct {
	Sandboxes       []text `json:"sandboxes,omitempty" jsonschema:"Names of the sandboxes that a repository's config file may choose, with all that is in their files. Only the cost limit and the token budget stay those of the default sandbox if they are lower."`
	NetworkPolicies []text `json:"network_policies,omitempty" jsonschema:"Names of the network policies that a repository's config file may choose. They can only take hosts away from what the run's sandbox allows."`
}

// repositoryFile is the config file of a repository. It is untrusted, so it must never get fields that run
// code or raise a limit.
type repositoryFile struct {
	Sandbox       text   `json:"sandbox,omitempty" jsonschema:"Name of the sandbox for runs that name none. The operator of the deployment lists the possible ones."`
	NetworkPolicy text   `json:"network_policy,omitempty" jsonschema:"Name of a network policy. Runs reach only hosts that both this policy and the sandbox's own allow. The operator of the deployment lists the possible ones."`
	Deny          []host `json:"deny,omitempty" jsonschema:"Host names that runs cannot reach, whatever their sandbox and network policy allow. They are compared exactly: a name does not include its subdomains."`
}

// loadChoices returns the last of the directories' files, or an empty one: then repositories may choose nothing.
func loadChoices(dirs []string, c *Catalog) (file[choices], []byte, error) {
	var f file[choices]
	var data []byte
	for _, dir := range dirs {
		path := filepath.Join(dir, choicesFile)
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return f, nil, err
		}
		f, data = file[choices]{path: path, lines: map[string]int{}}, b
	}
	if f.path == "" {
		return f, nil, nil
	}
	var errs []error
	for _, err := range decodeFile(data, &f.value, f.lines) {
		errs = append(errs, fmt.Errorf("%s: %w", f.path, err))
	}
	for i, name := range f.value.Sandboxes {
		if field := fmt.Sprintf("sandboxes[%d]", i); name != "" && c.sandboxes[string(name)].path == "" {
			errs = append(errs, fmt.Errorf("%s: line %d: %s: there is no sandbox %q, only: %s",
				f.path, f.lines[field], field, string(name), strings.Join(c.Names(), ", ")))
		}
	}
	for i, name := range f.value.NetworkPolicies {
		if field := fmt.Sprintf("network_policies[%d]", i); name != "" && c.policies[string(name)].path == "" {
			errs = append(errs, unknownPolicy(f.path, f.lines[field], field, string(name), c.policies))
		}
	}
	return f, data, errors.Join(errs...)
}

// CheckRepository says what is wrong with a repository's config file. Without a catalog it does not check
// whether the repository may choose what the file names.
func CheckRepository(data []byte, c *Catalog) error {
	_, err := parseRepository(data, c)
	return err
}

func parseRepository(data []byte, c *Catalog) (repositoryFile, error) {
	var f repositoryFile
	lines := map[string]int{}
	errs := decodeFile(data, &f, lines)
	// A name that exists but is not offered gets the same answer as any other: the file's author may be a stranger.
	check := func(field, what string, name text, offered []text) {
		if c != nil && name != "" && !slices.Contains(offered, name) {
			errs = append(errs, fmt.Errorf("line %d: %s: %q is not a %s that repositories may choose here, only: %s",
				lines[field], field, string(name), what, cmp.Or(strings.Join(texts(offered), ", "), "none")))
		}
	}
	if c != nil {
		check("sandbox", "sandbox", f.Sandbox, c.choices.value.Sandboxes)
		check("network_policy", "network policy", f.NetworkPolicy, c.choices.value.NetworkPolicies)
	}
	return f, errors.Join(errs...)
}

// Apply returns the settings of a run with what its repository's config file chooses. The run reaches no host
// that its sandbox's own file does not allow, whether that sandbox is the run's or one that the operator lets
// repositories choose, and may spend no more than before.
func (c *Catalog) Apply(spec run.Spec, data []byte) (run.Spec, error) {
	f, err := parseRepository(data, c)
	if err != nil {
		return run.Spec{}, err
	}
	if f.Sandbox != "" && spec.SandboxOpen {
		before := spec.Limits
		if spec, err = c.Resolve(Request{Harness: spec.Harness, Sandbox: string(f.Sandbox), Repo: spec.Repo, Model: spec.Model}); err != nil {
			return run.Spec{}, err
		}
		spec.SandboxOpen = true
		spec.Limits.CostUSD = min(spec.Limits.CostUSD, before.CostUSD)
		spec.Limits.TokenBudget = min(spec.Limits.TokenBudget, before.TokenBudget)
	}
	remove := func(denied func(string) bool) {
		spec.Network.Allow = slices.DeleteFunc(slices.Clone(spec.Network.Allow), denied)
	}
	if f.NetworkPolicy != "" {
		spec.Network.Policy = string(f.NetworkPolicy)
		policy := allowed(c.rules(spec.Network.Policy))
		remove(func(h string) bool { return !slices.Contains(policy, h) })
	}
	remove(func(h string) bool { return slices.Contains(f.Deny, host(h)) })
	return spec, nil
}
