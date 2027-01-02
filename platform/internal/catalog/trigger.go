package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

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
	"webhook": {NeedsSecret: true},
}

type triggerFile struct {
	Source text       `json:"source" jsonschema:"Where the events come from."`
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
		case !ok && len(sources) == 0:
			bad("source", "there is no source %q: this version has none", name)
		case !ok:
			bad("source", "there is no source %q, only: %s", name, strings.Join(slices.Sorted(maps.Keys(sources)), ", "))
		case source.NeedsSecret && t.value.Secret == "":
			bad("source", "%q needs a secret, and the field secret is missing", name)
		case !source.NeedsSecret && t.value.Secret != "":
			bad("secret", "the source %q has no sender, so it takes none", name)
		}
	}
	return errors.Join(errs...)
}

// Trigger is a trigger file.
type Trigger struct {
	Source string
	// Secret is the name of the secret, not its value.
	Secret      string
	Filter      Filter
	Run         Request
	Prompt      string
	DailyCapUSD float64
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
	return Trigger{
		Source: string(t.Source), Secret: string(t.Secret), Filter: t.Filter, Prompt: string(t.Run.Prompt), DailyCapUSD: float64(t.DailyCapUSD),
		Run: Request{Harness: string(t.Run.Harness), Sandbox: string(t.Run.Sandbox), Repo: string(t.Run.Repo), Model: string(t.Run.Model)},
	}, true
}
