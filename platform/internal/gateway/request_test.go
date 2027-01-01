package gateway

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

func TestCheckRequestAllowsWhatTheAgentsSend(t *testing.T) {
	for name, c := range map[string]struct{ harness, body string }{
		// Shapes recorded from Claude Code 2.1.296 and Codex 0.162.1.
		"claude code": {run.HarnessClaude, `{"model":"m","metadata":{"user_id":"u"},"max_tokens":128000,"stream":true,
			"thinking":{"type":"adaptive","display":"updates"},"output_config":{"effort":"medium"},
			"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},
			"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],
			"tools":[{"name":"Bash","description":"d","input_schema":{"type":"object","properties":{"type":{"type":"string"}}}}],
			"messages":[{"role":"user","content":"hi"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"tool_use","id":"t","name":"Bash","input":{"tools":[{"type":"mcp"}]}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"tool_reference","tool_name":"x"}],"cache_control":{"type":"ephemeral","ttl":"1h"}}]},
				{"role":"system","content":"note"}]}`},
		"claude client tools": {run.HarnessClaude, `{"model":"m","speed":"standard","service_tier":"standard_only","tools":[
			{"type":"custom","name":"a"},{"type":"bash_20250124","name":"bash"},{"type":"text_editor_20250728","name":"e"},
			{"type":"memory_20250818","name":"memory"},{"type":"computer_toolset_20260801"}]}`},
		"claude late tools": {run.HarnessClaude, `{"model":"m","messages":[{"role":"system","content":[
			{"type":"tool_addition","tool":{"type":"tool_reference","name":"a"}},
			{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"b","input_schema":{}}}},
			{"type":"tool_removal","tool":{"type":"tool_reference","name":"a"}}]}]}`},
		"claude lone surrogate": {run.HarnessClaude, `{"model":"m","messages":[{"role":"user","content":"cut \ud83d"}]}`},
		"codex": {run.HarnessCodex, `{"model":"m","stream":true,"store":false,"tool_choice":"auto","parallel_tool_calls":true,
			"reasoning":{"effort":"medium"},"include":["reasoning.encrypted_content"],"prompt_cache_key":"k","text":{"verbosity":"low"},
			"client_metadata":{"a":"b"},"instructions":"i","service_tier":"default",
			"tools":[{"type":"function","name":"exec_command","parameters":{}},{"type":"custom","name":"apply_patch"},{"type":"tool_search","execution":"client"}],
			"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
				{"type":"function_call","call_id":"c","name":"exec_command","arguments":"{}"},
				{"type":"function_call_output","call_id":"c","output":"ok"}]}`},
		"codex tools as an input item": {run.HarnessCodex, `{"model":"m","input":[{"type":"additional_tools","role":"developer","tools":[
			{"type":"namespace","name":"functions","tools":[{"type":"function","name":"exec_command"},{"type":"custom","name":"apply_patch"}]}]},
			{"role":"user","content":"hi"}]}`},
		"codex text input": {run.HarnessCodex, `{"model":"m","input":"hi"}`},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			model, err := checkRequest(c.harness, []byte(c.body))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(model).To(Equal("m"))
		})
	}
}

