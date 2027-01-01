package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

func TestStopHook(t *testing.T) {
	g := NewWithT(t)
	path := filepath.Join(t.TempDir(), "result.json")
	hook := func(in string) string {
		var out bytes.Buffer
		cmd := rootCmd(path)
		cmd.SetArgs([]string{"stop-hook"})
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(&out)
		g.Expect(cmd.Execute()).To(Succeed())
		return out.String()
	}
	g.Expect(hook(`{"stop_hook_active":false}`)).To(And(ContainSubstring(`"decision":"block"`), ContainSubstring("needs_input")))
	g.Expect(hook(`{"stop_hook_active":true}`)).To(BeEmpty(), "asked only once")
	g.Expect(os.WriteFile(path, []byte("{}"), 0o600)).To(Succeed())
	g.Expect(hook(`{"stop_hook_active":false}`)).To(BeEmpty(), "submitted")
}

func TestSubmit(t *testing.T) {
	g := NewWithT(t)
	path := filepath.Join(t.TempDir(), "sub", "result.json")
	submit := func(in string) (string, error) {
		var out bytes.Buffer
		cmd := rootCmd(path)
		cmd.SetArgs([]string{})
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.String(), err
	}
	const first, second = `{"status":"needs_input","summary":"Which one?"}`, `{"status":"succeeded","summary":"s","pull_request":{"number":12}}`

	t.Setenv("TERRARIUM_REPO", "")
	out, err := submit(second)
	g.Expect(err).To(HaveOccurred())
	g.Expect(out).To(And(ContainSubstring("the result was rejected: pull_request is not possible"), ContainSubstring("submit it again")))
	g.Expect(path).NotTo(BeAnExistingFile())

	out, err = submit(first)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(ContainSubstring("accepted, status needs_input"))
	_, err = submit("{}")
	g.Expect(err).To(HaveOccurred())
	g.Expect(os.ReadFile(path)).To(BeEquivalentTo(first), "a rejected result does not replace an accepted one")

	t.Setenv("TERRARIUM_REPO", "octo/hello")
	_, err = submit(second)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(os.ReadFile(path)).To(BeEquivalentTo(second))
	g.Expect(os.ReadDir(filepath.Dir(path))).To(HaveLen(1), "no temporary files left")
}
