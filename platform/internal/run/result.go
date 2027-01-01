package run

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Result is what the agent submits as the outcome of its run. It comes from the sandbox, so the worker
// validates it again (ParseResult), and readers must treat its texts as untrusted.
type Result struct {
	Status      string       `json:"status"`
	Summary     string       `json:"summary"`
	Answer      string       `json:"answer,omitempty"`
	Report      string       `json:"report,omitempty"`
	PullRequest *PullRequest `json:"pull_request,omitempty"`
}

// PullRequest is a pull request in the run's repository. It has no URL: readers build the address from
// the repository and the number, so a result cannot point anywhere else.
type PullRequest struct {
	Number int `json:"number"`
	// CheckedCommit is its head commit when the worker found it to be an open draft of this run. Only the
	// worker sets it. Results from before pull requests were checked have none.
	CheckedCommit string `json:"checked_commit,omitempty" jsonschema:"head commit when the platform checked that this is an open draft from the run's branch; missing if it was not checked"`
	// CheckedBranch is the branch it is from. Set together with CheckedCommit, but missing in older results.
	CheckedBranch string `json:"checked_branch,omitempty" jsonschema:"the pull request's branch when the platform checked it"`
}

const (
	// ResultPath is where submit-result leaves the result in the sandbox and the worker reads it.
	ResultPath = "/home/agent/.terrarium/result.json"

	// MaxResultBytes limits the JSON, which can be longer than the texts in it.
	MaxResultBytes = 256 << 10

	maxSummaryRunes      = 1000
	maxAnswerBytes       = 10 << 10
	maxReportBytes       = 100 << 10
	maxPullRequestNumber = 1_000_000_000
)

// ResultFormat explains a submission to the agent.
const ResultFormat = `Run submit-result with one JSON object on its standard input:

submit-result <<'EOF'
{"status": "succeeded", "summary": "The tests pass again.", "answer": "The timeout was too short, ..."}
EOF

- status (required): "succeeded" if the task is done; "failed" if it could not be done; "needs_input"
  if you cannot go on without information or a decision from the user, who cannot reply during the run.
- summary (required): one or two sentences, at most 1000 characters. For "failed" say why, for
  "needs_input" say what you need.
- Exactly one of these for "succeeded", at most one otherwise:
  - answer: the complete reply to the user, at most 10 KB.
  - report: a longer document in Markdown, at most 100 KB.
  - pull_request: the draft pull request with your work, from a branch you may push to, as
    {"number": 12}. It is checked on GitHub and must be open and a draft.

Other fields are not allowed. Write line breaks inside a JSON string as \n. For a long text, write the
JSON to a file and run: submit-result < file.json
`

// ParseResult decodes and validates a submission. Its error lists what the agent has to change. hasRepo
// says whether the run has a repository.
func ParseResult(data []byte, hasRepo bool) (Result, error) {
	if len(data) > MaxResultBytes {
		return Result{}, fmt.Errorf("the JSON is larger than %d KB", MaxResultBytes>>10)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return Result{}, errors.New("the input is empty, expected one JSON object")
	}
	var r Result
	// This also refuses duplicate fields, invalid UTF-8 and anything after the object.
	if err := json.Unmarshal(data, &r, json.RejectUnknownMembers(true)); err != nil {
		return Result{}, fmt.Errorf("not in the expected format: %.300s", err)
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	switch r.Status {
	case StatusSucceeded, StatusFailed, StatusNeedsInput:
	default:
		add(`status must be "succeeded", "failed" or "needs_input", not %.50q`, r.Status)
	}
	if strings.TrimSpace(r.Summary) == "" {
		add("summary is required")
	}
	if n := utf8.RuneCountInString(r.Summary); n > maxSummaryRunes {
		add("summary has %d characters, at most %d are allowed", n, maxSummaryRunes)
	}
	if n := len(r.Answer); n > maxAnswerBytes {
		add("answer has %d bytes, at most %d are allowed; use report for a longer text", n, maxAnswerBytes)
	}
	if n := len(r.Report); n > maxReportBytes {
		add("report has %d bytes, at most %d are allowed", n, maxReportBytes)
	}
	if strings.ContainsFunc(r.Summary+r.Answer+r.Report, badControl) {
		add("the texts contain control characters; only line breaks and tabs are allowed")
	}
	outputs := 0
	for _, text := range []string{r.Answer, r.Report} {
		if strings.TrimSpace(text) != "" {
			outputs++
		}
	}
	if r.PullRequest != nil {
		outputs++
		if n := r.PullRequest.Number; n < 1 || n > maxPullRequestNumber {
			add("pull_request.number must be the pull request's number")
		}
		if r.PullRequest.CheckedCommit != "" || r.PullRequest.CheckedBranch != "" {
			add("pull_request.checked_commit and checked_branch cannot be submitted")
		}
		if !hasRepo {
			add("pull_request is not possible, because this run has no repository")
		}
	}
	if outputs > 1 {
		add("only one of answer, report and pull_request is allowed")
	}
	if outputs == 0 && r.Status == StatusSucceeded {
		add(`status "succeeded" needs an answer, a report or a pull_request`)
	}
	if len(problems) > 0 {
		return Result{}, errors.New(strings.Join(problems, "; "))
	}
	return r, nil
}

func badControl(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\r' && c != '\t' }