func TestUnpricedRequestsAreRefused(t *testing.T) {
	st := newFakeStore()
	e := newEnv(t, st)
	claude := func(rest string) string { return `{"model":"claude-sonnet-5-5",` + rest + `}` }
	codex := func(rest string) string { return `{"model":"gpt-6.1-sol",` + rest + `}` }
	claudeTool := func(typ string) string {
		return claude(fmt.Sprintf(`"tools":[{"name":"ok"},{"type":%q,"name":"x"}]`, typ))
	}
	codexTool := func(tool string) string { return codex(`"tools":[{"type":"function"},` + tool + `]`) }
	type request struct{ name, harness, body, want string }
	cases := []request{
		{"unknown model", run.HarnessClaude, `{"model":"some-model"}`, "no price"},
		{"new version of a priced model", run.HarnessClaude, `{"model":"claude-opus-5-7"}`, "no price"},
		{"no model", run.HarnessClaude, `{}`, "no price"},
		{"unknown codex model", run.HarnessCodex, `{"model":"gpt-9"}`, "no price"},

		{"not JSON", run.HarnessClaude, "\x1f\x8b", "not a valid JSON object"},
		{"duplicate field", run.HarnessClaude, claude(`"tools":[{"type":"web_search_20260318"}],"tools":[]`), "not a valid JSON object"},
		{"duplicate field in a tool", run.HarnessClaude, claude(`"tools":[{"type":"web_search_20260318","type":"custom"}]`), "not a valid JSON object"},
		{"field in another case", run.HarnessClaude, claude(`"Tools":[]`), `"Tools"`},
		{"escaped field name", run.HarnessClaude, claude(`"mcp\u005fservers":[]`), `"mcp_servers"`},

		{"web search", run.HarnessClaude, claudeTool("web_search_20260318"), "web_search_20260318"},
		{"web fetch", run.HarnessClaude, claudeTool("web_fetch_20260318"), "web_fetch_20260318"},
		{"code execution", run.HarnessClaude, claudeTool("code_execution_20260521"), "code_execution_20260521"},
		{"advisor", run.HarnessClaude, claudeTool("advisor_20260301"), "advisor_20260301"},
		{"mcp toolset", run.HarnessClaude, claudeTool("mcp_toolset"), "mcp_toolset"},
		{"future tool", run.HarnessClaude, claudeTool("bash_cloud_20270101"), "bash_cloud_20270101"},
		{"mcp servers", run.HarnessClaude, claude(`"mcp_servers":[{"type":"url","url":"https://example.com"}]`), "mcp_servers"},
		{"container", run.HarnessClaude, claude(`"container":"c"`), "container"},
		{"fallback model", run.HarnessClaude, claude(`"fallbacks":"default"`), "fallbacks"},
		{"thread", run.HarnessClaude, claude(`"thread":{}`), "thread"},
		{"tool defined in a message", run.HarnessClaude, claude(`"messages":[{"role":"system","content":[{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"type":"web_search_20260318"}}}]}]`), "web_search_20260318"},
		{"unknown content block", run.HarnessClaude, claude(`"messages":[{"role":"user","content":[{"type":"container_upload"}]}]`), "container_upload"},
		{"server-side compaction", run.HarnessClaude, claude(`"context_management":{"edits":[{"type":"compact_20260112"}]}`), "compact_20260112"},
		{"fast mode", run.HarnessClaude, claude(`"speed":"fast"`), "fast"},
		{"claude priority tier", run.HarnessClaude, claude(`"service_tier":"auto"`), "service_tier"},
		{"US-only inference", run.HarnessClaude, claude(`"inference_geo":"us"`), "inference_geo"},

		{"codex web search", run.HarnessCodex, codexTool(`{"type":"web_search"}`), "web_search"},
		{"codex mcp", run.HarnessCodex, codexTool(`{"type":"mcp","server_url":"https://example.com"}`), "mcp"},
		{"codex code interpreter", run.HarnessCodex, codexTool(`{"type":"code_interpreter"}`), "code_interpreter"},
		{"codex hosted shell", run.HarnessCodex, codexTool(`{"type":"shell","environment":{"type":"container_auto"}}`), "shell"},
		{"codex hosted tool search", run.HarnessCodex, codexTool(`{"type":"tool_search"}`), "tool_search"},
		{"codex tool without a type", run.HarnessCodex, codexTool(`{}`), "not allowed"},
		{"codex tool in a namespace", run.HarnessCodex, codexTool(`{"type":"namespace","tools":[{"type":"image_generation"}]}`), "image_generation"},
		{"codex tool as an input item", run.HarnessCodex, codex(`"input":[{"type":"additional_tools","tools":[{"type":"web_search"}]}]`), "web_search"},
		{"codex tool in a configuration update", run.HarnessCodex, codex(`"input":[{"type":"configuration_update","tools":[{"type":"web_search"}]}]`), "web_search"},
		{"codex unknown input item", run.HarnessCodex, codex(`"input":[{"type":"mcp_approval_response"}]`), "mcp_approval_response"},
		{"codex background", run.HarnessCodex, codex(`"background":true`), "background"},
		{"codex stored prompt", run.HarnessCodex, codex(`"prompt":{"id":"p"}`), "prompt"},
		{"codex priority tier", run.HarnessCodex, codex(`"service_tier":"priority"`), "priority"},
		{"codex project tier", run.HarnessCodex, codex(`"service_tier":"auto"`), "auto"},
		{"codex 12-hour cache", run.HarnessCodex, codex(`"prompt_cache_options":{"ttl":"12h"}`), "prompt_cache_options"},
		{"codex 12-hour breakpoint", run.HarnessCodex, codex(`"input":[{"role":"user","content":[{"type":"input_text","prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}}]}]`), "prompt_cache_breakpoint"},
	}
	paths := map[string]string{run.HarnessClaude: "/anthropic/v1/messages", run.HarnessCodex: "/openai/responses"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := NewWithT(t)
			secret, id := st.add(c.harness, run.StatusRunning, 1000, 0)
			r := e.do("POST", paths[c.harness], bearer(secret), c.body)
			g.Expect(r.status).To(Equal(http.StatusBadRequest))
			g.Expect(r.body).To(ContainSubstring(jsonEscaped(c.want)))
			g.Expect(st.eventsFor(id)).To(HaveExactElements(HaveKeyWithValue("decision", "denied")))
		})
	}
	t.Run("count_tokens with a remote MCP server", func(t *testing.T) {
		secret, _ := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
		r := e.do("POST", "/anthropic/v1/messages/count_tokens", bearer(secret), claude(`"mcp_servers":[]`))
		NewWithT(t).Expect(r.status).To(Equal(http.StatusBadRequest))
	})
	NewWithT(t).Expect(e.upstreamN.Load()).To(BeZero(), "upstream calls")
}

// jsonEscaped is s as it appears inside the error's JSON string.
func jsonEscaped(s string) string {
	q := fmt.Sprintf("%q", s)
	return q[1 : len(q)-1]
}

// The dated id of a priced model is what Claude Code sends for some aliases.
func TestDatedModelIsForwarded(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	e.setAnthropic(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) })
	secret, _ := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0)
	g.Expect(e.do("POST", "/anthropic/v1/messages", bearer(secret), `{"model":"claude-haiku-4-5-20251001"}`).status).To(Equal(200))
}
