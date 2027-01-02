package main

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/config"
	"terrarium/internal/testutil"
)

// Without an app, Compose mounts an empty file.
func TestGitHubAppIsOptional(t *testing.T) {
	g := NewWithT(t)
	dir := t.TempDir()
	empty, key := filepath.Join(dir, "empty"), filepath.Join(dir, "key")
	g.Expect(os.WriteFile(empty, nil, 0o600)).To(Succeed())
	g.Expect(os.WriteFile(key, testutil.NewGitHubApp(t).PEM(), 0o600)).To(Succeed())
	for _, file := range []string{empty, filepath.Join(dir, "missing")} {
		app, err := githubApp(config.Gateway{GitHubAppKeyFile: file})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(app).To(BeNil())
		_, err = githubApp(config.Gateway{GitHubAppKeyFile: file, GitHubAppClientID: "x"})
		g.Expect(err).To(MatchError("there is a client ID, but no private key"))
	}
	app, err := githubApp(config.Gateway{GitHubAppKeyFile: key, GitHubAppClientID: "x"})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(app).NotTo(BeNil())
}
