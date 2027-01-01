// Command credentials stores the credentials the gateway uses in the macOS keychain: the Anthropic
// and OpenAI API keys and the GitHub token. It runs on the host, never in a container, because it
// needs the keychain, the browser and gh.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
)

const (
	anthropicKeychain = "terrarium-anthropic-api-key"
	openaiKeychain    = "terrarium-openai-api-key"
	githubKeychain    = "terrarium-github"

	anthropicKeysURL = "https://platform.claude.com/settings/keys"
	openaiKeysURL    = "https://platform.openai.com/api-keys"
	githubPATURL     = "https://github.com/settings/personal-access-tokens/new"
)

type tool struct {
	name     string
	keychain string
	selected bool // preselected in the menu
	setup    func() error
}

func main() {
	cmd := &cobra.Command{
		Use:   "credentials",
		Short: "Store the API keys and GitHub token the Terrarium gateway uses",
		Long: "Pick what to configure. Everything is stored in the macOS keychain:\n" +
			"  Anthropic  API key for Claude Code, as " + anthropicKeychain + "\n" +
			"  OpenAI     API key for Codex (experimental, optional), as " + openaiKeychain + "\n" +
			"  GitHub     the gh login's token or a pasted fine-grained token (optional), as " + githubKeychain + "\n" +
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
		if keychainHas(t.keychain) {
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

// setupGitHub copies the gh login's token into the keychain; without gh it falls back to a pasted
// fine-grained personal access token.
func setupGitHub() error {
	var token string
	if _, err := exec.LookPath("gh"); err == nil {
		if exec.Command("gh", "auth", "status", "--hostname", "github.com").Run() != nil {
			if err := run(exec.Command("gh", "auth", "login", "--web", "--hostname", "github.com", "--git-protocol", "https")); err != nil {
				return err
			}
		}
		out, err := exec.Command("gh", "auth", "token", "--hostname", "github.com").Output()
		if err != nil {
			return fmt.Errorf("gh auth token: %w", err)
		}
		token = strings.TrimSpace(string(out))
	} else {
		fmt.Printf("gh is not installed. Create a fine-grained token with Contents and Pull requests\n"+
			"read/write for the repositories agents may use: %s\n", githubPATURL)
		_ = exec.Command("open", githubPATURL).Run()
		var err error
		if token, err = askSecret("Paste the GitHub token"); err != nil {
			return err
		}
	}
	if token == "" {
		return errors.New("empty token")
	}
	return keychainSet(githubKeychain, token)
}

func run(cmd *exec.Cmd) error {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(cmd.Args, " "), err)
	}
	return nil
}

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
