package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"terrarium/internal/run"
)

// The types of the values in the files. check says what is wrong with a value, or "". schema_test.go has the
// same rules for editors.
type (
	text     string
	host     string
	guard    string
	quantity float64
	count    int64
)

func (t text) check() string {
	if strings.TrimSpace(string(t)) == "" {
		return "must not be empty"
	}
	return ""
}

// The gateway compares names exactly. The last label starts with a letter, which excludes IP addresses.
var hostPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

const maxHost = 253

func (h host) check() string {
	if len(h) > maxHost || !hostPattern.MatchString(string(h)) {
		return fmt.Sprintf("%q is not a full host name in lower case, without scheme, port, path, wildcard or IP address", string(h))
	}
	return ""
}

func (g guard) check() string {
	if !run.ValidGuard(string(g)) {
		return fmt.Sprintf("must be %s, %s or %s", run.GuardOff, run.GuardMonitor, run.GuardBlock)
	}
	return ""
}

func (q quantity) check() string {
	if !(q > 0) || math.IsInf(float64(q), 1) { // also refuses NaN
		return "must be more than 0"
	}
	return ""
}

func (c count) check() string {
	if c <= 0 {
		return "must be more than 0"
	}
	return ""
}

// elsewhere helps with keys that one could expect in a file.
var elsewhere = map[string]string{
	"runtime": "the runtime is the same for all sandboxes and is set with TERRARIUM_SANDBOX_RUNTIME",
}

// decodeFile fills the struct that into points to, and lines with the line of each field. It returns
// everything that is wrong, each with its line and field.
func decodeFile(data []byte, into any, lines map[string]int) []error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return []error{errors.New("the file is empty")}
	} else if err != nil {
		return []error{err}
	}
	// Settings in a later document would be silently ignored.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return []error{errors.New("expected exactly one YAML document")}
	}
	return decode(doc.Content[0], reflect.ValueOf(into).Elem(), "", lines)
}

// decode is stricter than yaml.v3, whose errors also do not name the field.
func decode(n *yaml.Node, v reflect.Value, field string, lines map[string]int) []error {
	lines[field] = n.Line
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	bad := func(n *yaml.Node, field, message string) []error {
		if field != "" {
			message = field + ": " + message
		}
		return []error{fmt.Errorf("line %d: %s", n.Line, message)}
	}
	tag := n.ShortTag()
	if tag == "!!null" {
		return bad(n, field, "has no value")
	}
	if own, ok := v.Addr().Interface().(interface {
		decode(*yaml.Node, string, func(*yaml.Node, string, string) []error) []error
	}); ok {
		return own.decode(n, field, bad)
	}
	var errs []error
	switch v.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return bad(n, field, "must be a mapping with keys")
		}
		missing, fields := map[string]bool{}, map[string]reflect.Value{}
		var keys []string
		for i := range v.NumField() {
			key, options, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			keys = append(keys, key)
			fields[key], missing[key] = v.Field(i), options == ""
		}
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			path := strings.TrimPrefix(field+"."+key.Value, ".")
			known, ok := fields[key.Value]
			switch {
			case seen[key.Value]:
				errs = append(errs, bad(key, path, "is set twice")...)
			case !ok && elsewhere[key.Value] != "":
				errs = append(errs, bad(key, path, "unknown key: "+elsewhere[key.Value])...)
			case !ok:
				errs = append(errs, bad(key, path, "unknown key, expected one of: "+strings.Join(keys, ", "))...)
			default:
				errs = append(errs, decode(n.Content[i+1], known, path, lines)...)
			}
			seen[key.Value] = true
		}
		for _, key := range keys {
			if missing[key] && !seen[key] {
				errs = append(errs, bad(n, strings.TrimPrefix(field+"."+key, "."), "is required")...)
			}
		}
		return errs
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return bad(n, field, "must be a list")
		}
		v.Set(reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content)))
		for i, item := range n.Content {
			errs = append(errs, decode(item, v.Index(i), fmt.Sprintf("%s[%d]", field, i), lines)...)
		}
		return errs
	case reflect.String:
		if tag != "!!str" {
			return bad(n, field, "must be a text")
		}
	case reflect.Bool:
		if tag != "!!bool" {
			return bad(n, field, "must be true or false")
		}
	case reflect.Int64:
		if tag != "!!int" {
			return bad(n, field, "must be a whole number")
		}
	case reflect.Float64:
		if tag != "!!int" && tag != "!!float" {
			return bad(n, field, "must be a number")
		}
	}
	if err := n.Decode(v.Addr().Interface()); err != nil {
		return bad(n, field, "is out of range")
	}
	if problem := v.Interface().(interface{ check() string }).check(); problem != "" {
		return bad(n, field, problem)
	}
	return nil
}
