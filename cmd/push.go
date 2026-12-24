package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// bundleOnlyFlags can't be combined with push --file.
var bundleOnlyFlags = []string{"full", "local", "yes", "log", "max-bundle-bytes", "staging"}

func newPushCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "push",
		Short: "Push what's new (logs, state) to the remote, or one file with --file",
		Long: `Gather what is new since the previous bundle — appended log lines, and
HTTP responses or snapshot outputs whose content changed — into one
timestamped archive in the staging dir, then push it. Nothing new means no
bundle. Progress is tracked in .rly/state.json; bundles whose push failed
or was skipped (--local) stay pending and are pushed (oldest first) on the
next run, so each piece of data is sent exactly once. --full sends
everything.

A bundle larger than max_bundle_bytes (uncompressed; default 50M) needs
confirmation: rly asks when run from a terminal and refuses otherwise,
unless --yes is given. --full bundles are never limited.

--file PATH (repeatable) pushes those files as-is instead, each as
<timestamp>-<name>, skipping all gathering and the staging dir. It works
outside any project when the remote is given via --remote or RLY_REMOTE.

Bundles land in <remote root>/.rly/bundles/, files in <remote root>/.rly/files/
(~/.rly/files/ outside any project). The remote root must already exist
there. --remote-path sends this run somewhere else, used as-is on the remote.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("rly push takes no arguments; to push a file use: rly push --file %s", args[0])
			}
			if len(opts.files) == 0 {
				return runBundle(opts)
			}
			for _, f := range bundleOnlyFlags {
				if cmd.Flags().Changed(f) {
					return fmt.Errorf("--file can't be combined with --%s: it pushes the given files as-is, without bundling", f)
				}
			}
			return runPushFiles(opts)
		},
	}
	opts.addBundleFlags(cmd)
	f := cmd.Flags()
	f.StringArrayVar(&opts.files, "file", nil, "push this file as-is instead of a bundle; repeatable")
	f.BoolVar(&opts.local, "local", false, "build the bundle locally only (it stays pending for the next push)")
	f.BoolVar(&opts.full, "full", false, "include everything from the start of each log, with no size limit")
	f.BoolVarP(&opts.yes, "yes", "y", false, "send a bundle over max_bundle_bytes without asking")
	return cmd
}

// nowFunc is swapped in tests to give bundles distinct timestamps.
var nowFunc = time.Now

// stdinIsTerminal and promptIn are swapped in tests to drive the size
// prompt without a real terminal.
var (
	stdinIsTerminal = func() bool {
		fi, err := os.Stdin.Stat()
		return err == nil && fi.Mode()&os.ModeCharDevice != 0
	}
	promptIn io.Reader = os.Stdin
)

// confirmSize returns the over-limit policy for a bundle: --yes proceeds,
// a terminal gets asked, anything else is refused with a hint.
func confirmSize(cfg *Config, yes bool) sizeCheck {
	return func(total int64) error {
		if yes {
			return nil
		}
		desc := fmt.Sprintf("bundle would be %s (~%s compressed), over max_bundle_bytes %s",
			formatSize(total), formatSize(total/10), formatSize(int64(cfg.MaxBundleBytes)))
		if !stdinIsTerminal() {
			return fmt.Errorf("%s; nothing bundled\nrerun with --yes to send it anyway, raise --max-bundle-bytes, or use --full", desc)
		}
		fmt.Fprintf(os.Stderr, "rly: %s; continue? [y/N] ", desc)
		answer, _ := bufio.NewReader(promptIn).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "y", "yes":
			return nil
		}
		return errAborted
	}
}

// runBundle pushes any bundles left pending by earlier failed or skipped
// pushes, then builds and pushes a bundle of what is new since the last
// one. State advances as soon as an archive is written, so every byte of
// data lands in exactly one bundle; unpushed archives stay pending.
func runBundle(opts *options) error {
	cfg, p, err := opts.resolve()
	if err != nil {
		return err
	}
	pushing := !opts.local && cfg.Remote.Target != ""
	var dest pushDest
	if pushing {
		if dest, err = cfg.pushDest(p, bundlesName); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(cfg.StagingDir, 0o755); err != nil {
		return err
	}
	statePath := filepath.Join(p.RlyDir, stateName)
	st, err := loadState(statePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rly: warning: %v; treating this as the first bundle\n", err)
	}

	var pushErr error
	if pushing {
		pushErr = pushPending(cfg, dest, p, st, statePath)
	}
	act := func(outcome, detail string) { logActivity(p, "push", outcome, detail) }

	fmt.Fprintln(os.Stderr, "rly: bundling")
	archive, ns, err := buildBundle(cfg, st, opts.full, nowFunc(), confirmSize(cfg, opts.yes))
	if errors.Is(err, errAborted) {
		fmt.Fprintln(os.Stderr, "rly:", err)
		act("aborted", "over max_bundle_bytes, declined at the prompt; nothing bundled")
		return pushErr
	}
	if err != nil {
		act("failed", firstLine(err))
		return err
	}
	if archive == "" {
		if err := ns.save(statePath); err != nil {
			return fmt.Errorf("save state: %w", err)
		}
		last := st.LastBundle
		if last == "" {
			last = "(no previous bundle)"
		}
		fmt.Fprintln(os.Stderr, "rly: nothing new since", last)
		if pushErr != nil {
			act("failed", fmt.Sprintf("nothing new since %s; %s; %d pending", last, firstLine(pushErr), len(ns.Pending)))
		} else {
			act("nothing", "nothing new since "+last)
		}
		return pushErr
	}
	name := filepath.Base(archive)
	size := fileSize(archive)
	ns.Pending = append(ns.Pending, name)
	if err := ns.save(statePath); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	fmt.Fprintln(os.Stderr, "rly: wrote", archive)

	switch {
	case pushErr != nil:
		act("failed", fmt.Sprintf("%s %s not pushed: %s; %d pending", name, size, firstLine(pushErr), len(ns.Pending)))
		return fmt.Errorf("%w; %d bundle(s) pending, will retry next run", pushErr, len(ns.Pending))
	case opts.local:
		fmt.Fprintf(os.Stderr, "rly: not pushed (--local); %d bundle(s) pending for the next push\n", len(ns.Pending))
		act("local", fmt.Sprintf("%s %s kept locally (--local); %d pending", name, size, len(ns.Pending)))
		return nil
	case cfg.Remote.Target == "":
		fmt.Fprintf(os.Stderr, "rly: no remote target configured; %d bundle(s) pending locally\n", len(ns.Pending))
		act("local", fmt.Sprintf("%s %s kept locally (no remote target); %d pending", name, size, len(ns.Pending)))
		return nil
	}
	if err := pushFile(cfg, dest, archive, name); err != nil {
		act("failed", fmt.Sprintf("%s %s: %s; %d pending", name, size, firstLine(err), len(ns.Pending)))
		return fmt.Errorf("%w\n(bundle kept at %s; pending, will retry next run)", err, archive)
	}
	ns.Pending = slices.DeleteFunc(ns.Pending, func(n string) bool { return n == name })
	if err := ns.save(statePath); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	fmt.Fprintln(os.Stderr, "rly: pushed to", remoteDisplay(cfg, dest, name))
	act("ok", fmt.Sprintf("%s %s → %s", name, size, remoteDisplay(cfg, dest, "")))
	return nil
}

// firstLine is err's message up to its first newline (hints follow it).
func firstLine(err error) string {
	s, _, _ := strings.Cut(err.Error(), "\n")
	return s
}

// pushPending pushes earlier unpushed bundles oldest first, stopping at the
// first failure so order is preserved. State is saved after each push.
func pushPending(cfg *Config, dest pushDest, p *Project, st *State, statePath string) error {
	for len(st.Pending) > 0 {
		name := st.Pending[0]
		archive := filepath.Join(cfg.StagingDir, name)
		if _, err := os.Stat(archive); err != nil {
			fmt.Fprintf(os.Stderr, "rly: warning: pending bundle %s is missing from %s; dropping it\n", name, cfg.StagingDir)
		} else if err := pushFile(cfg, dest, archive, name); err != nil {
			return fmt.Errorf("pending bundle %s: %w", name, err)
		} else {
			fmt.Fprintln(os.Stderr, "rly: pushed pending", remoteDisplay(cfg, dest, name))
			logActivity(p, "push", "ok", fmt.Sprintf("%s %s (pending) → %s", name, fileSize(archive), remoteDisplay(cfg, dest, "")))
		}
		st.Pending = st.Pending[1:]
		if err := st.save(statePath); err != nil {
			return fmt.Errorf("save state: %w", err)
		}
	}
	return nil
}

// runPushFiles pushes each --file as <timestamp>-<name>, without touching
// staging or state. All files are checked before any is sent.
func runPushFiles(opts *options) error {
	seen := map[string]string{}
	for _, local := range opts.files {
		st, err := os.Stat(local)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", local)
		}
		base := filepath.Base(local)
		if prev, ok := seen[base]; ok {
			return fmt.Errorf("%s and %s would both be pushed as <timestamp>-%s; push them separately", prev, local, base)
		}
		seen[base] = local
	}
	cfg, p, err := opts.resolveForFiles()
	if err != nil {
		return err
	}
	dest, err := cfg.pushDest(p, filesName)
	if err != nil {
		return err
	}
	stamp := nowFunc().Format(timestampLayout)
	for _, local := range opts.files {
		name := stamp + "-" + filepath.Base(local)
		if err := pushFile(cfg, dest, local, name); err != nil {
			logActivity(p, "push --file", "failed", fmt.Sprintf("%s: %s", filepath.Base(local), firstLine(err)))
			return err
		}
		fmt.Fprintln(os.Stderr, "rly: pushed to", remoteDisplay(cfg, dest, name))
		logActivity(p, "push --file", "ok", fmt.Sprintf("%s %s → %s", filepath.Base(local), fileSize(local), remoteDisplay(cfg, dest, name)))
	}
	return nil
}
