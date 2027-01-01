// Command submit-result is how the agent in a sandbox submits the result of its run. It checks the
// result and leaves it in a file, which the worker reads and validates again once the agent has exited.
// See docs/contracts/sandboxd.md.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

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
			if err := write(path, data); err != nil {
				return fmt.Errorf("the result could not be saved: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Result accepted, status %s. Submitting again replaces it.\n", res.Status)
			return nil
		},
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	return cmd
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
