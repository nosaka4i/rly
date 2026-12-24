// Package cmd holds rly's cobra commands, one file per subcommand, and the
// logic behind them.
package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// Execute runs rly with the process arguments.
func Execute() error {
	return run(os.Args[1:])
}

// run builds a fresh command tree per call so flag state never leaks
// between invocations (tests call it repeatedly). That is why commands are
// built by constructors rather than package-level vars registered in init().
func run(args []string) error {
	root := newRootCmd()
	root.SetArgs(args)
	return root.Execute()
}

// options is the per-invocation flag state shared by all subcommands.
type options struct {
	configFile string
	o          Overrides
	local      bool
	full       bool
	yes        bool
	files      []string
}

func (opts *options) addRemoteFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&opts.o.Remote, "remote", "", "ssh destination: alias, host, or user@host (env RLY_REMOTE)")
	f.StringVar(&opts.o.RemotePath, "remote-path", "", "push to this remote directory for this run, used as-is there (env RLY_REMOTE_PATH)")
}

func (opts *options) addBundleFlags(cmd *cobra.Command) {
	opts.addRemoteFlags(cmd)
	f := cmd.Flags()
	f.StringVar(&opts.o.StagingDir, "staging", "", "local staging directory (env RLY_STAGING)")
	f.StringArrayVar(&opts.o.Logs, "log", nil, "log file or glob to bundle instead of the configured [[logs]]; repeatable (env RLY_LOGS, comma-separated)")
	f.StringVar(&opts.o.MaxBundleBytes, "max-bundle-bytes", "", `ask before bundles larger than this, e.g. "200M" (env RLY_MAX_BUNDLE_BYTES; default 50M)`)
}

func (opts *options) resolve() (*Config, *Project, error) {
	p, err := findProject(opts.configFile)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := loadConfig(p)
	if err != nil {
		return nil, p, err
	}
	if err := cfg.applyOverrides(opts.o); err != nil {
		return nil, p, err
	}
	cfg.applyDefaults(p)
	return cfg, p, nil
}

// resolveForFiles is resolve, except that a missing project is fine (the
// returned project is then nil): push --file only needs a remote, which
// flags or env can supply.
func (opts *options) resolveForFiles() (*Config, *Project, error) {
	cfg, p, err := opts.resolve()
	if err == nil || !errors.Is(err, errNoProject) {
		return cfg, p, err
	}
	cfg, gerr := loadGlobalConfig()
	if gerr != nil {
		return nil, nil, gerr
	}
	if err := cfg.applyOverrides(opts.o); err != nil {
		return nil, nil, err
	}
	cfg.applyDefaults(nil)
	if cfg.Remote.Target == "" {
		return nil, nil, fmt.Errorf("no remote: not in an rly project and no target in %s\npass --remote <ssh target>, or run `rly init --global` and set target there", globalConfigFile())
	}
	return cfg, nil, nil
}

func newRootCmd() *cobra.Command {
	opts := &options{}
	root := &cobra.Command{
		Use:   "rly",
		Short: "Relay short-term project assets between machines over ssh",
		Long: `rly moves short-term assets that don't belong in a repo between the machine
running the code and the machine where you (or an agent) work, over
existing ssh access. Both directions are started from the local side:

  rly push   new log lines and live state (HTTP endpoints, DB backups),
             as one timestamped archive, to the remote
  rly pull   whitelisted files (e.g. mockups) from remote folders, here

Each project directory (a git repo or any other folder) keeps its own
.rly/ directory, laid out the same on both machines: config (checked in),
config.local (personal settings incl. the remote root, gitignored),
bundles/ and files/ (what push delivers), one folder per [[pull]] (e.g.
mocks/), staging/ (bundles being built) and activity.log (what rly did).
rly finds it by walking up from the current directory, like git finds
.git; create it with "rly init".

Machine-wide defaults (the remote target, ssh command, size guard) can go
in ~/.rly/global.config, made by "rly init --global"; it is also what a
push --file outside any project uses.

Precedence: flag > env var > .rly/config.local > .rly/config >
~/.rly/global.config.`,
		Version:       version,
		SilenceErrors: true,
		SilenceUsage:  true,
		// Keep `rly completion` working but out of the usage listing.
		CompletionOptions: cobra.CompletionOptions{HiddenDefaultCmd: true},
	}
	root.PersistentFlags().StringVar(&opts.configFile, "config", "", "config file (env RLY_CONFIG; default: nearest .rly/config)")

	root.AddCommand(
		newPushCmd(opts),
		newPullCmd(opts),
		newInitCmd(),
		newConfigCmd(opts),
		newVersionCmd(),
	)
	return root
}
