package harness

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

// Lines captured from the spikes (Claude Code 2.1.296, Codex 0.162.1), trimmed.
var (
	claudeInit    = `{"type":"system","subtype":"init","cwd":"/home/agent","session_id":"be35dd33-1b7b-415f-865d-7ad0fe2e22ab","tools":["Bash"]}`
	claudeMessage = `{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]},"session_id":"be35dd33"}`
	claudeResult  = `{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":3,"session_id":"be35dd33-1b7b-415f-865d-7ad0fe2e22ab","usage":{"input_tokens":4,"output_tokens":272,"cache_read_input_tokens":100,"cache_creation_input_tokens":10}}`
	claudeMaxTurn = `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":50,"session_id":"x","usage":{}}`
	codexThread   = `{"type":"thread.started","thread_id":"01a12548-5ca3-7e01-b3c4-f15ef9754926"}`
	codexMessage  = `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"41"}}`
	codexDone     = `{"type":"turn.completed","usage":{"input_tokens":22526,"cached_input_tokens":9600,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":0}}`
	codexFailed   = `{"type":"turn.failed","error":{"message":"Fatal error: boom"}}`
)

func TestParse(t *testing.T) {
	for name, c := range map[string]struct {
		harness, event string
		want           Update
	}{
		"claude init":      {run.HarnessClaude, claudeInit, Update{}},
		"claude message":   {run.HarnessClaude, claudeMessage, Update{Message: "ok"}},
		"claude result":    {run.HarnessClaude, claudeResult, Update{Message: "ok", Final: true}},
		"claude max turns": {run.HarnessClaude, claudeMaxTurn, Update{Final: true, Failed: true, Error: "error_max_turns"}},
		"codex thread":     {run.HarnessCodex, codexThread, Update{}},
		"codex message":    {run.HarnessCodex, codexMessage, Update{Message: "41"}},
		"codex done":       {run.HarnessCodex, codexDone, Update{Final: true}},
		"codex failed":     {run.HarnessCodex, codexFailed, Update{Final: true, Failed: true, Error: "Fatal error: boom"}},
	} {
		t.Run(name, func(t *testing.T) {
			NewWithT(t).Expect(Parse(c.harness, []byte(c.event))).To(Equal(c.want))
		})
	}
}

