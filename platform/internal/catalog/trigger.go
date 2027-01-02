package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	cronparser "github.com/robfig/cron"
	"gopkg.in/yaml.v3"

	"terrarium/internal/run"
)

const (
	// Like the daily limit of a user.
	defaultDailyCapUSD = 10
	// Less than what the API allows a user, because package trigger adds a note about the event.
	maxTriggerPromptBytes = 96 << 10
)

// A Source is what a trigger file can name as its source. What it does is in package trigger.
type Source struct {
	// NeedsSecret is true if it has senders, which must prove who they are.
	NeedsSecret bool
}

// sources are those of this version. docs/trigger-sources.md says how to add one.
var sources = map[string]Source{
	"webhook":      {NeedsSecret: true},
	ScheduleSource: {},
	GitHubSource:   {NeedsSecret: true},
}

// Triggers of these sources, and only those, have a field with the source's name.
const (
	ScheduleSource = "schedule"
	GitHubSource   = "github"
)

type triggerFile struct {
	Source   text `json:"source" jsonschema:"Where the events come from."`
	Schedule struct {
		Cron     cron     `json:"cron" jsonschema:"Minute, hour, day of month, month and day of week. Only one of the two days can be set; the other is *."`
		TimeZone timeZone `json:"time_zone,omitempty" jsonschema:"Time zone of the cron expression, like Europe/Berlin. Default: UTC."`
		Paused   toggle   `json:"paused,omitempty" jsonschema:"true: the schedule starts no runs."`
	} `json:"schedule,omitempty" jsonschema:"When to start runs. Only for the source schedule, which requires it."`
	GitHub struct {
		Mention mention `json:"mention" jsonschema:"Name of the GitHub App as in its mentions, without the @. Comments that begin with it start runs."`
	} `json:"github,omitempty" jsonschema:"Which comments start runs. Only for the source github, which requires it."`
	Secret secretName `json:"secret,omitempty" jsonschema:"Name of the secret with which senders prove who they are. Never the secret itself. Required for sources with senders."`
	Filter Filter     `json:"filter,omitempty" jsonschema:"Fields of the event, nested ones with dots, and the value, the list of values or { not_in: [...] } that they must have. All must match. A missing field never does. Without a filter every event starts a run."`
	Run    struct {
		Sandbox text        `json:"sandbox" jsonschema:"Name of the sandbox."`
		Repo    repo        `json:"repo,omitempty" jsonschema:"GitHub repository as owner/name. It must also be in TERRARIUM_GITHUB_REPOS, or events start no run."`
		Harness harnessName `json:"harness" jsonschema:"claude-code, or codex (experimental)."`
		Model   text        `json:"model,omitempty" jsonschema:"Model for the harness. Default: the harness's own."`
		Prompt  prompt      `json:"prompt" jsonschema:"The task. Terrarium adds where the agent finds the event."`
	} `json:"run" jsonschema:"The run to start. Nothing in an event can change it."`
	DailyCapUSD quantity `json:"daily_cap_usd,omitempty" jsonschema:"What the trigger's runs may cost per day (UTC), in US dollars. Events over it start no run. Default: 10."`
}

type (
	secretName  string
	repo        string
	harnessName string
	prompt      string
	cron        string
	timeZone    string
	toggle      bool
	mention     string
)

func (s secretName) check() string {
	if !namePattern.MatchString(string(s)) {
		// Without the text, in case it is a secret.
		return "must be the name of a secret, of a-z 0-9 - _, not its value"
	}
	return ""
}

func (r repo) check() string {
	if !run.ValidRepo(string(r)) {
		return "must be a GitHub repository as owner/name"
	}
	return ""
}

func (h harnessName) check() string {
	if !run.ValidHarness(string(h)) {
		return fmt.Sprintf("must be %s or %s", run.HarnessClaude, run.HarnessCodex)
	}
	return ""
}

func (p prompt) check() string {
	if len(p) > maxTriggerPromptBytes {
		return fmt.Sprintf("is too long, at most %d bytes", maxTriggerPromptBytes)
	}
	return text(p).check()
}

// cronPattern is what the parser below and Temporal's both understand. It leaves the ranges of the numbers to them.
var cronPattern = regexp.MustCompile(`^` + cronField + `( +` + cronField + `){4}$`)

const (
	cronField = cronItem + `(,` + cronItem + `)*`
	cronItem  = `(\*|[0-9A-Za-z]+(-[0-9A-Za-z]+)?)(/[0-9]+)?`
)

