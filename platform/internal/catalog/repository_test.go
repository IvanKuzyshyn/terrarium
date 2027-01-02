package catalog

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

const offers = "sandboxes: [tools]\nnetwork_policies: [narrow, registry]\n"

// offering returns a catalog in which repositories may choose the sandbox tools and the policies narrow and registry.
func offering(t *testing.T) *Catalog {
	t.Helper()
	c, _ := load(t, map[string]string{
		"repositories.yaml":             offers,
		"network-policies/wide.yaml":    "allow: [a.example, b.example, registry.example]",
		"network-policies/narrow.yaml":  "allow: [a.example, elsewhere.example]",
		"network-policies/private.yaml": "allow: [secret.example]",
		"sandboxes/tools.yaml":          strings.NewReplacer("registry", "wide", "agent:1", "tools:1", "cost_usd: 0.5", "cost_usd: 9", "token_budget: 4", "token_budget: 3").Replace(valid),
		"sandboxes/private.yaml":        strings.Replace(valid, "registry", "private", 1),
	})
	return c
}

func TestApplyRepositoryFile(t *testing.T) {
	c := offering(t)
	for name, test := range map[string]struct {
		sandbox, file string // sandbox: what the request names
		want          string // sandbox, network policy and hosts
	}{
		"nothing chosen":            {"", "{}", "default registry registry.example"},
		"sandbox":                   {"", "sandbox: tools", "tools wide a.example b.example registry.example"},
		"policy":                    {"", "sandbox: tools\nnetwork_policy: narrow", "tools narrow a.example"},
		"policy of another sandbox": {"", "network_policy: narrow", "default narrow"},
		"deny":                      {"", "sandbox: tools\ndeny: [b.example, other.example]", "tools wide a.example registry.example"},
		"the user's sandbox wins, the rest applies": {"private", "sandbox: tools\nnetwork_policy: narrow", "private narrow"},
		"deny in the user's sandbox":                {"tools", "deny: [a.example]", "tools wide b.example registry.example"},
		"the user names default":                    {"default", "sandbox: tools", "default registry registry.example"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			before, err := c.Resolve(Request{Harness: "codex", Sandbox: test.sandbox, Repo: "octo/hello", Model: "m"})
			g.Expect(err).NotTo(HaveOccurred())
			got, err := c.Apply(before, []byte(test.file))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.Join(append([]string{got.Sandbox, got.Network.Policy}, got.Network.Allow...), " ")).To(Equal(test.want))
			g.Expect(got.Network.Allow).NotTo(BeNil())
			g.Expect(got).To(And(HaveField("Harness", "codex"), HaveField("Repo", "octo/hello"), HaveField("Model", "m"),
				HaveField("SandboxOpen", test.sandbox == "")))
			g.Expect(got.Limits.CostUSD).To(BeNumerically("<=", before.Limits.CostUSD))
			g.Expect(got.Limits.TokenBudget).To(BeNumerically("<=", before.Limits.TokenBudget))
		})
	}

	g := NewWithT(t)
	before, err := c.Resolve(Request{Harness: "codex"})
	g.Expect(err).NotTo(HaveOccurred())
	got, err := c.Apply(before, []byte("sandbox: tools"))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(got.Image).To(Equal("tools:1"))
	g.Expect(got.Limits).To(Equal(run.Limits{MaxAgentSteps: 3, TokenBudget: 3, CostUSD: 0.5, TTLSeconds: 6}), "the lower of both for what costs money")
	g.Expect(before.Network.Allow).To(Equal([]string{"registry.example"}), "not changed")
}

// Whatever a repository's file says, the run reaches only hosts that the file of its sandbox allows, and that is the
// sandbox of the request or, if the request names none, one the operator offers.
func TestRepositoryCannotWidenAccess(t *testing.T) {
	g := NewWithT(t)
	hosts := []string{"a.example", "b.example", "c.example"}
	subset := func(bits int) []string {
		out := []string{}
		for i, h := range hosts {
			if bits&(1<<i) != 0 {
				out = append(out, h)
			}
		}
		return out
	}
	files := map[string]string{}
	var offeredSandboxes, offeredPolicies []string
	all := []string{""}
	for bits := range 8 {
		name := fmt.Sprintf("s%d", bits)
		files["sandboxes/"+name+".yaml"] = strings.Replace(valid, "registry", name, 1)
		files["network-policies/"+name+".yaml"] = "allow: [" + strings.Join(subset(bits), ", ") + "]"
		all = append(all, name)
		if bits%2 == 0 {
			offeredSandboxes = append(offeredSandboxes, name)
		}
		if bits%3 == 0 {
			offeredPolicies = append(offeredPolicies, name)
		}
	}
	files["repositories.yaml"] = fmt.Sprintf("sandboxes: [%s]\nnetwork_policies: [%s]\n", strings.Join(offeredSandboxes, ", "), strings.Join(offeredPolicies, ", "))
	c, _ := load(t, files)
	hostsOf := func(name string) []string { return allowed(c.rules(name)) }

	applied := 0
	for _, requested := range all {
		before, err := c.Resolve(Request{Harness: "codex", Sandbox: requested})
		g.Expect(err).NotTo(HaveOccurred())
		for _, sandbox := range all {
			for _, policy := range all {
				for bits := range 8 {
					deny := subset(bits)
					file := "deny: [" + strings.Join(deny, ", ") + "]\n"
					if sandbox != "" {
						file += "sandbox: " + sandbox + "\n"
					}
					if policy != "" {
						file += "network_policy: " + policy + "\n"
					}
					got, err := c.Apply(before, []byte(file))
					if (sandbox != "" && !slices.Contains(offeredSandboxes, sandbox)) || (policy != "" && !slices.Contains(offeredPolicies, policy)) {
						if err == nil {
							t.Fatalf("not offered, but accepted:\n%s", file)
						}
						continue
					}
					if err != nil {
						t.Fatal(err)
					}
					bound := before.Network.Allow
					if requested == "" && sandbox != "" {
						bound = hostsOf(sandbox)
					}
					want := []string{}
					for _, h := range bound {
						if !slices.Contains(deny, h) && (policy == "" || slices.Contains(hostsOf(policy), h)) {
							want = append(want, h)
						}
					}
					if !slices.Equal(got.Network.Allow, want) {
						t.Fatalf("request %q, file:\n%sreaches %v, not %v", requested, file, got.Network.Allow, want)
					}
					applied++
				}
			}
		}
	}
	g.Expect(applied).To(Equal(9 * 5 * 4 * 8))
}

