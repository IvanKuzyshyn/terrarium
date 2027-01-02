package catalog

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

var testSources = map[string]Source{"hook": {NeedsSecret: true}, "clock": {}, ScheduleSource: {}, GitHubSource: {NeedsSecret: true}}

const validTrigger = `source: hook
secret: ci
filter:
  workflow.conclusion: failure
  branch: [main, 7, true]
  actor.login: { not_in: [dependabot, "9"] }
run:
  sandbox: default
  repo: octo/hello
  harness: claude-code
  model: m
  prompt: Find out why it failed.
daily_cap_usd: 2.5
`

const validScheduled = `source: schedule
schedule:
  cron: 30 2 * * 1-5
  time_zone: Europe/Berlin
  paused: false
run: { sandbox: default, harness: codex, prompt: x }
`

const validMention = `source: github
secret: ci
github: { mention: my-terrarium }
run: { sandbox: default, repo: octo/hello, harness: codex, prompt: x }
`

func loadTrigger(t *testing.T, content string) (*Catalog, error) {
	t.Helper()
	return LoadWithSources(testSources, write(t, map[string]string{"triggers/ci.yaml": content}))
}

func TestTrigger(t *testing.T) {
	g := NewWithT(t)
	c, err := loadTrigger(t, validTrigger)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.Files()).To(ContainElement(HaveSuffix("triggers/ci.yaml")))
	got, ok := c.Trigger("ci")
	g.Expect(ok).To(BeTrue())
	got.Filter = nil
	g.Expect(got).To(Equal(Trigger{Source: "hook", Secret: "ci", Prompt: "Find out why it failed.", DailyCapUSD: 2.5,
		Run: Request{Harness: "claude-code", Sandbox: "default", Repo: "octo/hello", Model: "m"}}))
	g.Expect(c.Triggers()).To(Equal([]string{"ci"}))
	_, ok = c.Trigger("other")
	g.Expect(ok).To(BeFalse())

	c, err = loadTrigger(t, "source: clock\nrun: { sandbox: default, harness: codex, prompt: x }\n")
	g.Expect(err).NotTo(HaveOccurred())
	got, _ = c.Trigger("ci")
	g.Expect(got.DailyCapUSD).To(Equal(10.0), "the default")
	g.Expect(got.Filter.Mismatch(nil)).To(BeEmpty(), "without a filter every event matches")
}

func TestShippedConfigurationHasNoTrigger(t *testing.T) {
	g := NewWithT(t)
	c, err := Load(shipped)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.Files()).NotTo(ContainElement(ContainSubstring("triggers/")))
	_, err = Load(write(t, map[string]string{"triggers/ci.yaml": validTrigger}))
	g.Expect(err).To(MatchError(ContainSubstring(`source: there is no source "hook", only: github, schedule, webhook`)))
}

func TestLoadChecksTriggers(t *testing.T) {
	const at = "triggers/ci.yaml: "
	for name, c := range map[string]struct {
		old, new string
		says     []string
	}{
		"sandbox":           {"sandbox: default", "sandbox: big", []string{at + `line 8: run.sandbox: there is no sandbox "big", only: default`}},
		"source":            {"source: hook", "source: hok", []string{at + `line 1: source: there is no source "hok", only: clock, github, hook, schedule`}},
		"no secret":         {"secret: ci\n", "", []string{at + `line 1: source: "hook" needs a secret, and the field secret is missing`}},
		"useless secret":    {"source: hook", "source: clock", []string{at + `line 2: secret: the source "clock" has no sender, so it takes none`}},
		"secret value":      {"secret: ci", "secret: Hunter2!", []string{at + "line 2: secret: must be the name of a secret, of a-z 0-9 - _, not its value"}},
		"operator":          {"not_in", "notin", []string{at + `line 6: filter.actor.login.notin: unknown operator, expected a value, a list of values or { not_in: [...] }`}},
		"operators":         {"{ not_in: [dependabot, \"9\"] }", "{}", []string{at + "line 6: filter.actor.login: expected a value"}},
		"empty list":        {"[main, 7, true]", "[]", []string{at + "line 5: filter.branch: must not be empty"}},
		"no value":          {" failure", "", []string{at + "line 4: filter.workflow.conclusion: has no value"}},
		"fraction":          {" failure", " 1.5", []string{at + "line 4: filter.workflow.conclusion: must be a text, a whole number, true or false"}},
		"huge number":       {" failure", " 9999999999999999999", []string{at + "line 4: filter.workflow.conclusion: is out of range"}},
		"nested list":       {"[main, 7, true]", "[[main]]", []string{at + "line 5: filter.branch[0]: must be a text, a whole number, true or false"}},
		"path":              {"workflow.conclusion", "workflow..conclusion", []string{at + `line 4: filter: "workflow..conclusion" is not a field, expected names separated by dots`}},
		"field twice":       {"  branch", "  workflow.conclusion: x\n  branch", []string{at + "line 5: filter.workflow.conclusion: is set twice"}},
		"merge key":         {"  branch", "  <<: { a: b }\n  branch", []string{at + `line 5: filter: "<<" is not a field`}},
		"filter is a list":  {"filter:\n", "filter: [x]\nfiltr:\n", []string{at + "line 3: filter: must be a mapping of fields to values", at + "line 4: filtr: unknown key"}},
		"repository":        {"octo/hello", "hello", []string{at + `line 9: run.repo: must be a GitHub repository as owner/name`}},
		"repository suffix": {"octo/hello", "octo/hello.git", []string{at + `line 9: run.repo: must be a GitHub repository`}},
		"harness":           {"claude-code", "gpt", []string{at + "line 10: run.harness: must be claude-code or codex"}},
		"prompt":            {"Find out why it failed.", strings.Repeat("x", 100<<10), []string{at + "line 12: run.prompt: is too long, at most 98304 bytes"}},
		"no prompt":         {"Find out why it failed.", `" "`, []string{at + "line 12: run.prompt: must not be empty"}},
		"cap":               {"2.5", "0", []string{at + "line 13: daily_cap_usd: must be more than 0"}},
		"network policy":    {"  repo:", "  network_policy: registry\n  repo:", []string{at + "line 9: run.network_policy: unknown key"}},
		"runtime":           {"daily_cap", "runtime: runc\ndaily_cap", []string{at + "line 13: runtime: unknown key: the runtime is the same for all sandboxes"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(validTrigger).To(ContainSubstring(c.old))
			_, err := loadTrigger(t, strings.Replace(validTrigger, c.old, c.new, 1))
			g.Expect(err).To(HaveOccurred())
			for _, want := range c.says {
				g.Expect(err.Error()).To(ContainSubstring(want))
			}
			g.Expect(strings.Count(err.Error(), "\n")).To(Equal(len(c.says)-1), "%s", err)
			g.Expect(err.Error()).NotTo(ContainSubstring("Hunter2"))
		})
	}
}

