// Package harness knows how to run Claude Code or Codex once inside a sandbox and how to read their
// JSON event streams.
package harness

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"terrarium/internal/credentials"
	"terrarium/internal/run"
)

const (
	Home    = "/home/agent"
	WorkDir = Home + "/work"
)

// Gateway is how a sandbox reaches the gateway.
type Gateway struct {
	URL       string // e.g. http://gateway:8080
	ProxyHost string // e.g. gateway:3128
	// Commit identity for work pushed through the gateway's GitHub route; empty leaves git's default.
	GitName  string
	GitEmail string
}

// GitHubURL is the sandbox's base URL for the gateway's /github/ route, carrying the placeholder
// credential git and pull-request API calls authenticate with.
func GitHubURL(gw Gateway, secret string) string {
	u, err := url.Parse(gw.URL)
	if err != nil {
		return ""
	}
	u.User = url.UserPassword(credentials.ProxyUser, secret)
	u.Path = strings.TrimSuffix(u.Path, "/") + "/github"
	return u.String()
}

// ContainerEnv is set once at sandbox creation. It holds placeholders only.
func ContainerEnv(runID string, spec run.Spec, gw Gateway, secret string) map[string]string {
	proxy := credentials.ProxyURL(gw.ProxyHost, secret)
	proxyHost, _, _ := strings.Cut(gw.ProxyHost, ":")
	github := GitHubURL(gw, secret)
	env := map[string]string{
		"HTTPS_PROXY": proxy, "https_proxy": proxy,
		"HTTP_PROXY": proxy, "http_proxy": proxy,
		"NO_PROXY": proxyHost, "no_proxy": proxyHost,
		"HOME": Home,
		// Every github.com remote goes through the gateway, which holds the GitHub token.
		"GIT_CONFIG_COUNT":        "1",
		"GIT_CONFIG_KEY_0":        "url." + github + "/.insteadOf",
		"GIT_CONFIG_VALUE_0":      "https://github.com/",
		"TERRARIUM_GITHUB_URL":    github,
		"TERRARIUM_REPO":          spec.Repo,
		"TERRARIUM_BRANCH_PREFIX": run.BranchPrefix(runID),
	}
	if gw.GitName != "" && gw.GitEmail != "" {
		env["GIT_AUTHOR_NAME"], env["GIT_COMMITTER_NAME"] = gw.GitName, gw.GitName
		env["GIT_AUTHOR_EMAIL"], env["GIT_COMMITTER_EMAIL"] = gw.GitEmail, gw.GitEmail
	}
	switch spec.Harness {
	case run.HarnessClaude:
		// Sent as a bearer token. ANTHROPIC_API_KEY would be sent as x-api-key, which the gateway
		// does not read.
		env["ANTHROPIC_AUTH_TOKEN"] = credentials.Placeholder(secret)
		env["ANTHROPIC_BASE_URL"] = gw.URL + "/anthropic"
		env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	case run.HarnessCodex:
		env["OPENAI_API_KEY"] = credentials.Placeholder(secret) // named by env_key in config.toml
	}
	return env
}

// File is written into the sandbox before the agent starts.
type File struct {
	Path string
	Data []byte
	Mode uint32
}

// OutcomeMarker starts the line an agent ends its final reply with when it could not complete
// the task. A harness exits normally either way, so this is the only failure signal for it.
const OutcomeMarker = "TERRARIUM_OUTCOME: failed"

const outcomeGuide = `# Reporting the outcome

If you could not complete the task (for example a host is unreachable, access is denied, or
required information is unavailable), make the last line of your final reply exactly:

` + OutcomeMarker + ` - <one-line reason>

Do not add this line when the task is done.
`

// ReportedFailure returns the reason if the last non-empty line of a final reply is the outcome
// marker.
func ReportedFailure(reply string) (reason string, failed bool) {
	trimmed := strings.TrimRight(reply, " \t\r\n")
	last := strings.TrimSpace(trimmed[strings.LastIndex(trimmed, "\n")+1:])
	after, ok := strings.CutPrefix(last, OutcomeMarker)
	if !ok {
		return "", false
	}
	return cmp.Or(strings.TrimSpace(strings.TrimLeft(after, " -–—:")), "no reason given"), true
}

