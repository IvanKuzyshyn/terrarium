package orchestration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"go.temporal.io/sdk/temporal"

	"terrarium/internal/credentials"
	"terrarium/internal/harness"
	"terrarium/internal/repoconfig"
	"terrarium/internal/run"
)

// maxConfigError bounds what a repository can write into a run's error.
const maxConfigError = 2000

// Configure applies the config file of the run's repository and returns how long the run may take. It reads the
// file once: when the settings are stored, another attempt uses those, so a newer commit changes nothing.
func (a *Activities) Configure(ctx context.Context, id uuid.UUID) (time.Duration, error) {
	r, err := a.Store.GetRun(ctx, id)
	if err != nil {
		return 0, err
	}
	if r.Spec.Repo != "" && r.Spec.RepoConfig == nil {
		f, err := repoconfig.Read(ctx, harness.GitHubURL(a.Gateway, credentials.GatewaySecret(a.SessionKey, id.String())))
		if errors.Is(err, repoconfig.ErrUnavailable) {
			return 0, err
		}
		if err != nil {
			return 0, invalidConfig(err.Error())
		}
		spec := r.Spec
		message := "no " + repoconfig.Name + " in " + spec.Repo
		if f.Commit != "" {
			message += " at commit " + f.Commit
		}
		if f.Found {
			if spec, err = a.Catalog.Apply(spec, f.Content); err != nil {
				return 0, invalidConfig(fmt.Sprintf("%s at commit %s: %s", repoconfig.Name, f.Commit, err))
			}
			message = fmt.Sprintf("applied %s of %s at commit %s", repoconfig.Name, spec.Repo, f.Commit)
		}
		spec.RepoConfig = &run.RepoConfig{Commit: f.Commit, Found: f.Found}
		if err := a.Store.ConfigureRun(ctx, id, spec, message); err != nil {
			return 0, err
		}
		// Not spec: an attempt that was taken for lost may have been first.
		if r, err = a.Store.GetRun(ctx, id); err != nil {
			return 0, err
		}
	}
	return time.Duration(r.Spec.Limits.TTLSeconds) * time.Second, nil
}

// invalidConfig ends the run. The text can quote the file, and Postgres refuses NUL characters.
func invalidConfig(problem string) error {
	problem = strings.Map(func(c rune) rune {
		if c != '\n' && !unicode.IsPrint(c) {
			return unicode.ReplacementChar
		}
		return c
	}, problem)
	if len(problem) > maxConfigError {
		problem = strings.ToValidUTF8(problem[:maxConfigError], "") + "..."
	}
	return temporal.NewNonRetryableApplicationError(problem, "", nil)
}