func TestRepositoryFileErrors(t *testing.T) {
	c := offering(t)
	for name, test := range map[string]struct {
		file string
		says []string
	}{
		"several problems": {"sandbox: tols\nnetwork_policy: wide\ndeny:\n  - A.example\n", []string{
			`line 4: deny[0]: "A.example" is not a full host name in lower case`,
			`line 1: sandbox: "tols" is not a sandbox that repositories may choose here, only: tools`,
			`line 2: network_policy: "wide" is not a network policy that repositories may choose here, only: narrow, registry`}},
		"exists, but is not offered": {"sandbox: private", []string{`line 1: sandbox: "private" is not a sandbox that repositories may choose here, only: tools`}},
		"default is not special":     {"sandbox: default", []string{`line 1: sandbox: "default" is not`}},
		"allow":                      {"allow: [a.example]", []string{"line 1: allow: unknown key, expected one of: sandbox, network_policy, deny"}},
		"setup commands":             {"setup: [make]", []string{"line 1: setup: unknown key"}},
		"limits":                     {"limits: { cost_usd: 100 }", []string{"line 1: limits: unknown key"}},
		"empty":                      {"", []string{"the file is empty"}},
		"two documents":              {"deny: []\n---\ndeny: []\n", []string{"expected exactly one YAML document"}},
		"no value":                   {"deny:", []string{"line 1: deny: has no value"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			_, err := c.Apply(run.Spec{Harness: "codex", SandboxOpen: true}, []byte(test.file))
			g.Expect(err).To(HaveOccurred())
			lines := strings.Split(err.Error(), "\n")
			g.Expect(lines).To(HaveLen(len(test.says)), "%s", err)
			for i, want := range test.says {
				g.Expect(lines[i]).To(HavePrefix(want))
			}
			g.Expect(err.Error()).NotTo(Or(ContainSubstring("secret.example"), ContainSubstring("default, ")))
		})
	}
	g := NewWithT(t)
	g.Expect(CheckRepository([]byte("sandbox: anything\ndeny: [a.example]"), nil)).To(Succeed(), "without a deployment only the format can be checked")
	g.Expect(CheckRepository([]byte("sandbox: anything"), c)).NotTo(Succeed())

	shippedOnly, err := Load(shipped)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(CheckRepository([]byte("deny: [a.example]"), shippedOnly)).To(Succeed(), "needs no permission")
	g.Expect(CheckRepository([]byte("sandbox: browser"), shippedOnly)).To(MatchError(ContainSubstring("only: none")))
	g.Expect(CheckRepository([]byte("network_policy: npm@1"), shippedOnly)).To(MatchError(ContainSubstring("only: none")))
}

func TestLoadChoices(t *testing.T) {
	g := NewWithT(t)
	first, second := write(t, map[string]string{"repositories.yaml": offers, "sandboxes/tools.yaml": valid, "network-policies/narrow.yaml": "{}"}),
		write(t, map[string]string{"repositories.yaml": "{}"})
	c, err := Load(first)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.Files()).To(ContainElement(filepath.Join(first, "repositories.yaml")))
	g.Expect(CheckRepository([]byte("sandbox: tools"), c)).To(Succeed())
	both, err := Load(first, second)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(both.digest).NotTo(Equal(c.digest))
	g.Expect(CheckRepository([]byte("sandbox: tools"), both)).NotTo(Succeed(), "replaced as a whole")

	_, err = Load(write(t, map[string]string{"repositories.yaml": "sandboxes: [nope]\nnetwork_policies:\n  - nope\nall: true\n"}))
	g.Expect(err).To(MatchError(And(
		ContainSubstring("repositories.yaml: line 4: all: unknown key, expected one of: sandboxes, network_policies"),
		ContainSubstring(`repositories.yaml: line 1: sandboxes[0]: there is no sandbox "nope", only: default`),
		ContainSubstring(`repositories.yaml: line 3: network_policies[0]: there is no network policy "nope", only: registry`))))
}