func (c cron) check() string {
	if !cronPattern.MatchString(string(c)) {
		return "must have five fields: minute, hour, day of month, month and day of week"
	}
	s, err := cronparser.ParseStandard(string(c))
	if err != nil {
		return err.Error()
	}
	if f := strings.Fields(string(c)); f[2] != "*" && f[4] != "*" {
		return "sets both the day of month and the day of week, which cron programs understand differently; one must be *"
	}
	if s.Next(time.Now()).IsZero() {
		return "never happens"
	}
	return ""
}

func (z timeZone) check() string {
	// LoadLocation also takes "" and "Local", which mean nothing here.
	if _, err := time.LoadLocation(string(z)); err != nil || z == "" || z == "Local" {
		return fmt.Sprintf("%q is not a time zone, expected a name like Europe/Berlin or UTC", string(z))
	}
	return ""
}

func (toggle) check() string { return "" }

var mentionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

func (m mention) check() string {
	if !mentionPattern.MatchString(string(m)) {
		return "must be the name in a mention, like my-terrarium, without the @"
	}
	return ""
}

// Filter decides which events start a run: those that meet every condition.
type Filter []condition

type condition struct {
	field string
	// values are in the form that comparableText returns.
	values []string
	not    bool
}

// decode reads a mapping that, unlike those of the other types, has keys of the user's choice.
func (f *Filter) decode(n *yaml.Node, field string, bad func(n *yaml.Node, field, message string) []error) []error {
	if n.Kind != yaml.MappingNode {
		return bad(n, field, "must be a mapping of fields to values")
	}
	var errs []error
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		path := field + "." + key.Value
		if key.Tag == "!!merge" || slices.Contains(strings.Split(key.Value, "."), "") {
			errs = append(errs, bad(key, field, fmt.Sprintf("%q is not a field, expected names separated by dots", key.Value))...)
			continue
		}
		if seen[key.Value] {
			errs = append(errs, bad(key, path, "is set twice")...)
		}
		seen[key.Value] = true
		c := condition{field: key.Value}
		value = resolved(value)
		if value.Kind == yaml.MappingNode {
			const expected = "expected a value, a list of values or { not_in: [...] }"
			if len(value.Content) != 2 {
				errs = append(errs, bad(value, path, expected)...)
				continue
			}
			operator := value.Content[0]
			path += "." + operator.Value
			if operator.Value != "not_in" {
				errs = append(errs, bad(operator, path, "unknown operator, "+expected)...)
				continue
			}
			c.not, value = true, resolved(value.Content[1])
			if value.Kind != yaml.SequenceNode {
				errs = append(errs, bad(value, path, "must be a list")...)
				continue
			}
		}
		items := []*yaml.Node{value}
		if value.Kind == yaml.SequenceNode {
			if items = value.Content; len(items) == 0 {
				errs = append(errs, bad(value, path, "must not be empty")...)
			}
		}
		for j, item := range items {
			itemPath := path
			if value.Kind == yaml.SequenceNode {
				itemPath = fmt.Sprintf("%s[%d]", path, j)
			}
			v, problem := filterValue(resolved(item))
			if problem != "" {
				errs = append(errs, bad(item, itemPath, problem)...)
			}
			c.values = append(c.values, v)
		}
		*f = append(*f, c)
	}
	return errs
}

func resolved(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

func filterValue(n *yaml.Node) (value, problem string) {
	var err error
	switch n.ShortTag() {
	case "!!str":
		return n.Value, ""
	case "!!int":
		var v int64
		err = n.Decode(&v)
		value = strconv.FormatInt(v, 10)
	case "!!bool":
		var v bool
		err = n.Decode(&v)
		value = strconv.FormatBool(v)
	case "!!null":
		return "", "has no value"
	default:
		return "", "must be " + comparableValues
	}
	if err != nil {
		return "", "is out of range"
	}
	return value, ""
}

const comparableValues = "a text, a whole number, true or false"

// comparableText returns the text by which a value of an event is compared.
func comparableText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case json.Number:
		n, err := strconv.ParseInt(v.String(), 10, 64)
		return strconv.FormatInt(n, 10), err == nil
	}
	return "", false
}