func TestSchedules(t *testing.T) {
	g := NewWithT(t)
	c, err := LoadWithSources(testSources, write(t, map[string]string{
		"triggers/nightly.yaml": validScheduled,
		"triggers/utc.yaml":     strings.Replace(validScheduled, "  time_zone: Europe/Berlin\n  paused: false\n", "", 1),
		"triggers/paused.yaml":  strings.Replace(validScheduled, "false", "true", 1),
		"triggers/ci.yaml":      validTrigger,
	}))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(c.Schedules()).To(Equal(map[string]Schedule{
		"nightly": {Cron: "30 2 * * 1-5", TimeZone: "Europe/Berlin"},
		"utc":     {Cron: "30 2 * * 1-5", TimeZone: "UTC"},
	}))
}

func TestLoadChecksSchedules(t *testing.T) {
	const at, cronAt = "triggers/ci.yaml: ", "triggers/ci.yaml: line 3: schedule.cron: "
	for name, c := range map[string]struct{ old, new, says string }{
		"no schedule":      {validScheduled[17:strings.Index(validScheduled, "run:")], "", at + `line 1: source: "schedule" needs the field schedule, which is missing`},
		"other source":     {"source: schedule", "source: clock", at + `line 3: schedule: only the source "schedule" has one`},
		"no cron":          {"  cron: 30 2 * * 1-5\n", "", at + "line 3: schedule.cron: is required"},
		"four fields":      {"* * 1-5", "* *", cronAt + "must have five fields"},
		"seconds":          {"30 2", "0 30 2", cronAt + "must have five fields"},
		"shorthand":        {"30 2 * * 1-5", "'@every 1s'", cronAt + "must have five fields"},
		"time zone in it":  {"30 2", "TZ=UTC 30 2", cronAt + "must have five fields"},
		"empty list":       {"30 2", "', 2", "triggers/ci.yaml: yaml: "},
		"minute":           {"30 2", "60 2", cronAt + "End of range (60) above maximum (59): 60"},
		"step":             {"30 2", "1/0 2", cronAt + "Step of range should be a positive number: 1/0"},
		"range":            {"1-5", "fri-mon", cronAt + "Beginning of range (5) beyond end of range (1): fri-mon"},
		"two kinds of day": {"2 * *", "2 1 *", cronAt + "sets both the day of month and the day of week"},
		"never":            {"2 * * 1-5", "2 31 2 *", cronAt + "never happens"},
		"time zone":        {"Europe/Berlin", "Europe/Berlln", at + `line 4: schedule.time_zone: "Europe/Berlln" is not a time zone`},
		"local time zone":  {"Europe/Berlin", "Local", at + `line 4: schedule.time_zone: "Local" is not a time zone`},
		"paused":           {"false", "maybe", at + "line 5: schedule.paused: must be true or false"},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(validScheduled).To(ContainSubstring(c.old))
			_, err := loadTrigger(t, strings.Replace(validScheduled, c.old, c.new, 1))
			g.Expect(err).To(MatchError(ContainSubstring(c.says)))
			g.Expect(strings.Count(err.Error(), "\n")).To(BeZero(), "%s", err)
		})
	}
}

