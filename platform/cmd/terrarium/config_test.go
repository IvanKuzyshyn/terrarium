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
	g.Expect(err).To(MatchError(HaveSuffix(`triggers/ci.yaml: line 1: source: there is no source "example", only: github, schedule, webhook`)))
}

func TestConfigTriggerSecrets(t *testing.T) {
	g := NewWithT(t)
	own := t.TempDir()
	t.Setenv("TERRARIUM_CONFIG_DIRS", "../../config,"+own)
	list := func() string {
		var out bytes.Buffer
		cmd := rootCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"config", "trigger-secrets"})
		g.Expect(cmd.Execute()).To(Succeed())
		return out.String()
	}
	g.Expect(os.Mkdir(filepath.Join(own, "triggers"), 0o700)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(own, "triggers", "nightly.yaml"), []byte(scheduled), 0o600)).To(Succeed())
	g.Expect(list()).To(BeEmpty(), "`mise run up` then starts no listener")
	for name, secret := range map[string]string{"a": "ci", "b": "alerts", "c": "ci"} {
		g.Expect(os.WriteFile(filepath.Join(own, "triggers", name+".yaml"),
			[]byte("source: webhook\nsecret: "+secret+"\nrun: { sandbox: default, harness: codex, prompt: x }"), 0o600)).To(Succeed())
	}
	g.Expect(list()).To(Equal("alerts\nci\n"))
}

func TestTriggerSecrets(t *testing.T) {
	g := NewWithT(t)
	g.Expect(triggerSecrets("ci=a+b/c==\nalerts=x\n\n")).To(And(HaveKeyWithValue("ci", "a+b/c=="), HaveKeyWithValue("alerts", "x")))
}

const scheduled = `source: schedule
schedule: { cron: "0 3 * * *" }
run: { sandbox: default, repo: octo/hello, harness: codex, prompt: x }`

// Without a trigger for it the listener does not even need its secret or the database.
func TestWebhookHasNothingToDoWithoutATrigger(t *testing.T) {
	g := NewWithT(t)
	t.Setenv("DATABASE_URL", "postgres://nowhere.invalid/x")
	own := t.TempDir()
	g.Expect(os.Mkdir(filepath.Join(own, "triggers"), 0o700)).To(Succeed())
	g.Expect(os.WriteFile(filepath.Join(own, "triggers", "nightly.yaml"), []byte(scheduled), 0o600)).To(Succeed())
	t.Setenv("TERRARIUM_CONFIG_DIRS", "../../config,"+own)
	g.Expect(runWebhook(t.Context())).To(Succeed())
}

func TestConfigCheckAnswersForAHost(t *testing.T) {
	g := NewWithT(t)
	own := t.TempDir()
	path := filepath.Join(own, "network-policies", "package-registries.yaml")
	g.Expect(os.Mkdir(filepath.Dir(path), 0o700)).To(Succeed())
	g.Expect(os.WriteFile(path, []byte("extends: [npm@1, python@1]\nallow: [docs.example]\ndeny:\n  - pypi.org\n"), 0o600)).To(Succeed())
	check := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := rootCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(append([]string{"config", "check", "../../config", own}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"--host", "docs.example"}, "Yes: sandbox default can reach docs.example on port 443.\n" +
			"Network policy: package-registries\n" +
			"Decided by: " + path + ": line 2: allow[0]\n"},
		{[]string{"--host", "pypi.org"}, "No: sandbox default cannot reach pypi.org.\n" +
			"Network policy: package-registries\n" +
			"Decided by: " + path + ": line 4: deny[0]\n" +
			"Without effect: ../../config/network-policies/python@1.yaml: line 5: allow[0]\n"},
		{[]string{"--host", "x.example"}, "No: sandbox default cannot reach x.example.\n" +
			"Network policy: package-registries\n" +
			"Decided by: no rule names this host, and only allowed hosts can be reached\n"},
		{[]string{"--host", "x.example", "--sandbox", "explore"}, "No: sandbox explore cannot reach x.example.\n" +
			"Network policy: none in ../../config/sandboxes/explore.yaml\n" +
			"Decided by: without a network policy no host can be reached\n"},
	} {
		out, err := check(c.args...)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(out).To(HavePrefix(c.says))
	}
	out, err := check("--host", "pypi.org", "--sandbox", "browser")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(And(HavePrefix("Yes: "), ContainSubstring("\nNote: Allowing it also opens some other sites")))
	out, err = check("--host", "github.com")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(And(HavePrefix("No: "), ContainSubstring("\nNote: git and pull requests do not use it")))

	for message, args := range map[string][]string{
		"is not a full host name":  {"--host", "https://pypi.org/simple"},
		`unknown sandbox "nope"`:   {"--host", "pypi.org", "--sandbox", "nope"},
		"--sandbox needs a --host": {"--sandbox", "explore"},
	} {
		_, err := check(args...)
		g.Expect(err).To(MatchError(ContainSubstring(message)))
	}
}

func TestConfigCheckOfARepository(t *testing.T) {
	g := NewWithT(t)
	dir := t.TempDir()
	path := filepath.Join(dir, ".terrarium.yaml")
	t.Setenv("TERRARIUM_CONFIG_DIRS", "/missing") // a repository's CI has no deployment
	check := func(content string, args ...string) (string, error) {
		g.Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		var out bytes.Buffer
		cmd := rootCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(append([]string{"config", "check", "--repository", path}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	g.Expect(check("sandbox: anything\ndeny: [a.example]")).To(Equal(path + " is valid.\n"))
	_, err := check("deny:\n  - A.example")
	g.Expect(err).To(MatchError(HavePrefix(path + ": line 2: deny[0]: ")))
	_, err = check("sandbox: browser", "../../config")
	g.Expect(err).To(MatchError(ContainSubstring("line 1: sandbox: \"browser\" is not a sandbox that repositories may choose here, only: none")))
	_, err = check("#" + string(make([]byte, 16<<10)))
	g.Expect(err).To(MatchError(ContainSubstring("of at most 16 KB")))
	_, err = check("{}", "--host", "a.example")
	g.Expect(err).To(HaveOccurred())

	g.Expect(os.Rename(path, filepath.Join(dir, "real"))).To(Succeed())
	g.Expect(os.Symlink("real", path)).To(Succeed())
	cmd := rootCmd()
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"config", "check", "--repository", path})
	g.Expect(cmd.Execute()).To(MatchError(ContainSubstring("must be a regular file")))
}
