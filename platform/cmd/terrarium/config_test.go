package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
)

func TestConfigCheck(t *testing.T) {
	g := NewWithT(t)
	check := func(dirs ...string) (string, error) {
		var out bytes.Buffer
		cmd := rootCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(append([]string{"config", "check"}, dirs...))
		err := cmd.Execute()
		return out.String(), err
	}
	const shipped = "../../config"
	out, err := check(shipped)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(And(ContainSubstring("sandboxes/explore.yaml\n"), ContainSubstring("All files are valid.")))

	own := t.TempDir()
	t.Setenv("TERRARIUM_CONFIG_DIRS", shipped+","+own)
	g.Expect(check()).To(Equal(out))
	g.Expect(os.Mkdir(filepath.Join(own, "network-policies"), 0o700)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(own, "network-policies", "x.yaml"), []byte("allow: [X]"), 0o600)).To(Succeed())
	out, err = check()
	g.Expect(err).To(MatchError(ContainSubstring("x.yaml: line 1: allow[0]: ")))
	g.Expect(out).To(BeEmpty())
	g.Expect(os.RemoveAll(filepath.Join(own, "network-policies"))).To(Succeed())

	// The source of the guide must not work in a deployment.
	g.Expect(os.Mkdir(filepath.Join(own, "triggers"), 0o700)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(own, "triggers", "ci.yaml"),
		[]byte("source: example\nsecret: ci\nrun: { sandbox: default, harness: codex, prompt: x }"), 0o600)).To(Succeed())
	_, err = check()
	g.Expect(err).To(MatchError(HaveSuffix(`triggers/ci.yaml: source: there is no source "example": this version has none`)))
}
