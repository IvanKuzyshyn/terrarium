package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/spf13/cobra"

	"terrarium/internal/catalog"
	"terrarium/internal/config"
	"terrarium/internal/repoconfig"
)

func configCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Check the configuration files"}
	var sandbox, host, repository string
	check := &cobra.Command{
		Use:   "check [directory]...",
		Short: "Check the files for sandboxes, network policies and triggers, without starting anything",
		Long: "Checks all files and the references between them, and lists the files in force. A file replaces the one\n" +
			"with the same name in an earlier directory. Default: TERRARIUM_CONFIG_DIRS.\n\n" +
			"With --host, says instead whether a sandbox can reach that host, and which rule decides.\n\n" +
			"With --repository, checks the config file of a repository instead. Whether the repository may choose what\n" +
			"the file names is checked only if directories are given.",
		RunE: func(cmd *cobra.Command, dirs []string) error {
			if host == "" && cmd.Flags().Changed("sandbox") {
				return errors.New("--sandbox needs a --host")
			}
			if repository != "" {
				return checkRepository(cmd.OutOrStdout(), repository, dirs)
			}
			if len(dirs) == 0 {
				cfg, err := config.Load[config.Files]()
				if err != nil {
					return err
				}
				dirs = cfg.ConfigDirs
			}
			c, err := catalog.Load(dirs...)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("host") {
				return explain(cmd.OutOrStdout(), c, sandbox, host)
			}
			for _, path := range c.Files() {
				fmt.Fprintln(cmd.OutOrStdout(), path)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "All files are valid.")
			return nil
		},
	}
	check.Flags().StringVar(&host, "host", "", "answer whether the sandbox can reach this host")
	check.Flags().StringVar(&sandbox, "sandbox", "default", "the sandbox that --host is about")
	check.Flags().StringVar(&repository, "repository", "", "check this "+repoconfig.Name+" of a repository")
	check.MarkFlagsMutuallyExclusive("host", "repository")
	secrets := &cobra.Command{
		Use:   "trigger-secrets",
		Short: "List the names of the secrets that the trigger files use",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load[config.Files]()
			if err != nil {
				return err
			}
			c, err := catalog.Load(cfg.ConfigDirs...)
			if err != nil {
				return err
			}
			names := map[string]bool{}
			for _, name := range c.Triggers() {
				if t, _ := c.Trigger(name); t.Secret != "" {
					names[t.Secret] = true
				}
			}
			for _, name := range slices.Sorted(maps.Keys(names)) {
				fmt.Fprintln(cmd.OutOrStdout(), name)
			}
			return nil
		},
	}
	cmd.AddCommand(check, secrets)
	return cmd
}

func checkRepository(w io.Writer, path string, dirs []string) error {
	// As the gateway does, which sees the file in git.
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > repoconfig.MaxBytes || filepath.Base(path) != repoconfig.Name {
		return fmt.Errorf("%s: must be a regular file called %s of at most %d KB", path, repoconfig.Name, repoconfig.MaxBytes>>10)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var c *catalog.Catalog
	if len(dirs) > 0 {
		if c, err = catalog.Load(dirs...); err != nil {
			return err
		}
	}
	if err := catalog.CheckRepository(data, c); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fmt.Fprintln(w, path, "is valid.")
	return nil
}

func explain(w io.Writer, c *catalog.Catalog, sandbox, host string) error {
	a, err := c.Reach(sandbox, host)
	if err != nil {
		return err
	}
	if a.Allowed {
		fmt.Fprintf(w, "Yes: sandbox %s can reach %s on port 443.\n", sandbox, host)
	} else {
		fmt.Fprintf(w, "No: sandbox %s cannot reach %s.\n", sandbox, host)
	}
	fmt.Fprintf(w, "Network policy: %s\n", cmp.Or(a.Policy, "none in "+a.SandboxFile))
	switch {
	case a.Policy == "":
		fmt.Fprintln(w, "Decided by: without a network policy no host can be reached")
	case len(a.Rules) == 0:
		fmt.Fprintln(w, "Decided by: no rule names this host, and only allowed hosts can be reached")
	}
	for i, r := range a.Rules {
		label := "Decided by"
		if r.Deny != a.Rules[0].Deny {
			label = "Without effect"
		} else if i > 0 {
			label = "Also"
		}
		fmt.Fprintf(w, "%s: %s: line %d: %s\n", label, r.File, r.Line, r.Field)
	}
	for _, note := range catalog.Notes(host) {
		fmt.Fprintln(w, "Note:", note)
	}
	return nil
}
