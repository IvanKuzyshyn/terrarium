// Command submit-result is how the agent in a sandbox submits the result of its run. It checks the
// result and leaves it in a file, which the worker reads and validates again once the agent has exited.
// See docs/contracts/sandboxd.md.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"terrarium/internal/pullrequest"
	"terrarium/internal/run"
)

func main() {
	if err := rootCmd(run.ResultPath).Execute(); err != nil {
		os.Exit(1)
	}
}

func rootCmd(path string) *cobra.Command {
	cmd := &cobra.Command{
		Use:          "submit-result",
		Short:        "Submit the result of this run",
		Long:         run.ResultFormat,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			data, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), run.MaxResultBytes+1))
			if err != nil {
				return err
			}
			res, err := run.ParseResult(data, os.Getenv("TERRARIUM_REPO") != "")
			if err != nil {
				return fmt.Errorf("the result was rejected: %w.\nFix this and submit it again. Format: submit-result --help", err)
			}
			unchecked := ""
			if res.PullRequest != nil {
				_, err := pullrequest.Check(cmd.Context(), os.Getenv("TERRARIUM_GITHUB_URL"), res.PullRequest.Number)
				switch {
				case errors.Is(err, pullrequest.ErrUnavailable):
					// The worker checks it anyway, and by then GitHub may answer again.
					unchecked = fmt.Sprintf("But %v. It will be checked when you finish, and the run fails if it is then not an open draft "+
						"from a branch of this run. To check it now, submit again in a minute.\n", err)
				case err != nil:
					return fmt.Errorf("the result was rejected: %w.\nFix this and submit it again", err)
				}
			}
			if err := write(path, data); err != nil {
				return fmt.Errorf("the result could not be saved: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Result accepted, status %s. Submitting again replaces it.\n%s", res.Status, unchecked)
			return nil
		},
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.AddCommand(stopHookCmd(path))
	return cmd
}

// stopHookCmd is what Claude Code and Codex run when the agent wants to finish. Models forget to submit,
// above all when they end with a question, so an agent without a result is sent back once. Only once: an
// agent that still does not submit would otherwise go on until a limit of the run stops it.
func stopHookCmd(path string) *cobra.Command {
	return &cobra.Command{
		Use:    "stop-hook",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var in struct {
				Again bool `json:"stop_hook_active"`
			}
			if err := json.NewDecoder(cmd.InOrStdin()).Decode(&in); err != nil {
				return err
			}
			if _, err := os.Stat(path); err == nil || in.Again {
				return nil
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{
				"decision": "block",
				"reason": "You have not submitted a result, so this run would count as failed. Submit one now, with status needs_input if " +
					"you have a question for the user.\n\n" + run.ResultFormat,
			})
		},
	}
}

// write replaces the file in one step, so a stopped agent never leaves half a result.
func write(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "result-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
