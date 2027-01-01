package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"terrarium/internal/run"
)

// A request is forwarded only if its usage report will cover everything it costs and all its tools
// run in the sandbox. Vendors keep adding paid options and server-side tools, so what follows lists
// what may pass. It is what the pinned Claude Code and Codex send, plus harmless neighbours.

// claudeFields leaves out, among others, mcp_servers, container (code execution), fallbacks (bills
// another model), thread (can hold tools of an earlier request) and inference_geo (surcharge).
var claudeFields = []string{"model", "max_tokens", "messages", "system", "tools", "tool_choice", "metadata",
	"stream", "stop_sequences", "temperature", "top_p", "top_k", "thinking", "output_config", "output_format",
	"context_management", "cache_control", "diagnostics", "service_tier", "speed"}

// codexFields leaves out, among others, background, prompt (a stored prompt can hold tools),
// conversation, previous_response_id and prompt_cache_options (12-hour cache writes).
var codexFields = []string{"model", "input", "instructions", "tools", "tool_choice", "parallel_tool_calls",
	"reasoning", "store", "stream", "stream_options", "include", "prompt_cache_key", "text",
	"client_metadata", "max_output_tokens", "service_tier"}

var claudeBlocks = []string{"text", "image", "document", "search_result", "thinking", "redacted_thinking",
	"tool_use", "tool_result", "tool_addition", "tool_removal"}

var codexItems = []string{"", "message", "agent_message", "reasoning", "function_call", "function_call_output",
	"custom_tool_call", "custom_tool_call_output", "local_shell_call", "local_shell_call_output",
	"tool_search_call", "tool_search_output", "additional_tools", "configuration_update",
	"compaction", "compaction_summary", "compaction_trigger", "context_compaction"}

// claudeClientTools are the tools Anthropic defines and the client runs.
var claudeClientTools = regexp.MustCompile(`^(bash|text_editor|memory|computer|computer_toolset|browser_toolset|wait)_\d{8}$`)

type tool struct {
	Type      string `json:"type"`
	Execution string `json:"execution"`
	Tools     []tool `json:"tools"`
}

// checkRequest returns an error if the request may not be forwarded, and its model otherwise.
func checkRequest(harness string, body []byte) (model string, err error) {
	// This package matches names exactly and rejects duplicates, as opposed to encoding/json. So the
	// vendor cannot read another value than the one checked here. Broken Unicode is left to the vendor.
	opts := jsontext.AllowInvalidUTF8(true)
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(body, &fields, opts); err != nil {
		return "", errors.New("request body is not a valid JSON object")
	}
	known := claudeFields
	if harness == run.HarnessCodex {
		known = codexFields
	}
	for name := range fields {
		if !slices.Contains(known, name) {
			return "", fmt.Errorf("request field %q is not allowed", name)
		}
	}
	var req struct {
		Model       string `json:"model"`
		ServiceTier string `json:"service_tier"`
		Speed       string `json:"speed"`
		Tools       []tool `json:"tools"`
		Context     struct {
			Edits []struct {
				Type string `json:"type"`
			} `json:"edits"`
		} `json:"context_management"`
		Messages []struct {
			Content jsontext.Value `json:"content"`
		} `json:"messages"`
		Input jsontext.Value `json:"input"`
	}
	if err := json.Unmarshal(body, &req, opts); err != nil {
		return "", errors.New("request body has an unexpected shape")
	}
	if harness == run.HarnessCodex {
		if req.ServiceTier != "" && req.ServiceTier != "default" {
			return "", fmt.Errorf("service_tier %q is not allowed", req.ServiceTier)
		}
		if err := checkCodexTools(req.Tools); err != nil {
			return "", err
		}
		return req.Model, checkCodexInput(req.Input, opts)
	}
	if req.ServiceTier != "" && req.ServiceTier != "standard_only" {
		return "", fmt.Errorf("service_tier %q is not allowed", req.ServiceTier)
	}
	if req.Speed != "" && req.Speed != "standard" {
		return "", fmt.Errorf("speed %q is not allowed", req.Speed)
	}
	for _, e := range req.Context.Edits {
		// Compaction is billed outside the usage totals.
		if e.Type != "clear_thinking_20251015" && e.Type != "clear_tool_uses_20250919" {
			return "", fmt.Errorf("context_management edit %q is not allowed", e.Type)
		}
	}
	for _, t := range req.Tools {
		if err := checkClaudeTool(t); err != nil {
			return "", err
		}
	}
	for _, m := range req.Messages {
		if err := checkClaudeContent(m.Content, opts); err != nil {
			return "", err
		}
	}
	return req.Model, nil
}