// agentGuide is the harness's user-level memory file (CLAUDE.md / AGENTS.md): how to report a
// failed task and, for runs with a repository, how to publish work within what the gateway
// allows.
func agentGuide(spec run.Spec, runID string) string {
	if spec.Repo == "" {
		return outcomeGuide
	}
	return outcomeGuide + fmt.Sprintf(`
# Publishing changes

Only when the user asks you to push or open a pull request:

1. Commit on the branch you were asked to use if it already exists on origin; otherwise create
   one named %s<short-slug> (new branches with other names are rejected). Branches cannot be
   deleted.
2. git push -u origin <branch>
3. Open the pull request with the GitHub REST API through the platform gateway (the gh CLI is
   not installed here):

   jq -n --arg title "<title>" --arg body "<body>" --arg head "<branch>" --arg base "<base branch>" \
     '{title: $title, body: $body, head: $head, base: $base, draft: true}' |
     curl -sS --fail-with-body -X POST -H 'Accept: application/vnd.github+json' \
       --data-binary @- "$TERRARIUM_GITHUB_URL/api/repos/$TERRARIUM_REPO/pulls"

   Set draft to false for a pull request that is ready for review. The response's html_url is
   the pull request's address.

Only %s is reachable, and on GitHub's API only creating pull requests (POST .../pulls);
other repositories and endpoints are rejected.
`, run.BranchPrefix(runID), spec.Repo)
}

// SetupFiles returns harness configuration files.
func SetupFiles(runID string, spec run.Spec, gw Gateway) []File {
	path := Home + "/.claude/CLAUDE.md"
	if spec.Harness == run.HarnessCodex {
		path = Home + "/.codex/AGENTS.md"
	}
	files := []File{{Path: path, Data: []byte(agentGuide(spec, runID)), Mode: 0o644}}
	if spec.Harness != run.HarnessCodex {
		return files
	}
	// Custom provider instead of the built-in "openai": plain HTTP SSE, and the key comes from the
	// environment. Plugins and apps call chatgpt.com, which the egress proxy refuses. Web search runs
	// on OpenAI's side, past the egress allowlist, and is billed per call, which the gateway cannot
	// count.
	cfg := fmt.Sprintf(`model_provider = "terrarium"
web_search = "disabled"

[model_providers.terrarium]
name = "terrarium"
base_url = %q
wire_api = "responses"
env_key = "OPENAI_API_KEY"

[features]
apps = false
plugins = false

[analytics]
enabled = false

[otel]
metrics_exporter = "none"
`, gw.URL+"/openai")
	return append(files, File{Path: Home + "/.codex/config.toml", Data: []byte(cfg), Mode: 0o600})
}

// Argv builds the agent's command.
func Argv(spec run.Spec, prompt string) []string {
	switch spec.Harness {
	case run.HarnessClaude:
		argv := []string{"claude", "-p",
			"--output-format", "stream-json", "--verbose",
			"--permission-mode", "bypassPermissions"}
		if spec.Limits.MaxAgentSteps > 0 {
			argv = append(argv, "--max-turns", strconv.Itoa(spec.Limits.MaxAgentSteps))
		}
		if spec.Model != "" {
			argv = append(argv, "--model", spec.Model)
		}
		if spec.Instructions != "" {
			argv = append(argv, "--append-system-prompt", spec.Instructions)
		}
		// "--" stops option parsing so a prompt starting with "-" stays a prompt.
		return append(argv, "--", prompt)
	case run.HarnessCodex:
		argv := []string{"codex", "exec", "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check"}
		if spec.Model != "" {
			argv = append(argv, "-m", spec.Model)
		}
		// "--" stops option parsing so a prompt starting with "-" stays a prompt.
		return append(argv, "--", prompt)
	}
	return nil
}

// Update is what one event line says about the outcome.
type Update struct {
	Message string // latest assistant message text, if any
	Final   bool   // the agent reported its outcome
	Failed  bool
	Error   string
}

// Parse reads one event, a JSON object.
func Parse(harnessName string, event []byte) Update {
	switch harnessName {
	case run.HarnessClaude:
		return parseClaude(event)
	case run.HarnessCodex:
		return parseCodex(event)
	}
	return Update{}
}

func parseClaude(line []byte) Update {
	var e struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &e)
	var u Update
	switch e.Type {
	case "assistant":
		var parts []string
		for _, c := range e.Message.Content {
			if c.Type == "text" && c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		u.Message = strings.Join(parts, "\n")
	case "result":
		u.Final = true
		if e.IsError || e.Subtype != "success" {
			u.Failed = true
			u.Error = e.Subtype
			if e.Result != "" {
				u.Error += ": " + e.Result
			}
		} else {
			u.Message = e.Result
		}
	}
	return u
}

func parseCodex(line []byte) Update {
	var e struct {
		Type string `json:"type"`
		Item struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"item"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(line, &e)
	var u Update
	switch e.Type {
	case "item.completed":
		if e.Item.Type == "agent_message" {
			u.Message = e.Item.Text
		}
	case "turn.completed":
		u.Final = true
	case "turn.failed":
		u.Final = true
		u.Failed = true
		u.Error = e.Error.Message
	}
	return u
}
