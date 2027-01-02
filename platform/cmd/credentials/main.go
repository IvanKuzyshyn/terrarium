// Command credentials stores the credentials that Terrarium uses in the macOS keychain: the Anthropic
// and OpenAI API keys, the GitHub token or App, and the secrets of triggers. It runs on the host, never in a
// container, because it needs the keychain.
package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"terrarium/internal/gateway"
)

const (
	anthropicKeychain   = "terrarium-anthropic-api-key"
	openaiKeychain      = "terrarium-openai-api-key"
	githubKeychain      = "terrarium-github"
	githubAppIDKeychain = "terrarium-github-app-client-id"
	// As base64, because the key has several lines.
	githubAppKeychain = "terrarium-github-app-private-key"
	// Followed by the name that trigger files use. `mise run up` looks for the same.
	triggerKeychain = "terrarium-trigger-"

	anthropicKeysURL = "https://platform.claude.com/settings/keys"
	openaiKeysURL    = "https://platform.openai.com/api-keys"
	githubPATURL     = "https://github.com/settings/personal-access-tokens/new"
)

type tool struct {
	name     string
	keychain string // empty if setup asks for it
	selected bool   // preselected in the menu
	setup    func() error
}

func main() {
	cmd := &cobra.Command{
		Use:   "credentials",
		Short: "Store the API keys and GitHub credentials that Terrarium uses, and the secrets of triggers",
		Long: "Pick what to configure. Everything is stored in the macOS keychain:\n" +
			"  Anthropic  API key for Claude Code, as " + anthropicKeychain + "\n" +
			"  OpenAI     API key for Codex (experimental, optional), as " + openaiKeychain + "\n" +
			"  GitHub     fine-grained token for pushes and pull requests (optional), as " + githubKeychain + "\n" +
			"  GitHub App private key and client ID of an app that runs are started with by mentions (optional), as\n" +
			"             " + githubAppKeychain + " and " + githubAppIDKeychain + "\n" +
			"  Trigger    secret with which senders prove who they are, as " + triggerKeychain + "<name>\n" +
			"Run on the host (mise run credentials); it needs a terminal and the macOS keychain.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         func(*cobra.Command, []string) error { return configure() },
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}

var errSetupFailed = errors.New("some credentials were not configured")

func configure() error {
	tools := []tool{
		{"Anthropic", anthropicKeychain, true, setupAnthropic},
		{"OpenAI (experimental)", openaiKeychain, false, setupOpenAI},
		{"GitHub", githubKeychain, true, setupGitHub},
		{"GitHub App", githubAppKeychain, false, setupGitHubApp},
		{"Secret of a trigger", "", false, setupTrigger},
	}
	var options []huh.Option[int]
	for i, t := range tools {
		options = append(options, huh.NewOption(t.name, i).Selected(t.selected))
	}
	var selected []int
	if err := huh.NewMultiSelect[int]().
		Title("Configure credentials for").
		Options(options...).
		Value(&selected).
		Run(); err != nil {
		return err
	}

	failed := false
	for _, i := range selected {
		t := tools[i]
		fmt.Printf("\n== %s ==\n", t.name)
		if t.keychain != "" && keychainHas(t.keychain) {
			again := false
			if err := huh.NewConfirm().Title(t.name + " is already configured. Set it up again?").Value(&again).Run(); err != nil {
				return err
			}
			if !again {
				continue
			}
		}
		if err := t.setup(); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", t.name, err)
			failed = true
			continue
		}
		fmt.Printf("%s configured.\n", t.name)
	}
	if failed {
		return errSetupFailed
	}
	return nil
}

func setupAnthropic() error {
	fmt.Printf("Create a key at %s\n", anthropicKeysURL)
	key, err := askSecret("Paste the Anthropic API key")
	if err != nil {
		return err
	}
	// Subscription tokens (sk-ant-oat...) and admin keys (sk-ant-admin...) do not work here.
	if !strings.HasPrefix(key, "sk-ant-api") {
		return errors.New("not an Anthropic API key (expected sk-ant-api...)")
	}
	return keychainSet(anthropicKeychain, key)
}

func setupOpenAI() error {
	fmt.Printf("Create a key at %s\n", openaiKeysURL)
	key, err := askSecret("Paste the OpenAI API key")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(key, "sk-") || strings.HasPrefix(key, "sk-ant-") {
		return errors.New("not an OpenAI API key (expected sk-...)")
	}
	return keychainSet(openaiKeychain, key)
}

func setupGitHub() error {
	fmt.Printf("Create a fine-grained token at %s\n"+
		"  Repository access: only the repositories in TERRARIUM_GITHUB_REPOS\n"+
		"  Permissions:       Contents and Pull requests, read and write; nothing else\n"+
		"All users of this deployment act through this token.\n", githubPATURL)
	token, err := askSecret("Paste the GitHub token")
	if err != nil {
		return err
	}
	// The gh login's token and classic tokens reach every repository of the user, and often allow
	// changing workflows, which run with the repository's secrets.
	if !strings.HasPrefix(token, "github_pat_") {
		return errors.New("not a fine-grained GitHub token (expected github_pat_...)")
	}
	return keychainSet(githubKeychain, token)
}

func setupGitHubApp() error {
	fmt.Println("docs/github-app.md explains how to create the app. Its settings page has the client ID and makes private keys.")
	var id, path string
	if err := huh.NewInput().Title("Client ID of the app").Value(&id).Run(); err != nil {
		return err
	}
	if err := huh.NewInput().Title("Path of the private key that you downloaded (.pem)").Value(&path).Run(); err != nil {
		return err
	}
	id, path = strings.TrimSpace(id), strings.TrimSpace(path)
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, err := gateway.ParseGitHubApp(id, key); err != nil {
		return err
	}
	if err := keychainSet(githubAppIDKeychain, id); err != nil {
		return err
	}
	if err := keychainSet(githubAppKeychain, base64.StdEncoding.EncodeToString(key)); err != nil {
		return err
	}
	fmt.Printf("You can delete %s now.\n", path)
	return nil
}

func setupTrigger() error {
	var name string
	if err := huh.NewInput().Title("Name of the secret, as in the trigger file").Value(&name).Run(); err != nil {
		return err
	}
	if !triggerSecretName.MatchString(name) {
		return errors.New("expected a name of a-z 0-9 - _")
	}
	secret, err := askSecret("Paste the secret. The one stored under this name is replaced")
	if err != nil {
		return err
	}
	if len(secret) < 32 {
		return errors.New("too short, expected at least 32 characters, such as from `openssl rand -hex 32`")
	}
	return keychainSet(triggerKeychain+name, secret)
}

// The same names as in package catalog.
var triggerSecretName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func askSecret(title string) (string, error) {
	var v string
	err := huh.NewInput().Title(title).EchoMode(huh.EchoModePassword).Value(&v).Run()
	return strings.TrimSpace(v), err
}

func keychainHas(service string) bool {
	return exec.Command("security", "find-generic-password", "-a", os.Getenv("USER"), "-s", service).Run() == nil
}

// keychainSet passes the token on security's stdin rather than argv so it never shows up in the
// process list.
func keychainSet(service, token string) error {
	if strings.ContainsAny(token, " \"'\\\n") {
		return errors.New("token contains unexpected characters")
	}
	cmd := exec.Command("security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -a %s -s %s -w %s\n", os.Getenv("USER"), service, token))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain: %v: %s", err, out)
	}
	return nil
}
