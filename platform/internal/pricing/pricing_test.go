package pricing

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
)

func TestCost(t *testing.T) {
	g := NewWithT(t)
	tbl, err := Load(filepath.Join("..", "..", "config", "pricing.yaml"))
	g.Expect(err).NotTo(HaveOccurred())
	cases := []struct {
		model  string
		u      Usage
		want   float64
		priced bool
	}{
		// 1M input at $2 + 1M output at $10
		{"claude-sonnet-5-5", Usage{Input: 1e6, Output: 1e6}, 12, true},
		// Claude Code alias suffix and a dated id resolve to the base entry
		{"claude-sonnet-5-5[1m]", Usage{CacheRead: 1e6}, 0.10, true},
		{"claude-haiku-4-5-20251001", Usage{Output: 1e6}, 5, true},
		{"gpt-5.5-2026-04-23", Usage{Output: 1e5}, 3, true},
		{"claude-opus-5-6", Usage{CacheWrite: 1e6}, 5, true},
		{"claude-opus-5-6", Usage{CacheWrite1h: 1e6}, 8, true},
		{"claude-haiku-5-5", Usage{CacheWrite1h: 1e6}, 1, true},
		// long-context tier applies to the whole request above the threshold
		{"gpt-6.1-sol", Usage{Input: 100000, CacheRead: 200000, Output: 1000}, (100000*4.0 + 200000*0.20 + 1000*15.0) / 1e6, true},
		{"gpt-6.1-sol", Usage{Input: 100000, Output: 1000}, (100000*2.0 + 1000*10.0) / 1e6, true},
		{"some-unknown-model", Usage{Input: 1}, 0, false},
		// Sharing a prefix with a priced model is not enough: these are other models.
		{"claude-opus-55", Usage{Input: 1}, 0, false},
		{"claude-opus-5-7", Usage{Input: 1}, 0, false},
		{"claude-opus-5-7-20270101", Usage{Input: 1}, 0, false},
		{"gpt-5.5-pro", Usage{Input: 1}, 0, false},
		{"", Usage{Input: 1}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.model, func(t *testing.T) {
			g := NewWithT(t)
			got, ok := tbl.Cost(c.model, c.u)
			g.Expect(ok).To(Equal(c.priced))
			g.Expect(got).To(BeNumerically("~", c.want, 1e-9))
		})
	}
}

func TestLoadIsStrict(t *testing.T) {
	const rates = "input: 1, output: 1, cache_write: 1, cache_read: 1"
	for name, c := range map[string]struct{ content, want string }{
		"misspelled rate":      {"models:\n  m: { input: 1, outptu: 1, cache_write: 1, cache_read: 1 }\n", "field outptu not found"},
		"missing rate":         {"models:\n  m: { input: 1, cache_write: 1, cache_read: 1 }\n", "output"},
		"zero rate":            {"models:\n  m: { input: 1, output: 0, cache_write: 1, cache_read: 1 }\n", "positive"},
		"misspelled long rate": {"models:\n  m: { " + rates + ", long: { above: 1, inptu: 1, output: 1, cache_write: 1, cache_read: 1 } }\n", "field inptu not found"},
		"missing long rate":    {"models:\n  m: { " + rates + ", long: { above: 1, input: 1, output: 1, cache_read: 1 } }\n", "cache_write"},
		"missing threshold":    {"models:\n  m: { " + rates + ", long: { " + rates + " } }\n", "above"},
		"unknown top key":      {"model:\n  m: { " + rates + " }\n", "field model not found"},
		"second document":      {"models:\n  m: { " + rates + " }\n---\nmodels: {}\n", "one YAML document"},
		"empty file":           {"", "no models"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			p := filepath.Join(t.TempDir(), "pricing.yaml")
			g.Expect(os.WriteFile(p, []byte(c.content), 0o600)).To(Succeed())
			_, err := Load(p)
			g.Expect(err).To(MatchError(And(ContainSubstring(p), ContainSubstring(c.want))))
		})
	}
}
