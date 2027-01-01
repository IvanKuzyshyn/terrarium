package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"terrarium/internal/auth"
	"terrarium/internal/config"
	"terrarium/internal/store"
)

// usersCmd manages users directly in the database. Whoever can run it already controls the deployment, so
// it needs no login, and there is no other way to create the first admin that a stranger could reach.
func usersCmd() *cobra.Command {
	users := &cobra.Command{Use: "users", Short: "Add, list and disable users, and reset their passwords"}

	var admin bool
	add := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a user and print their password once",
		Long:  "Add a user and print their password once. A user from before there were passwords gets one and keeps their runs.",
		Args:  cobra.ExactArgs(1),
		RunE: withStore(func(cmd *cobra.Command, st *store.Store, name string) error {
			if err := auth.CheckUserName(name); err != nil {
				return err
			}
			password, hash, err := auth.GeneratePassword()
			if err != nil {
				return err
			}
			err = st.AddUser(cmd.Context(), name, hash, admin)
			if errors.Is(err, store.ErrExists) {
				return fmt.Errorf("%s already exists; use reset-password or enable", name)
			}
			if err != nil {
				return err
			}
			printPassword(cmd, name, password)
			return nil
		}),
	}
	add.Flags().BoolVar(&admin, "admin", false, "make the user an admin")

	users.AddCommand(add,
		&cobra.Command{
			Use:   "list",
			Short: "List all users",
			Args:  cobra.NoArgs,
			RunE:  withStore(func(cmd *cobra.Command, st *store.Store, _ string) error { return listUsers(cmd, st) }),
		},
		&cobra.Command{
			Use:   "reset-password <name>",
			Short: "Give a user a new password, print it once and end their web sessions",
			Long: "Give a user a new password, print it once and end their web sessions. Their API tokens keep working;\n" +
				"if the account may be compromised, disable and enable it first.",
			Args: cobra.ExactArgs(1),
			RunE: withStore(func(cmd *cobra.Command, st *store.Store, name string) error {
				password, hash, err := auth.GeneratePassword()
				if err != nil {
					return err
				}
				if err := known(name, st.SetPassword(cmd.Context(), name, hash)); err != nil {
					return err
				}
				printPassword(cmd, name, password)
				return nil
			}),
		},
		&cobra.Command{
			Use:   "disable <name>",
			Short: "Lock a user out: end their web sessions and delete their API tokens",
			Args:  cobra.ExactArgs(1),
			RunE: withStore(func(cmd *cobra.Command, st *store.Store, name string) error {
				return known(name, st.DisableUser(cmd.Context(), name))
			}),
		},
		&cobra.Command{
			Use:   "enable <name>",
			Short: "Let a disabled user log in again with their password",
			Args:  cobra.ExactArgs(1),
			RunE: withStore(func(cmd *cobra.Command, st *store.Store, name string) error {
				return known(name, st.EnableUser(cmd.Context(), name))
			}),
		},
		&cobra.Command{
			Use:   "check",
			Short: "Say what to do if no admin can log in yet",
			Args:  cobra.NoArgs,
			RunE:  withStore(func(cmd *cobra.Command, st *store.Store, _ string) error { return checkAdmin(cmd, st) }),
		},
	)
	return users
}

// withStore opens the database for a command with at most one argument, a user name.
func withStore(run func(cmd *cobra.Command, st *store.Store, name string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load[config.Migrate]()
		if err != nil {
			return err
		}
		st, err := store.Open(cmd.Context(), cfg.DatabaseURL)
		if err != nil {
			return err
		}
		defer st.Close()
		return run(cmd, st, strings.ToLower(strings.Join(args, "")))
	}
}

func known(name string, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("there is no user %q", name)
	}
	return err
}

func printPassword(cmd *cobra.Command, name, password string) {
	fmt.Fprintf(cmd.OutOrStdout(), "User:     %s\nPassword: %s\n\nIt is not shown again. Change it in the web UI under Account.\n", name, password)
}

func canLogIn(u store.User) bool { return u.PasswordHash != nil && !u.Disabled }

func listUsers(cmd *cobra.Command, st *store.Store) error {
	users, err := st.Users(cmd.Context())
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tROLE\tSTATUS")
	for _, u := range users {
		role, status := "user", "active"
		if u.Admin {
			role = "admin"
		}
		switch {
		case u.Disabled:
			status = "disabled"
		case !canLogIn(u):
			status = "no password"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", u.Name, role, status)
	}
	return w.Flush()
}

func checkAdmin(cmd *cobra.Command, st *store.Store) error {
	users, err := st.Users(cmd.Context())
	if err != nil || slices.ContainsFunc(users, func(u store.User) bool { return u.Admin && canLogIn(u) }) {
		return err
	}
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "\nThere is no admin yet. Create one, which prints the password:\n\n  mise run users add --admin <name>")
	var old []string
	for _, u := range users {
		if u.PasswordHash == nil && !u.Disabled {
			old = append(old, u.Name)
		}
	}
	if len(old) > 0 {
		fmt.Fprintf(out, "\nThese users are from before there were passwords. Adding one gives them a password, and they keep\ntheir runs: %s\n",
			strings.Join(old, ", "))
	}
	return nil
}