func checkClaudeTool(t tool) error {
	if t.Type == "" || t.Type == "custom" || claudeClientTools.MatchString(t.Type) {
		return nil
	}
	return fmt.Errorf("tool type %q is not allowed: only tools that run in the sandbox are", t.Type)
}

func checkClaudeContent(content jsontext.Value, opts json.Options) error {
	if content.Kind() != '[' {
		return nil // plain text
	}
	var blocks []struct {
		Type string `json:"type"`
		// A tool_addition block names a tool or defines a new one.
		Tool struct {
			Type       string `json:"type"`
			Definition tool   `json:"definition"`
		} `json:"tool"`
	}
	if err := json.Unmarshal(content, &blocks, opts); err != nil {
		return errors.New("message content has an unexpected shape")
	}
	for _, b := range blocks {
		if !slices.Contains(claudeBlocks, b.Type) {
			return fmt.Errorf("content block type %q is not allowed", b.Type)
		}
		if b.Type == "tool_addition" && b.Tool.Type != "tool_reference" && b.Tool.Type != "tool_definition" {
			return fmt.Errorf("tool_addition of type %q is not allowed", b.Tool.Type)
		}
		if err := checkClaudeTool(b.Tool.Definition); err != nil {
			return err
		}
	}
	return nil
}

func checkCodexTools(tools []tool) error {
	for _, t := range tools {
		switch {
		case t.Type == "function", t.Type == "custom", t.Type == "local_shell", t.Type == "apply_patch":
		case t.Type == "tool_search" && t.Execution == "client":
		case t.Type == "namespace":
			if err := checkCodexTools(t.Tools); err != nil {
				return err
			}
		default:
			return fmt.Errorf("tool type %q is not allowed: only tools that run in the sandbox are", t.Type)
		}
	}
	return nil
}

func checkCodexInput(input jsontext.Value, opts json.Options) error {
	if input.Kind() != '[' {
		return nil // plain text
	}
	var items []struct {
		Type string `json:"type"`
		// Codex declares the tools of newer models in an input item, not in the request's tools field.
		Tools   []tool         `json:"tools"`
		Content jsontext.Value `json:"content"`
		Output  jsontext.Value `json:"output"`
	}
	if err := json.Unmarshal(input, &items, opts); err != nil {
		return errors.New("input has an unexpected shape")
	}
	for _, it := range items {
		if !slices.Contains(codexItems, it.Type) {
			return fmt.Errorf("input item type %q is not allowed", it.Type)
		}
		if err := checkCodexTools(it.Tools); err != nil {
			return err
		}
		for _, parts := range []jsontext.Value{it.Content, it.Output} {
			if parts.Kind() != '[' {
				continue
			}
			var ps []struct {
				Breakpoint jsontext.Value `json:"prompt_cache_breakpoint"`
			}
			if err := json.Unmarshal(parts, &ps, opts); err != nil {
				return errors.New("input content has an unexpected shape")
			}
			for _, p := range ps {
				// It can ask for a 12-hour cache write, which the usage report does not tell apart.
				if p.Breakpoint != nil {
					return errors.New("prompt_cache_breakpoint is not allowed")
				}
			}
		}
	}
	return nil
}
