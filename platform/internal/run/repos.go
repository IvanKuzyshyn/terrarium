package run

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)

// ValidRepo reports whether s is a GitHub repository as owner/name.
func ValidRepo(s string) bool {
	return repoPattern.MatchString(s) &&
		// These would change the path of a request to GitHub.
		!strings.HasSuffix(s, "/.") && !strings.HasSuffix(s, "/..") && !strings.HasSuffix(s, ".git")
}

// Repos lists the repositories the operator allows runs to use. An empty list allows none: every user
// acts through the deployment's GitHub token, which can often read and write more than it should.
type Repos []string

// UnmarshalText reads a comma-separated list. An invalid entry is an error, because it would never match.
func (r *Repos) UnmarshalText(text []byte) error {
	*r = nil
	for name := range strings.SplitSeq(string(text), ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if !ValidRepo(name) {
			return fmt.Errorf("%q is not a repository, expected owner/name", name)
		}
		*r = append(*r, name)
	}
	return nil
}

// Allows compares without case, like GitHub.
func (r Repos) Allows(repo string) bool {
	return slices.ContainsFunc(r, func(name string) bool { return strings.EqualFold(name, repo) })
}
