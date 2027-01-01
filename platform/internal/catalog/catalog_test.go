package catalog

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
)

func TestResolveMergesPresetOverDefaults(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(filepath.Join("..", "..", "config", "presets.yaml"))
	g.Expect(err).NotTo(HaveOccurred())
	spec, err := c.Resolve(Request{Harness: "codex", Preset: "explore", Repo: "octo/hello"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(spec.Limits.TokenBudget).To(Equal(int64(500000)), "preset limits not applied")
	g.Expect(spec.Limits.MaxAgentSteps).To(Equal(30), "preset limits not applied")
	g.Expect(spec.Limits.TTLSeconds).To(Equal(1800), "default time limit")
	g.Expect(spec.Limits.CostUSD).To(Equal(2.0), "default cost limit")
	g.Expect(spec.Image).To(Equal("terrarium-agent:local"), "defaults not applied")
	g.Expect(spec.Network.Allow).NotTo(BeNil(), "preset allowlist should replace defaults")
	g.Expect(spec.Network.Allow).To(BeEmpty(), "preset allowlist should replace defaults")
	g.Expect(spec.CatalogDigest).NotTo(BeEmpty(), "missing digest")
}

func TestResolveRejectsUnknown(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(filepath.Join("..", "..", "config", "presets.yaml"))
	g.Expect(err).NotTo(HaveOccurred())
	_, err = c.Resolve(Request{Harness: "gpt-shell"})
	g.Expect(err).To(HaveOccurred(), "unknown harness accepted")
	_, err = c.Resolve(Request{Harness: "codex", Preset: "nope"})
	g.Expect(err).To(HaveOccurred(), "unknown preset accepted")
}

func TestLoadRequiresDefaultPreset(t *testing.T) {
	g := NewWithT(t)
	p := filepath.Join(t.TempDir(), "p.yaml")
	g.Expect(os.WriteFile(p, []byte("presets:\n  other: {}\n"), 0o600)).To(Succeed())
	_, err := Load(p)
	g.Expect(err).To(HaveOccurred(), "expected error without default preset")
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	for key, content := range map[string]string{
		"netwrok": "presets:\n  default: {}\n  explore:\n    netwrok: { allow: [] }\n",
		"alow":    "presets:\n  default: {}\n  explore:\n    network: { alow: [] }\n",
		"default": "default: {}\npresets:\n  default: {}\n",
	} {
		t.Run(key, func(t *testing.T) {
			g := NewWithT(t)
			p := filepath.Join(t.TempDir(), "p.yaml")
			g.Expect(os.WriteFile(p, []byte(content), 0o600)).To(Succeed())
			_, err := Load(p)
			g.Expect(err).To(MatchError(And(ContainSubstring(p), ContainSubstring("field "+key+" not found"))))
		})
	}
}

func TestLoadRejectsEmptyFile(t *testing.T) {
	g := NewWithT(t)
	p := filepath.Join(t.TempDir(), "p.yaml")
	g.Expect(os.WriteFile(p, nil, 0o600)).To(Succeed())
	_, err := Load(p)
	g.Expect(err).To(MatchError(And(ContainSubstring(p), ContainSubstring(`preset "default" is required`))))
}

func TestLoadRejectsMultipleDocuments(t *testing.T) {
	g := NewWithT(t)
	p := filepath.Join(t.TempDir(), "p.yaml")
	g.Expect(os.WriteFile(p, []byte("presets:\n  default: {}\n---\npresets:\n  explore: {}\n"), 0o600)).To(Succeed())
	_, err := Load(p)
	g.Expect(err).To(MatchError(And(ContainSubstring(p), ContainSubstring("one YAML document"))))
}

func TestResolveGuard(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(filepath.Join("..", "..", "config", "presets.yaml"))
	g.Expect(err).NotTo(HaveOccurred())
	spec, err := c.Resolve(Request{Harness: "codex"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(spec.Guard).To(Equal("monitor"), "default guard")

	p := filepath.Join(t.TempDir(), "p.yaml")
	g.Expect(os.WriteFile(p, []byte("defaults:\n  image: i\n  resources: { cpus: 1, memory_mb: 1, pids: 1 }\n  limits: { token_budget: 1, cost_usd: 0.5, ttl_seconds: 1 }\n  guard: monitor\npresets:\n  default: {}\n  strict: { guard: block }\n  bad: { guard: loud }\n"), 0o600)).To(Succeed())
	c, err = Load(p)
	g.Expect(err).NotTo(HaveOccurred())
	spec, err = c.Resolve(Request{Harness: "codex", Preset: "strict"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(spec.Guard).To(Equal("block"), "preset guard overrides default")
	g.Expect(spec.Limits.CostUSD).To(Equal(0.5), "cost limit from the file")
	_, err = c.Resolve(Request{Harness: "codex", Preset: "bad"})
	g.Expect(err).To(MatchError(ContainSubstring("guard")), "unknown guard mode accepted")
}

func TestResolveRequiresCostLimit(t *testing.T) {
	for _, cost := range []string{"", "cost_usd: 0,", "cost_usd: -1,", "cost_usd: .nan,"} {
		t.Run(cost, func(t *testing.T) {
			g := NewWithT(t)
			p := filepath.Join(t.TempDir(), "p.yaml")
			g.Expect(os.WriteFile(p, []byte("defaults:\n  image: i\n  resources: { cpus: 1, memory_mb: 1, pids: 1 }\n  limits: { "+cost+" token_budget: 1, ttl_seconds: 1 }\n  guard: monitor\npresets:\n  default: {}\n"), 0o600)).To(Succeed())
			c, err := Load(p)
			g.Expect(err).NotTo(HaveOccurred())
			_, err = c.Resolve(Request{Harness: "codex"})
			g.Expect(err).To(MatchError(ContainSubstring("cost_usd")))
		})
	}
}