func TestArgv(t *testing.T) {
	g := NewWithT(t)
	spec := run.Spec{Harness: run.HarnessClaude, Limits: run.Limits{MaxAgentSteps: 5}}
	argv := Argv(spec, "-rf /")
	g.Expect(argv).To(ContainElements("--max-turns", "5"), "claude argv")
	g.Expect(argv[len(argv)-2:]).To(Equal([]string{"--", "-rf /"}), "claude argv")
	spec.Harness = run.HarnessCodex
	want := []string{"codex", "exec", "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "-rf /"}
	g.Expect(Argv(spec, "-rf /")).To(Equal(want), "codex argv")
}

func TestContainerEnvHasNoRealSecrets(t *testing.T) {
	g := NewWithT(t)
	env := ContainerEnv("sid", run.Spec{Harness: run.HarnessClaude}, Gateway{URL: "http://gateway:8080", ProxyHost: "gateway:3128"}, strings.Repeat("a", 64))
	g.Expect(env["ANTHROPIC_AUTH_TOKEN"]).To(HavePrefix("terrarium-"))
	g.Expect(env).To(HaveKeyWithValue("NO_PROXY", "gateway"))
	g.Expect(env).NotTo(HaveKey("OPENAI_API_KEY"), "placeholder for the other harness")
}

func TestCodexUsesAPIKeyPlaceholder(t *testing.T) {
	g := NewWithT(t)
	gw := Gateway{URL: "http://gateway:8080", ProxyHost: "gateway:3128"}
	spec := run.Spec{Harness: run.HarnessCodex}
	g.Expect(ContainerEnv("sid", spec, gw, strings.Repeat("a", 64))["OPENAI_API_KEY"]).To(HavePrefix("terrarium-"))
	files := SetupFiles("sid", spec, gw)
	g.Expect(files).To(HaveLen(2), "only AGENTS.md and config.toml; no auth.json")
	g.Expect(files[1].Path).To(Equal(Home + "/.codex/config.toml"))
	g.Expect(string(files[1].Data)).To(And(
		ContainSubstring(`base_url = "http://gateway:8080/openai"`),
		ContainSubstring(`env_key = "OPENAI_API_KEY"`),
		Not(ContainSubstring("requires_openai_auth")),
	))
}

func TestContainerEnvRoutesGitHubThroughGateway(t *testing.T) {
	g := NewWithT(t)
	secret := strings.Repeat("a", 64)
	gw := Gateway{URL: "http://gateway:8080", ProxyHost: "gateway:3128", GitName: "Ada", GitEmail: "ada@example.com"}
	env := ContainerEnv("sid", run.Spec{Harness: run.HarnessCodex, Repo: "octo/hello"}, gw, secret)
	github := "http://terrarium:" + secret + "@gateway:8080/github"
	g.Expect(env).To(HaveKeyWithValue("GIT_CONFIG_KEY_0", "url."+github+"/.insteadOf"), "git rewrite")
	g.Expect(env).To(HaveKeyWithValue("GIT_CONFIG_VALUE_0", "https://github.com/"), "git rewrite")
	g.Expect(env).To(HaveKeyWithValue("TERRARIUM_GITHUB_URL", github))
	g.Expect(env).To(HaveKeyWithValue("TERRARIUM_REPO", "octo/hello"))
	g.Expect(env).To(HaveKeyWithValue("TERRARIUM_BRANCH_PREFIX", "terrarium/sid/"))
	g.Expect(env).To(HaveKeyWithValue("GIT_AUTHOR_EMAIL", "ada@example.com"), "identity")
	g.Expect(env).To(HaveKeyWithValue("GIT_COMMITTER_NAME", "Ada"), "identity")
}

func TestSetupFilesPublishGuide(t *testing.T) {
	gw := Gateway{URL: "http://gateway:8080"}
	for harness, path := range map[string]string{run.HarnessClaude: Home + "/.claude/CLAUDE.md", run.HarnessCodex: Home + "/.codex/AGENTS.md"} {
		t.Run(harness, func(t *testing.T) {
			g := NewWithT(t)
			files := SetupFiles("sid", run.Spec{Harness: harness, Repo: "octo/hello"}, gw)
			g.Expect(files).NotTo(BeEmpty())
			g.Expect(files[0].Path).To(Equal(path))
			g.Expect(string(files[0].Data)).To(ContainSubstring("terrarium/sid/"))
			files = SetupFiles("sid", run.Spec{Harness: harness}, gw)
			guide := string(files[0].Data)
			g.Expect(files[0].Path).To(Equal(path), "without a repo")
			g.Expect(guide).To(ContainSubstring(OutcomeMarker), "without a repo")
			g.Expect(guide).NotTo(ContainSubstring("/pulls"), "without a repo")
		})
	}
}

func TestReportedFailure(t *testing.T) {
	cases := []struct {
		reply, reason string
		failed        bool
	}{
		{"Done.", "", false},
		{"", "", false},
		{"I could not reach it.\n\nTERRARIUM_OUTCOME: failed - wttr.in is not reachable\n", "wttr.in is not reachable", true},
		{"TERRARIUM_OUTCOME: failed: denied", "denied", true},
		{"Sorry.\nTERRARIUM_OUTCOME: failed", "no reason given", true},
		// Only the last line counts: quoting the marker mid-reply is not a failure.
		{"Use TERRARIUM_OUTCOME: failed when stuck.\nAll good.", "", false},
	}
	for _, c := range cases {
		t.Run(c.reply, func(t *testing.T) {
			g := NewWithT(t)
			reason, failed := ReportedFailure(c.reply)
			g.Expect(reason).To(Equal(c.reason))
			g.Expect(failed).To(Equal(c.failed))
		})
	}
}
