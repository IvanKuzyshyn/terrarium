package catalog

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"terrarium/internal/run"
)

var update = flag.Bool("update", false, "write docs/schemas")

func schemaOf[T any](t *testing.T, title string) *jsonschema.Schema {
	t.Helper()
	zero := 0.0
	maxLength, promptLength, one := maxHost, maxTriggerPromptBytes, 1
	filterValue := &jsonschema.Schema{Types: []string{"string", "integer", "boolean"}}
	filterValues := &jsonschema.Schema{Type: "array", MinItems: &one, Items: filterValue}
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[text](): {Type: "string", Pattern: `\S`},
		reflect.TypeFor[host](): {Type: "string", Pattern: hostPattern.String(), MaxLength: &maxLength},
		reflect.TypeFor[allowedHost](): {Type: "string", Pattern: hostPattern.String(), MaxLength: &maxLength,
			Not: &jsonschema.Schema{Pattern: gitHubPattern.String()}},
		reflect.TypeFor[guard]():    {Type: "string", Enum: []any{run.GuardOff, run.GuardMonitor, run.GuardBlock}},
		reflect.TypeFor[quantity](): {Type: "number", ExclusiveMinimum: &zero},
		reflect.TypeFor[count]():    {Type: "integer", ExclusiveMinimum: &zero},

		reflect.TypeFor[secretName](): {Type: "string", Pattern: namePattern.String()},
		// Numbers out of range and unknown time zones are left to config check.
		reflect.TypeFor[cron]():        {Type: "string", Pattern: cronPattern.String()},
		reflect.TypeFor[timeZone]():    {Type: "string", Pattern: `\S`},
		reflect.TypeFor[mention]():     {Type: "string", Pattern: mentionPattern.String()},
		reflect.TypeFor[toggle]():      {Type: "boolean"},
		reflect.TypeFor[harnessName](): {Type: "string", Enum: []any{run.HarnessClaude, run.HarnessCodex}},
		reflect.TypeFor[prompt]():      {Type: "string", Pattern: `\S`, MaxLength: &promptLength},
		reflect.TypeFor[repo](): {Type: "string", Pattern: `^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`,
			Not: &jsonschema.Schema{Pattern: `(/\.{1,2}|\.git)$`}},
		reflect.TypeFor[Filter](): {Type: "object", PropertyNames: &jsonschema.Schema{Pattern: `^[^.]+(\.[^.]+)*$`},
			AdditionalProperties: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{filterValue, filterValues,
				{Type: "object", Properties: map[string]*jsonschema.Schema{"not_in": filterValues}, Required: []string{"not_in"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.Properties {
		if p.Items != nil { // For also allows null, as JSON does for a slice
			p.Type, p.Types = "array", nil
		}
	}
	// Editors support this version best, and the schemas need nothing newer.
	s.Schema, s.Title = "http://json-schema.org/draft-07/schema#", title
	return s
}

func schemas(t *testing.T) map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		sandboxDir:   schemaOf[sandboxFile](t, "Terrarium sandbox"),
		policyDir:    schemaOf[policyFile](t, "Terrarium network policy"),
		choicesFile:  schemaOf[choices](t, "What repositories may choose in Terrarium"),
		"repository": schemaOf[repositoryFile](t, "Terrarium config file of a repository"),
		triggerDir:   schemaOf[triggerFile](t, "Terrarium trigger"),
	}
}

func TestPublishedSchemasAreCurrent(t *testing.T) {
	g := NewWithT(t)
	for kind, file := range map[string]string{sandboxDir: "sandbox.json", policyDir: "network-policy.json",
		choicesFile: "repositories.json", "repository": "repository.json", triggerDir: "trigger.json"} {
		want, err := json.MarshalIndent(schemas(t)[kind], "", "  ")
		g.Expect(err).NotTo(HaveOccurred())
		path := filepath.Join("../../../docs/schemas", file)
		if *update {
			g.Expect(os.WriteFile(path, append(want, '\n'), 0o644)).To(Succeed())
		}
		got, err := os.ReadFile(path)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(string(got)).To(Equal(string(want)+"\n"), "run `go test ./internal/catalog -update` in platform/")
	}
}

// Editors and Terrarium must agree on every value.
func TestSchemasAgreeWithLoad(t *testing.T) {
	sandbox := func(old, new string) string {
		if !strings.Contains(valid, old) {
			t.Fatalf("%q is not in the valid file", old)
		}
		return strings.Replace(valid, old, new, 1)
	}
	trigger := func(old, new string) string {
		if !strings.Contains(validTrigger, old) {
			t.Fatalf("%q is not in the valid trigger", old)
		}
		return strings.Replace(validTrigger, old, new, 1)
	}
	scheduled := func(old, new string) string { return strings.Replace(validScheduled, old, new, 1) }
	type test struct {
		kind, content string
		ok            bool
	}
	tests := []test{
		{sandboxDir, valid, true},
		{sandboxDir, sandbox("setup: [make tools]\nnetwork_policy: registry\n", ""), true},
		{sandboxDir, sandbox("instructions: Be brief.\n", ""), true},
		{sandboxDir, sandbox("[make tools]", "[]"), true},
		{sandboxDir, sandbox("block", "off"), true},
		{sandboxDir, sandbox("image: agent:1\n", ""), false},
		{sandboxDir, sandbox("guard: block\n", ""), false},
		{sandboxDir, sandbox("cpus: 0.5, ", ""), false},
		{sandboxDir, sandbox("cost_usd: 0.5, ", ""), false},
		{sandboxDir, sandbox("agent:1", `" "`), false},
		{sandboxDir, sandbox("agent:1", "5"), false},
		{sandboxDir, sandbox("make tools", `""`), false},
		{sandboxDir, sandbox("[make tools]", "make tools"), false},
		{sandboxDir, sandbox("[make tools]", ""), false},
		{sandboxDir, sandbox("network_policy: registry", "network_policy:"), false},
		{sandboxDir, sandbox("network_policy: registry", "network_policy: [registry]"), false},
		{sandboxDir, sandbox("block", "loud"), false},
		{sandboxDir, sandbox("0.5, memory", "0, memory"), false},
		{sandboxDir, sandbox("memory_mb: 512", "memory_mb: 0.5"), false},
		{sandboxDir, sandbox("memory_mb: 512", "memory_mb: 2GB"), false},
		{sandboxDir, sandbox("pids: 200", "pids: 0"), false},
		{sandboxDir, sandbox("max_agent_steps: 3", "max_agent_steps: -1"), false},
		{sandboxDir, sandbox("token_budget: 4", `token_budget: "4"`), false},
		{sandboxDir, sandbox("cost_usd: 0.5", "cost_usd: -1"), false},
		{sandboxDir, sandbox("ttl_seconds: 6", "ttl_seconds: 6, ttl: 6"), false},
		{sandboxDir, sandbox("guard", "runtime: runsc\nguard"), false},
		{policyDir, "allow: []", true},
		{policyDir, "allow:", false},
		{triggerDir, validTrigger, true},
		{triggerDir, trigger("  repo: octo/hello\n", ""), true},
		{triggerDir, trigger("  model: m\n", ""), true},
		{triggerDir, trigger("daily_cap_usd: 2.5\n", ""), true},
		{triggerDir, trigger("source: hook\n", ""), false},
		{triggerDir, trigger("  sandbox: default\n", ""), false},
		{triggerDir, trigger("  harness: claude-code\n", ""), false},
		{triggerDir, trigger("  prompt: Find out why it failed.\n", ""), false},
		{triggerDir, trigger("claude-code", "gpt"), false},
		{triggerDir, trigger("secret: ci", "secret: Hunter2"), false},
		{triggerDir, trigger("octo/hello", "hello"), false},
		{triggerDir, trigger("octo/hello", "octo/.."), false},
		{triggerDir, trigger("octo/hello", "octo/hello.git"), false},
		{triggerDir, trigger("octo/hello", "octo/.github"), true},
		{triggerDir, trigger("2.5", "0"), false},
		{triggerDir, trigger(" failure", " 1.5"), false},
		{triggerDir, trigger(" failure", " -1"), true},
		{triggerDir, trigger(" failure", ""), false},
		{triggerDir, trigger("workflow.conclusion", "workflow."), false},
		{triggerDir, trigger("workflow.conclusion", ".workflow"), false},
		{triggerDir, trigger("[main, 7, true]", "[]"), false},
		{triggerDir, trigger("[main, 7, true]", "[[main]]"), false},
		{triggerDir, trigger("not_in", "in"), false},
		{triggerDir, trigger(`[dependabot, "9"]`, "dependabot"), false},
		{triggerDir, trigger(`[dependabot, "9"]`, "[]"), false},
		{triggerDir, trigger(`not_in: [dependabot, "9"]`, "not_in: [x], in: [y]"), false},
		{triggerDir, scheduled("x", "x"), true},
		{triggerDir, scheduled("  time_zone: Europe/Berlin\n  paused: false\n", ""), true},
		{triggerDir, scheduled("  cron: 30 2 * * 1-5\n", ""), false},
		{triggerDir, scheduled("* * 1-5", "* *"), false},
		{triggerDir, scheduled("* * 1-5", "* * ?"), false},
		{triggerDir, scheduled("30 2 * * 1-5", "'@daily'"), false},
		{triggerDir, scheduled("30 2 * * 1-5", "'*/15 8-18/2 * jan,Mar-may MON'"), true},
		{triggerDir, scheduled("Europe/Berlin", "''"), false},
		{triggerDir, scheduled("false", "no-one"), false},
		{triggerDir, scheduled("false", "'true'"), false},
		{triggerDir, validMention, true},
		{triggerDir, strings.Replace(validMention, "my-terrarium", "'@my-terrarium'", 1), false},
		{triggerDir, strings.Replace(validMention, "mention: my-terrarium", "", 1), false},
		{policyDir, "{}", true},
		{policyDir, "extends: [registry]\nallow: [a.example]\ndeny: [b.example]", true},
		{policyDir, "extends: registry", false},
		{policyDir, "extends: ['']", false},
		{policyDir, "deny: [A.example]", false},
		{policyDir, "deny: [github.com]", true},
		{policyDir, "allow: [{ host: a.example }]", false},
		{choicesFile, "sandboxes: [x]\nnetwork_policies: [registry]", true},
		{choicesFile, "sandboxes: x", false},
		{choicesFile, "sandboxes: ['']", false},
		{choicesFile, "deny: [a.example]", false},
		{"repository", "sandbox: x\nnetwork_policy: registry\ndeny: [a.example, github.com]", true},
		{"repository", "{}", true},
		{"repository", "sandbox:", false},
		{"repository", "sandbox: [x]", false},
		{"repository", "deny: [A.example]", false},
		{"repository", "deny: a.example", false},
		{"repository", "extends: [registry]", false},
		{"repository", "allow: [a.example]", false},
	}
	for h, ok := range map[string]bool{
		"registry.npmjs.org": true, "a.b": true, "xn--bcher-kva.example": true, "1.a-b.example": true,
		strings.Repeat("a", 63) + ".example": true, strings.Repeat("a", 64) + ".example": false,
		strings.Repeat("a.", 124) + "examp": true, strings.Repeat("a.", 125) + "examp": false,
		"Registry.npmjs.org": false, "a.example:443": false, "https://a.example": false, "a.example/x": false, "*.example": false,
		"a.example.": false, ".example": false, "a..example": false, "-a.example": false, "a_b.example": false, "bücher.example": false,
		"localhost": false, "gateway": false, "10.0.0.1": false, "1.2.3.0x4": false, "[::1]": false, "::1": false, " a.example": false, "a.example\\n": false,
		"github.com": false, "api.github.com": false, "notgithub.com": true, "github.com.example": true, "raw.githubusercontent.com": true,
	} {
		tests = append(tests, test{policyDir, `allow: ["` + h + `"]`, ok})
	}
	known := schemas(t)
	for _, c := range tests {
		t.Run(c.content, func(t *testing.T) {
			g := NewWithT(t)
			var err error
			switch c.kind {
			case "repository":
				err = CheckRepository([]byte(c.content), nil)
			case choicesFile:
				_, err = Load(write(t, map[string]string{choicesFile: c.content, "sandboxes/x.yaml": valid}))
			default:
				_, err = LoadWithSources(testSources, write(t, map[string]string{c.kind + "/x.yaml": c.content}))
			}
			g.Expect(err == nil).To(Equal(c.ok), "Load: %v", err)

			var v any
			g.Expect(yaml.Unmarshal([]byte(c.content), &v)).To(Succeed())
			resolved, err := known[c.kind].Resolve(nil)
			g.Expect(err).NotTo(HaveOccurred())
			err = resolved.Validate(v)
			g.Expect(err == nil).To(Equal(c.ok), "schema: %v", err)
		})
	}
	g := NewWithT(t)
	_, err := Load(write(t, map[string]string{"sandboxes/x.yaml": sandbox("cost_usd: 0.5", "cost_usd: .nan")}))
	g.Expect(err).To(MatchError(ContainSubstring("limits.cost_usd: must be more than 0")), "JSON has no such number")
}