// Mismatch says why an event, decoded with json.Number, does not match, or "" if it does. A condition that
// cannot be judged is not met, also with not_in: a run that should not have started does more harm than one that
// is missing. The answer never has a value of the event, because it is logged.
func (f Filter) Mismatch(event map[string]any) string {
	for _, c := range f {
		var v any = event
		for name := range strings.SplitSeq(c.field, ".") {
			object, _ := v.(map[string]any)
			v = object[name]
		}
		if v == nil {
			return fmt.Sprintf("the event has no field %q", c.field)
		}
		value, ok := comparableText(v)
		if !ok {
			return fmt.Sprintf("the field %q is not %s", c.field, comparableValues)
		}
		if slices.Contains(c.values, value) == c.not {
			return fmt.Sprintf("the field %q does not match", c.field)
		}
	}
	return ""
}

// checkTriggers checks what a trigger file refers to.
func checkTriggers(triggers map[string]file[triggerFile], sandboxes map[string]file[sandboxFile], sources map[string]Source) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(triggers)) {
		t := triggers[name]
		bad := func(field, format string, args ...any) {
			errs = append(errs, fmt.Errorf("%s: line %d: %s: %s", t.path, t.lines[field], field, fmt.Sprintf(format, args...)))
		}
		if s := string(t.value.Run.Sandbox); s != "" && sandboxes[s].path == "" {
			bad("run.sandbox", "there is no sandbox %q, only: %s", s, strings.Join(slices.Sorted(maps.Keys(sandboxes)), ", "))
		}
		name := string(t.value.Source)
		if name == "" { // already reported
			continue
		}
		source, ok := sources[name]
		switch {
		case !ok:
			bad("source", "there is no source %q, only: %s", name, strings.Join(slices.Sorted(maps.Keys(sources)), ", "))
		case source.NeedsSecret && t.value.Secret == "":
			bad("source", "%q needs a secret, and the field secret is missing", name)
		case !source.NeedsSecret && t.value.Secret != "":
			bad("secret", "the source %q has no sender, so it takes none", name)
		}
		for _, own := range []string{ScheduleSource, GitHubSource} {
			if _, set := t.lines[own]; set != (name == own) {
				if set {
					bad(own, "only the source %q has one", own)
				} else {
					bad("source", "%q needs the field %s, which is missing", name, own)
				}
			}
		}
		if name == GitHubSource && t.value.Run.Repo == "" {
			bad("source", "%q needs the field run.repo, which is missing", name)
		}
	}
	return errors.Join(errs...)
}

// Trigger is a trigger file.
type Trigger struct {
	Source string
	// Secret is the name of the secret, not its value.
	Secret   string
	Schedule Schedule
	// Mention is the name that comments on GitHub must begin with, without the @.
	Mention     string
	Filter      Filter
	Run         Request
	Prompt      string
	DailyCapUSD float64
}

// Schedule says when a trigger with the source schedule starts runs.
type Schedule struct {
	Cron     string
	TimeZone string
	Paused   bool
}

// Schedules returns those that are in force, by the names of their triggers.
func (c *Catalog) Schedules() map[string]Schedule {
	out := map[string]Schedule{}
	for name := range c.triggers {
		if t, _ := c.Trigger(name); t.Source == ScheduleSource && !t.Schedule.Paused {
			out[name] = t.Schedule
		}
	}
	return out
}

// Triggers returns the names of all triggers, sorted.
func (c *Catalog) Triggers() []string { return slices.Sorted(maps.Keys(c.triggers)) }

func (c *Catalog) Trigger(name string) (Trigger, bool) {
	f, ok := c.triggers[name]
	if !ok {
		return Trigger{}, false
	}
	t := f.value
	if t.DailyCapUSD == 0 {
		t.DailyCapUSD = defaultDailyCapUSD
	}
	if t.Schedule.Cron != "" && t.Schedule.TimeZone == "" {
		t.Schedule.TimeZone = "UTC"
	}
	return Trigger{
		Schedule: Schedule{Cron: string(t.Schedule.Cron), TimeZone: string(t.Schedule.TimeZone), Paused: bool(t.Schedule.Paused)},
		Source:   string(t.Source), Secret: string(t.Secret), Mention: string(t.GitHub.Mention), Filter: t.Filter, Prompt: string(t.Run.Prompt), DailyCapUSD: float64(t.DailyCapUSD),
		Run: Request{Harness: string(t.Run.Harness), Sandbox: string(t.Run.Sandbox), Repo: string(t.Run.Repo), Model: string(t.Run.Model)},
	}, true
}
