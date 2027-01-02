package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"terrarium/internal/catalog"
	"terrarium/internal/config"
)

func configCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Check the configuration files"}
	cmd.AddCommand(&cobra.Command{
		Use:   "check [directory]...",
		Short: "Check the files for sandboxes, network policies and triggers, without starting anything",
		Long: "Checks all files and the references between them, and lists the files in force. A file replaces the one\n" +
			"with the same name in an earlier directory. Default: TERRARIUM_CONFIG_DIRS.",
		RunE: func(cmd *cobra.Command, dirs []string) error {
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
			for _, path := range c.Files() {
				fmt.Fprintln(cmd.OutOrStdout(), path)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "All files are valid.")
			return nil
		},
	})
	return cmd
}
