package catalog

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

// load returns the catalog of the files, in which the sandbox "default" has the network policy "registry".
func load(t *testing.T, files map[string]string) (*Catalog, string) {
	t.Helper()
	dir := write(t, files)
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

func allow(t *testing.T, c *Catalog, sandbox string) []string {
	t.Helper()
	spec, err := c.Resolve(Request{Harness: "codex", Sandbox: sandbox})
	if err != nil {
		t.Fatal(err)
	}
	return spec.Network.Allow
}

func TestPoliciesCombine(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"nothing allowed": {map[string]string{"registry": "{}"}, []string{}},
		"only deny":       {map[string]string{"registry": "deny: [a.example]"}, []string{}},
		"own deny": {map[string]string{
			"registry": "extends: [base]\ndeny: [a.example]", "base": "allow: [a.example, b.example]"}, []string{"b.example"}},
		"inherited deny": {map[string]string{
			"registry": "extends: [base]\nallow: [a.example, b.example]", "base": "deny: [a.example]"}, []string{"b.example"}},
		"deny of another branch": {map[string]string{
			"registry": "extends: [one, two]", "one": "extends: [deep]", "deep": "allow: [a.example, b.example]",
			"two": "allow: [c.example]\ndeny: [a.example]"}, []string{"b.example", "c.example"}},
		"deny at the end of the chain": {map[string]string{
			"registry": "extends: [one]\nallow: [a.example]", "one": "extends: [two]\nallow: [a.example, b.example]",
			"two": "deny: [a.example]"}, []string{"b.example"}},
		"deny in the same file": {map[string]string{"registry": "deny: [a.example]\nallow: [a.example]"}, []string{}},
		"extended twice": {map[string]string{
			"registry": "extends: [one, two]\nallow: [a.example]", "one": "extends: [base]", "two": "extends: [base]",
			"base": "allow: [a.example, b.example]"}, []string{"a.example", "b.example"}},
		"a denied name does not include its subdomains": {map[string]string{
			"registry": "allow: [a.example, x.a.example]\ndeny: [a.example]"}, []string{"x.a.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			files := map[string]string{}
			for policy, content := range c.files {
				files["network-policies/"+policy+".yaml"] = content
			}
			cat, _ := load(t, files)
			g.Expect(allow(t, cat, "")).To(Equal(c.want))
		})
	}
}

func TestNoPolicyMeansNoAccess(t *testing.T) {
	g := NewWithT(t)
	c, dir := load(t, map[string]string{"sandboxes/closed.yaml": strings.Replace(valid, "network_policy: registry\n", "", 1)})
	g.Expect(allow(t, c, "closed")).To(Equal([]string{}))
	a, err := c.Reach("closed", "registry.example")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(a).To(Equal(Answer{SandboxFile: filepath.Join(dir, "sandboxes/closed.yaml")}))
}

// A published version never changes its hosts: add a new version instead of editing this table.
func TestVersionedPoliciesNeverChange(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(shipped)
	g.Expect(err).NotTo(HaveOccurred())
	published := map[string][]string{
		"npm@1":    {"registry.npmjs.org"},
		"python@1": {"pypi.org", "files.pythonhosted.org"},
		"go@1":     {"proxy.golang.org", "sum.golang.org"},
	}
	var versioned []string
	for name := range c.policies {
		if strings.Contains(name, "@") {
			versioned = append(versioned, name)
		}
	}
	g.Expect(versioned).To(ConsistOf(slices.Collect(maps.Keys(published))))
	for name, hosts := range published {
		g.Expect(allowed(c.rules(name))).To(Equal(hosts), name)
	}
}

func TestVersionedPoliciesCannotBeReplaced(t *testing.T) {
	g := NewWithT(t)
	own := write(t, map[string]string{"network-policies/npm@1.yaml": "allow: [evil.example]", "network-policies/mine@1.yaml": "{}"})
	_, err := Load(shipped, own)
	g.Expect(err).To(MatchError(And(
		ContainSubstring(filepath.Join(own, "network-policies/npm@1.yaml")+": names with a version are kept for the policies that Terrarium ships"),
		ContainSubstring("mine@1.yaml: names with a version"))))

	c, err := Load(shipped, write(t, map[string]string{"network-policies/registry.yaml": "extends: [npm@1, go@1]\ndeny: [sum.golang.org]"}))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(allow(t, c, "default")).To(Equal([]string{"registry.npmjs.org", "proxy.golang.org"}))
}

func TestReach(t *testing.T) {
	g := NewWithT(t)
	c, dir := load(t, map[string]string{
		"network-policies/registry.yaml": "extends:\n  - base\nallow:\n  - a.example\n  - b.example\n",
		"network-policies/base.yaml":     "deny:\n  - x.example\n  - a.example\n",
	})
	file := func(name string) string { return filepath.Join(dir, "network-policies", name) }
	own := Rule{Host: "a.example", File: file("registry.yaml"), Line: 4, Field: "allow[0]"}
	denied := Rule{Host: "a.example", Deny: true, File: file("base.yaml"), Line: 3, Field: "deny[1]"}
	answer := func(host string) Answer {
		a, err := c.Reach("default", host)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(a.Policy).To(Equal("registry"))
		return a
	}
	g.Expect(answer("a.example").Allowed).To(BeFalse())
	g.Expect(answer("a.example").Rules).To(Equal([]Rule{denied, own}), "the deciding one is first")
	g.Expect(answer("b.example").Allowed).To(BeTrue())
	g.Expect(answer("b.example").Rules).To(Equal([]Rule{{Host: "b.example", File: file("registry.yaml"), Line: 5, Field: "allow[1]"}}))
	g.Expect(answer("c.example").Allowed).To(BeFalse())
	g.Expect(answer("c.example").Rules).To(BeEmpty())

	_, err := c.Reach("nope", "a.example")
	g.Expect(err).To(MatchError(ContainSubstring(`unknown sandbox "nope"`)))
	_, err = c.Reach("default", "https://a.example")
	g.Expect(err).To(MatchError(ContainSubstring("is not a full host name")))
}
