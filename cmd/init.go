package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init [DIR]",
		Short: "Create .rly/ (config, .gitignore, staging) for a project",
		Long: `Create DIR/.rly/ with a commented config template, a .gitignore for the
staging dir, inbox, state, activity log and config.local, and the staging
dir itself.

DIR defaults to the root of the enclosing git repo if there is one,
otherwise the current directory. Git is not required. An existing
.rly/config is never overwritten; init on an existing project only adds
lines missing from .rly/.gitignore (e.g. after an rly upgrade).`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root := ""
			if len(args) == 1 {
				root = expandHome(args[0])
			} else {
				cwd, err := os.Getwd()
				if err != nil {
					return err
				}
				root = findGitRoot(cwd)
				if root == "" {
					root = cwd
				}
			}
			root, err := filepath.Abs(root)
			if err != nil {
				return err
			}
			p, added, err := initProject(root)
			if err != nil {
				return err
			}
			if len(added) > 0 {
				fmt.Fprintf(os.Stderr, "rly: %s exists; added to .rly/.gitignore: %s\n", p.ConfigFile, strings.Join(added, " "))
				return nil
			}
			fmt.Fprintf(os.Stderr, "rly: created %s\nrly: edit %s, then check it in\n", p.RlyDir, p.ConfigFile)
			return nil
		},
	}
}
