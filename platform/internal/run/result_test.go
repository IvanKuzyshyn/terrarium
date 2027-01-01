package run

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

func TestParseResult(t *testing.T) {
	g := NewWithT(t)
	for _, in := range []string{
		`{"status":"succeeded","summary":"s","answer":"<script>alert(1)</script>\n\t[x](javascript:alert(1))"}`,
		` {"status":"succeeded","summary":"s","report":"` + strings.Repeat("é", maxReportBytes/2) + `"} `,
		`{"status":"succeeded","summary":"` + strings.Repeat("é", maxSummaryRunes) + `","pull_request":{"number":12}}`,
		`{"status":"failed","summary":"s"}`,
		`{"status":"needs_input","summary":"s","answer":"partial"}`,
	} {
		_, err := ParseResult([]byte(in), true)
		g.Expect(err).NotTo(HaveOccurred(), "%.80s", in)
	}
}

func TestParseResultRejects(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want []string
	}{
		"empty":              {" \n", []string{"the input is empty"}},
		"not json":           {"done", []string{"invalid character"}},
		"null":               {"null", []string{"status must be", "summary is required"}},
		"list":               {"[]", []string{"array"}},
		"two objects":        {`{"status":"failed","summary":"s"} {}`, []string{"after top-level value"}},
		"unknown field":      {`{"status":"failed","summary":"s","url":"https://example.com"}`, []string{`"url"`}},
		"unknown PR field":   {`{"status":"failed","summary":"s","pull_request":{"number":1,"url":"x"}}`, []string{`"url"`}},
		"other case":         {`{"Status":"failed","summary":"s"}`, []string{`"Status"`}},
		"duplicate field":    {`{"status":"failed","status":"succeeded","summary":"s","answer":"a"}`, []string{"duplicate", `"status"`}},
		"raw line break":     {"{\"status\":\"failed\",\"summary\":\"a\nb\"}", []string{`'\n'`, "/summary"}},
		"invalid UTF-8":      {"{\"status\":\"failed\",\"summary\":\"\xff\"}", []string{"UTF-8"}},
		"NUL":                {`{"status":"failed","summary":"s","answer":"a\u0000"}`, []string{"control characters"}},
		"escape sequence":    {`{"status":"failed","summary":"\u001b[31mred"}`, []string{"control characters"}},
		"platform's status":  {`{"status":"cancelled","summary":"s"}`, []string{`not "cancelled"`}},
		"several problems":   {`{"status":"done","summary":" "}`, []string{"status must be", "summary is required"}},
		"no output":          {`{"status":"succeeded","summary":"s","answer":" "}`, []string{"needs an answer, a report or a pull_request"}},
		"two outputs":        {`{"status":"failed","summary":"s","answer":"a","report":"b"}`, []string{"only one of"}},
		"long summary":       {`{"status":"failed","summary":"` + strings.Repeat("x", maxSummaryRunes+1) + `"}`, []string{"1001 characters, at most 1000"}},
		"long answer":        {`{"status":"succeeded","summary":"s","answer":"` + strings.Repeat("x", maxAnswerBytes+1) + `"}`, []string{"use report"}},
		"long report":        {`{"status":"succeeded","summary":"s","report":"` + strings.Repeat("x", maxReportBytes+1) + `"}`, []string{"report has 102401 bytes"}},
		"too large":          {strings.Repeat(" ", MaxResultBytes+1), []string{"larger than 256 KB"}},
		"PR number":          {`{"status":"failed","summary":"s","pull_request":{"number":0}}`, []string{"pull_request.number"}},
		"PR without number":  {`{"status":"failed","summary":"s","pull_request":{}}`, []string{"pull_request.number"}},
		"PR says checked":    {`{"status":"failed","summary":"s","pull_request":{"number":1,"checked_commit":"abc"}}`, []string{"checked_commit"}},
		"PR says its branch": {`{"status":"failed","summary":"s","pull_request":{"number":1,"checked_branch":"main"}}`, []string{"checked_branch"}},
		"PR number as text":  {`{"status":"failed","summary":"s","pull_request":{"number":"12"}}`, []string{"/pull_request/number"}},
		"bounded long error": {`{"` + strings.Repeat("x", 100_000) + `":1}`, []string{"xxx"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			_, err := ParseResult([]byte(c.in), true)
			g.Expect(err).To(HaveOccurred())
			for _, want := range c.want {
				g.Expect(err.Error()).To(ContainSubstring(want))
			}
			g.Expect(len(err.Error())).To(BeNumerically("<", 500))
		})
	}
	_, err := ParseResult([]byte(`{"status":"succeeded","summary":"s","pull_request":{"number":12}}`), false)
	NewWithT(t).Expect(err).To(MatchError(ContainSubstring("no repository")))
}
