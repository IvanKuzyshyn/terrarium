package catalog

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The entries are texts. Rules for methods and paths can later be mappings in the same lists, which are
// errors today, so no existing file will change its meaning.
type policyFile struct {
	Extends []text        `json:"extends,omitempty" jsonschema:"Names of the network policies whose rules are added to this one."`
	Allow   []allowedHost `json:"allow,omitempty" jsonschema:"Host names that can be reached on port 443. They are compared exactly: a name does not include its subdomains."`
	Deny    []host        `json:"deny,omitempty" jsonschema:"Host names that cannot be reached, even if a policy that this one extends, or that extends this one, allows them. They are compared exactly too."`
}

type allowedHost host

// gitHubPattern includes all subdomains: several accept data, and which host serves what is up to GitHub.
var gitHubPattern = regexp.MustCompile(`(^|\.)github\.com$`)

func (h allowedHost) check() string {
	if problem := host(h).check(); problem != "" {
		return problem
	}
	if gitHubPattern.MatchString(string(h)) {
		return string(h) + " would get around the gateway's repository check; git and pull requests work without it, for the run's repository"
	}
	return ""
}

// Shipped policies with a version in their name never change their hosts.
var versionedPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,55}@[1-9][0-9]{0,2}$`)

// Rule is an entry of allow or deny.
type Rule struct {
	Host  string
	Deny  bool
	File  string
	Line  int
	Field string
}

// rules returns the rules of the policy and of all that it extends, those first. Without a policy there are none.
func (c *Catalog) rules(policy string) []Rule {
	var rules []Rule
	seen := map[string]bool{"": true}
	var visit func(name string)
	visit = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		f := c.policies[name]
		for _, p := range f.value.Extends {
			visit(string(p))
		}
		add := func(field string, hosts []string, deny bool) {
			for i, h := range hosts {
				at := fmt.Sprintf("%s[%d]", field, i)
				rules = append(rules, Rule{Host: h, Deny: deny, File: f.path, Line: f.lines[at], Field: at})
			}
		}
		add("allow", texts(f.value.Allow), false)
		add("deny", texts(f.value.Deny), true)
	}
	visit(policy)
	return rules
}

// allowed returns the hosts that can be reached: deny wins wherever it stands.
func allowed(rules []Rule) []string {
	done := map[string]bool{}
	for _, r := range rules {
		done[r.Host] = done[r.Host] || r.Deny
	}
	hosts := []string{}
	for _, r := range rules {
		if !done[r.Host] {
			hosts = append(hosts, r.Host)
			done[r.Host] = true
		}
	}
	return hosts
}

// Answer says whether a sandbox can reach a host.
type Answer struct {
	Allowed     bool
	SandboxFile string
	Policy      string // the sandbox's network policy, or ""
	Rules       []Rule // all that name the host; the first one decides
}

func (c *Catalog) Reach(sandbox, name string) (Answer, error) {
	f, ok := c.sandboxes[sandbox]
	if !ok {
		return Answer{}, fmt.Errorf("unknown sandbox %q", sandbox)
	}
	if problem := host(name).check(); problem != "" {
		return Answer{}, errors.New(problem)
	}
	a := Answer{SandboxFile: f.path, Policy: string(f.value.NetworkPolicy)}
	all := c.rules(a.Policy)
	a.Allowed = slices.Contains(allowed(all), name)
	for _, deny := range []bool{true, false} {
		for _, r := range all {
			if r.Host == name && r.Deny == deny {
				a.Rules = append(a.Rules, r)
			}
		}
	}
	return a, nil
}

func checkExtends(policies map[string]file[policyFile]) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(policies)) {
		f := policies[name]
		for i, p := range f.value.Extends {
			field := fmt.Sprintf("extends[%d]", i)
			if path := extendsPath(policies, string(p), name, map[string]bool{}); path != nil {
				errs = append(errs, fmt.Errorf("%s: line %d: %s: is a cycle: %s", f.path, f.lines[field], field,
					strings.Join(append([]string{name}, path...), " -> ")))
			} else if p != "" && policies[string(p)].path == "" {
				errs = append(errs, unknownPolicy(f.path, f.lines[field], field, string(p), policies))
			}
		}
	}
	return errs
}

// extendsPath returns the policies on the way from one to another that it extends, or nil.
func extendsPath(policies map[string]file[policyFile], from, to string, seen map[string]bool) []string {
	if from == to {
		return []string{to}
	}
	if seen[from] {
		return nil
	}
	seen[from] = true
	for _, p := range policies[from].value.Extends {
		if path := extendsPath(policies, string(p), to, seen); path != nil {
			return append([]string{from}, path...)
		}
	}
	return nil
}

func unknownPolicy(path string, line int, field, name string, policies map[string]file[policyFile]) error {
	return fmt.Errorf("%s: line %d: %s: there is no network policy %q, only: %s",
		path, line, field, name, strings.Join(slices.Sorted(maps.Keys(policies)), ", "))
}

const (
	fastlyNote = "Allowing it also opens some other sites on the same CDN, Fastly, to programs in the sandbox, such as GitHub Pages."
	googleNote = "Allowing it also opens other Google services on the same servers to programs in the sandbox, such as Cloud Storage, where anyone can store data."
	mirrorNote = "It asks the server of any module path that it is sent, so that server learns the path."
)

// hostNotes say what allowing a host allows too. The evidence is in docs/threat-model.md.
var hostNotes = map[string][]string{
	"registry.npmjs.org":     {"Allowing it also allows publishing packages, with any npm token that gets into the sandbox."},
	"pypi.org":               {fastlyNote},
	"files.pythonhosted.org": {fastlyNote},
	"deb.debian.org":         {fastlyNote},
	"proxy.golang.org":       {googleNote, mirrorNote},
	"sum.golang.org":         {googleNote, mirrorNote},
	"storage.googleapis.com": {"Anyone can store data there, so an agent can send data to a stranger."},
}

// Notes returns what an operator should know about a host, whether or not it is allowed.
func Notes(name string) []string {
	if gitHubPattern.MatchString(name) {
		return []string{"git and pull requests do not use it: they go through the gateway, for the run's repository only."}
	}
	return hostNotes[name]
}
