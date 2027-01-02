package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

const shipped = "../../config"

const valid = `image: agent:1
setup: [make tools]
network_policy: registry
resources: { cpus: 0.5, memory_mb: 512, pids: 200 }
guard: block
limits: { max_agent_steps: 3, token_budget: 4, cost_usd: 0.5, ttl_seconds: 6 }
instructions: Be brief.
`

// write creates a configuration directory with the files, in addition to a valid sandbox and policy.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{"sandboxes/default.yaml": valid, "network-policies/registry.yaml": "allow: [registry.example]\n"}
	for name, content := range files {
		all[name] = content
	}
	for name, content := range all {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The effective settings of the presets that these files replaced.
func TestShippedSandboxesKeepTheirSettings(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(shipped)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.Names()).To(Equal([]string{"browser", "default", "explore"}))

	spec := func(name string) run.Spec {
		return run.Spec{
			Harness: "claude-code", Sandbox: name, Image: "terrarium-agent:local", Setup: []string{}, Guard: "monitor",
			Resources: run.Resources{CPUs: 2, MemoryMB: 4096, PIDs: 400},
			Network:   run.Network{Policy: "package-registries", Allow: []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org"}},
			Limits:    run.Limits{MaxAgentSteps: 50, TokenBudget: 2_000_000, CostUSD: 2, TTLSeconds: 1800},
		}
	}
	explore, browser := spec("explore"), spec("browser")
	explore.Network = run.Network{Allow: []string{}}
	explore.Limits.MaxAgentSteps, explore.Limits.TokenBudget = 30, 500_000
	browser.Network.Policy = "browser"
	browser.Network.Allow = append(browser.Network.Allow, "deb.debian.org")
	browser.Instructions = "If you need a web browser, run install-browser, which takes about a minute and prints how to use it."
	for _, want := range []run.Spec{spec("default"), explore, browser} {
		got, err := c.Resolve(Request{Harness: "claude-code", Sandbox: want.Sandbox})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(got.CatalogDigest).NotTo(BeEmpty())
		got.CatalogDigest = ""
		g.Expect(got).To(Equal(want))
	}
}

func TestResolve(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(write(t, nil))
	g.Expect(err).NotTo(HaveOccurred())
	spec, err := c.Resolve(Request{Harness: "codex", Repo: "octo/hello", Model: "m"})
	g.Expect(err).NotTo(HaveOccurred())
	spec.CatalogDigest = ""
	g.Expect(spec).To(Equal(run.Spec{
		Harness: "codex", Sandbox: "default", SandboxOpen: true, Image: "agent:1", Repo: "octo/hello", Model: "m", Setup: []string{"make tools"},
		Instructions: "Be brief.", Resources: run.Resources{CPUs: 0.5, MemoryMB: 512, PIDs: 200},
		Network: run.Network{Policy: "registry", Allow: []string{"registry.example"}},
		Limits:  run.Limits{MaxAgentSteps: 3, TokenBudget: 4, CostUSD: 0.5, TTLSeconds: 6}, Guard: "block",
	}))
	_, err = c.Resolve(Request{Harness: "gpt-shell"})
	g.Expect(err).To(MatchError(ContainSubstring("unknown harness")))
	_, err = c.Resolve(Request{Harness: "codex", Sandbox: "nope"})
	g.Expect(err).To(MatchError(ContainSubstring("unknown sandbox")))
}

func TestOwnFilesReplaceShippedOnes(t *testing.T) {
	g := NewWithT(t)
	own := write(t, map[string]string{
		"sandboxes/tools.yaml":                     strings.Replace(valid, "registry", "package-registries", 1),
		"network-policies/package-registries.yaml": "allow: [mirror.example]",
		".git/config":                              "", "README.md": "", "sandboxes/.DS_Store": "",
	})
	c, err := Load(shipped, own)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.Names()).To(Equal([]string{"browser", "default", "explore", "tools"}))
	g.Expect(c.Files()).To(Equal([]string{
		filepath.Join(shipped, "sandboxes/browser.yaml"), filepath.Join(own, "sandboxes/default.yaml"),
		filepath.Join(shipped, "sandboxes/explore.yaml"), filepath.Join(own, "sandboxes/tools.yaml"),
		filepath.Join(shipped, "network-policies/browser.yaml"), filepath.Join(shipped, "network-policies/go@1.yaml"),
		filepath.Join(shipped, "network-policies/npm@1.yaml"), filepath.Join(own, "network-policies/package-registries.yaml"),
		filepath.Join(shipped, "network-policies/python@1.yaml"), filepath.Join(own, "network-policies/registry.yaml"),
	}))
	spec, err := c.Resolve(Request{Harness: "codex"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(spec.Image).To(Equal("agent:1"), "replaced as a whole")
	spec, err = c.Resolve(Request{Harness: "codex", Sandbox: "tools"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(spec.Network.Allow).To(Equal([]string{"mirror.example"}))

	before, err := Load(shipped)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.digest).NotTo(Equal(before.digest))
}

func TestLoadNamesTheFileAndTheField(t *testing.T) {
	sandbox := func(old, new string) map[string]string {
		if !strings.Contains(valid, old) {
			t.Fatalf("%q is not in the valid file", old)
		}
		return map[string]string{"sandboxes/x.yaml": strings.Replace(valid, old, new, 1)}
	}
	const x = "sandboxes/x.yaml: "
	for name, c := range map[string]struct {
		files map[string]string
		says  []string
	}{
		"unknown policy": {sandbox("registry", "regsitry"), []string{x + `line 3: network_policy: there is no network policy "regsitry", only: registry`}},
		"several problems": {sandbox("guard: block\nlimits: { max_agent_steps: 3, token_budget: 4,", "gaurd: block\nlimits: { token_budget: four,"), []string{
			x + "line 5: gaurd: unknown key, expected one of: image, setup, ", x + "line 6: limits.token_budget: must be a whole number",
			x + "line 6: limits.max_agent_steps: is required", x + "line 1: guard: is required"}},
		"runtime":       {sandbox("guard", "runtime: runc\nguard"), []string{x + "line 5: runtime: unknown key: the runtime is the same for all sandboxes and is set with TERRARIUM_SANDBOX_RUNTIME"}},
		"twice":         {sandbox("guard: block", "guard: block\nguard: off"), []string{x + "line 6: guard: is set twice"}},
		"merge key":     {sandbox("guard: block", "guard: block\n<<: { guard: off }"), []string{x + "line 6: <<: unknown key"}},
		"two documents": {sandbox("instructions", "---\ninstructions"), []string{x + "expected exactly one YAML document"}},
		"empty file":    {map[string]string{"sandboxes/x.yaml": "# nothing\n"}, []string{x + "the file is empty"}},
		"not YAML":      {map[string]string{"sandboxes/x.yaml": "image: [\n"}, []string{x + "yaml: line "}},
		"a list":        {map[string]string{"sandboxes/x.yaml": "- image\n"}, []string{x + "line 1: must be a mapping with keys"}},
		"host in a policy": {map[string]string{"network-policies/p.yaml": "allow:\n  - a.example\n  - B.example\n"}, []string{
			`network-policies/p.yaml: line 3: allow[1]: "B.example" is not a full host name in lower case`}},
		"unknown key in a policy": {map[string]string{"network-policies/p.yaml": "alow: [a.example]\n"}, []string{"line 1: alow: unknown key, expected one of: extends, allow, deny"}},
		"GitHub in a policy": {map[string]string{"network-policies/p.yaml": "allow:\n  - api.github.com\ndeny: [github.com]\n"}, []string{
			"network-policies/p.yaml: line 2: allow[0]: api.github.com would get around the gateway"}},
		"unknown extends": {map[string]string{"network-policies/p.yaml": "extends:\n  - registry\n  - npm\n"}, []string{
			`network-policies/p.yaml: line 3: extends[1]: there is no network policy "npm", only: p, registry`}},
		"extends itself": {map[string]string{"network-policies/p.yaml": "extends: [p]\n"}, []string{
			`network-policies/p.yaml: line 1: extends[0]: is a cycle: p -> p`}},
		"cycle": {map[string]string{"network-policies/a.yaml": "extends: [b]", "network-policies/b.yaml": "allow: []\nextends: [registry, c]",
			"network-policies/c.yaml": "extends: [a]", "network-policies/outside.yaml": "extends: [a]"}, []string{
			`a.yaml: line 1: extends[0]: is a cycle: a -> b -> c -> a`,
			`b.yaml: line 2: extends[1]: is a cycle: b -> c -> a -> b`,
			`c.yaml: line 1: extends[0]: is a cycle: c -> a -> b -> c`}},
		"misnamed":        {map[string]string{"sandboxes/My box.yaml": valid, "network-policies/p.yml": "allow: []"}, []string{"sandboxes/My box.yaml: expected", "network-policies/p.yml: expected"}},
		"wrong directory": {map[string]string{"network_policies/p.yaml": "allow: []", "x.yaml": valid}, []string{"network_policies: not expected here", "/x.yaml: not expected here"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			dir := write(t, c.files)
			_, err := Load(dir)
			g.Expect(err).To(HaveOccurred())
			for _, want := range c.says {
				g.Expect(err.Error()).To(ContainSubstring(want))
			}
			g.Expect(strings.Count(err.Error(), "\n")).To(Equal(len(c.says)-1), "%s", err)
			g.Expect(err.Error()).To(ContainSubstring(dir))
		})
	}
}

func TestLoadRequiresDefault(t *testing.T) {
	g := NewWithT(t)
	dir := write(t, nil)
	g.Expect(os.Rename(filepath.Join(dir, "sandboxes/default.yaml"), filepath.Join(dir, "sandboxes/other.yaml"))).To(Succeed())
	_, err := Load(dir)
	g.Expect(err).To(MatchError(ContainSubstring(`default.yaml: the sandbox "default" is required`)))
	_, err = Load(filepath.Join(dir, "missing"))
	g.Expect(err).To(MatchError(os.ErrNotExist))
}