func TestLoadChecksMentions(t *testing.T) {
	g := NewWithT(t)
	c, err := loadTrigger(t, validMention)
	g.Expect(err).NotTo(HaveOccurred())
	got, _ := c.Trigger("ci")
	g.Expect(got.Mention).To(Equal("my-terrarium"))
	const at = "triggers/ci.yaml: "
	for name, c := range map[string]struct{ old, new, says string }{
		"no mention":   {"github: { mention: my-terrarium }\n", "", at + `line 1: source: "github" needs the field github, which is missing`},
		"other source": {"source: github", "source: hook", at + `line 3: github: only the source "github" has one`},
		"empty":        {"{ mention: my-terrarium }", "{}", at + "line 3: github.mention: is required"},
		"with the @":   {"my-terrarium", `"@my-terrarium"`, at + "line 3: github.mention: must be the name in a mention, like my-terrarium, without the @"},
		"repository":   {"repo: octo/hello, ", "", at + `line 1: source: "github" needs the field run.repo, which is missing`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadTrigger(t, strings.Replace(validMention, c.old, c.new, 1))
			NewWithT(t).Expect(err).To(MatchError(ContainSubstring(c.says)))
		})
	}
}

func TestFilter(t *testing.T) {
	for _, c := range []struct{ filter, event, mismatch string }{
		{"a: x", `{"a":"x"}`, ""},
		{"a: x", `{"a":"X"}`, `the field "a" does not match`},
		{"a: [x, y]", `{"a":"y"}`, ""},
		{"a: [x, y]", `{"a":"z"}`, `the field "a" does not match`},
		{"a.b.c: x", `{"a":{"b":{"c":"x"}}}`, ""},
		{"a.b: x", `{"a.b":"x"}`, `the event has no field "a.b"`},
		{"a.b: x", `{"a":"x"}`, `the event has no field "a.b"`},
		{"{a: x, b: y}", `{"a":"x","b":"y"}`, ""},
		{"{a: x, b: y}", `{"a":"x","b":"x"}`, `the field "b" does not match`},
		{"a: { not_in: [x, y] }", `{"a":"z"}`, ""},
		{"a: { not_in: [x, y] }", `{"a":"y"}`, `the field "a" does not match`},
		// What a condition cannot judge never starts a run, whatever the operator.
		{"a: { not_in: [x] }", `{}`, `the event has no field "a"`},
		{"a.b: { not_in: [x] }", `{"a":[{"b":"z"}]}`, `the event has no field "a.b"`},
		{"a: { not_in: [x] }", `{"a":null}`, `the event has no field "a"`},
		{"a: { not_in: [x] }", `{"a":["x"]}`, `the field "a" is not a text, a whole number, true or false`},
		{"a: { not_in: [x] }", `{"a":{"x":1}}`, `the field "a" is not a text`},
		{"a: { not_in: [1] }", `{"a":1.0}`, `the field "a" is not a text, a whole number`},
		{"a: { not_in: [1] }", `{"a":1e999999999}`, `the field "a" is not a text, a whole number`},
		// The type does not matter, or a filter for 5 would let "5" pass a not_in.
		{"a: 5", `{"a":"5"}`, ""},
		{`a: "5"`, `{"a":5}`, ""},
		{"a: 0x10", `{"a":16}`, ""},
		{"a: { not_in: [5] }", `{"a":"5"}`, `the field "a" does not match`},
		{"a: True", `{"a":true}`, ""},
		{"a: { not_in: [0] }", `{"a":-0}`, `the field "a" does not match`},
		{"a: 9007199254740993", `{"a":9007199254740992}`, `the field "a" does not match`},
	} {
		t.Run(c.filter+" "+c.event, func(t *testing.T) {
			g := NewWithT(t)
			filter := c.filter
			if !strings.HasPrefix(filter, "{") {
				filter = "{ " + filter + " }"
			}
			loaded, err := loadTrigger(t, "source: clock\nfilter: "+filter+"\nrun: { sandbox: default, harness: codex, prompt: x }\n")
			g.Expect(err).NotTo(HaveOccurred())
			trigger, _ := loaded.Trigger("ci")
			dec := json.NewDecoder(bytes.NewReader([]byte(c.event)))
			dec.UseNumber()
			var event map[string]any
			g.Expect(dec.Decode(&event)).To(Succeed())
			got := trigger.Filter.Mismatch(event)
			if c.mismatch == "" {
				g.Expect(got).To(BeEmpty())
			} else {
				g.Expect(got).To(HavePrefix(c.mismatch))
			}
		})
	}
}

// Both are shown where a run shows its owner, and nothing may take one for the other.
func TestTriggerRunsHaveAnOwnerThatNoUserCanBe(t *testing.T) {
	g := NewWithT(t)
	g.Expect(run.TriggerOwner("ci")).To(Equal("trigger:ci"))
	g.Expect(run.OwnedByTrigger("trigger:ci")).To(BeTrue())
	g.Expect(run.OwnedByTrigger("trigger")).To(BeFalse())
}
