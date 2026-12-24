package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func newInitCmd() *cobra.Command {
	global := false
	cmd := &cobra.Command{
		Use:   "init [DIR]",
		Short: "Create .rly/ (config, config.local, .gitignore, staging) for a project",
		Long: `Create DIR/.rly/ with a commented config template, a config.local
holding the project's root on the remote (guessed as the same path under
home; edit it if it differs there), a .gitignore that keeps everything but
the config out of git, and the staging dir.

DIR defaults to the root of the enclosing git repo if there is one,
otherwise the current directory. Git is not required. Existing files are
never rewritten; init on an existing project only fills gaps (e.g. after an
rly upgrade). To undo init, delete .rly/.

--global writes ~/.rly/global.config instead, for machine-wide defaults
(the remote target, ssh command, size guard), from any directory. Plain
init whose directory is your home does the same: home is never a project.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if global {
				if len(args) > 0 {
					return fmt.Errorf("rly init --global takes no directory")
				}
				return runInitGlobal("")
			}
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
			if isHome(root) {
				return runInitGlobal("in ~: ")
			}
			r, err := initProject(root)
			if err != nil {
				return err
			}
			if r.nothing() {
				return fmt.Errorf("%s exists; nothing to add, edit it directly", r.p.ConfigFile)
			}
			printInit(r)
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "write ~/.rly/global.config (machine-wide defaults) instead")
	return cmd
}

// runInitGlobal writes the global config and says so; prefix explains why
// a plain init did it.
func runInitGlobal(prefix string) error {
	file, err := initGlobal()
	if err != nil {
		return err
	}
	same := ""
	if prefix != "" {
		same = " (same as rly init --global)"
	}
	fmt.Fprintf(os.Stderr, "rly: %screated global config %s%s\n", prefix, file, same)
	fmt.Fprintln(os.Stderr, `       set target = "<ssh alias>"; projects without their own target use it,`)
	fmt.Fprintln(os.Stderr, "       and so does push --file outside any project")
	return nil
}

// printInit reports what rly init did, as in docs/mocks/cli/init.md.
func printInit(r initResult) {
	out := os.Stderr
	if r.created {
		fmt.Fprintf(out, "rly: created %s%c\n", r.p.RlyDir, filepath.Separator)
		fmt.Fprintln(out, "       config         project settings; edit it, then check it in")
	} else {
		fmt.Fprintf(out, "rly: %s exists\n", r.p.ConfigFile)
	}
	if r.localCreated {
		if r.root != "" {
			fmt.Fprintf(out, "       config.local   remote root = %q (guessed: same\n", r.root)
			fmt.Fprintln(out, "                      path under home on the remote; edit it if it differs there)")
		} else {
			fmt.Fprintln(out, "       config.local   no remote root: this folder isn't under your home;")
			fmt.Fprintln(out, "                      set [remote] root there to the project's path on the remote")
		}
	}
	if r.created {
		fmt.Fprintln(out, "       .gitignore     keeps everything in .rly/ but config out of git")
	}
	if len(r.gitignoreAdded) > 0 {
		fmt.Fprintf(out, "rly: added to .rly/.gitignore: %s\n", strings.Join(r.gitignoreAdded, " "))
	}
	if r.localLacksRoot {
		root := r.root
		if root == "" {
			root = "~/path/to/project"
		}
		fmt.Fprintf(out, "rly: .rly/config.local has no [remote] root; add:\n       [remote]\n       root = %q\n", root)
	}
}
