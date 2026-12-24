package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newPullCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pull",
		Short: "Pull the configured [[pull]] folders from the remote",
		Long: `Copy each [[pull]] entry's folder, <remote root>/.rly/<name>/ on the
remote, into .rly/<name>/ here with rsync. Only files whose extension is in
the entry's types cross. Pulls are append-only: nothing here is ever
deleted, even if it is gone from the remote. A folder that doesn't exist on
the remote yet is not an error. open = true opens the local folder when
something new arrived.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runPull(opts) },
	}
	cmd.Flags().StringVar(&opts.o.Remote, "remote", "", "ssh destination: alias, host, or user@host (env RLY_REMOTE)")
	return cmd
}

// rsyncCmd and openFunc are swapped in tests.
var (
	rsyncCmd = "rsync"
	openFunc = openFolder
)

// openFolder opens dir in the desktop's file manager, if there is one.
func openFolder(dir string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	path, err := exec.LookPath(opener)
	if err != nil {
		return nil // headless: nothing to open
	}
	return exec.Command(path, dir).Run()
}

// runPull runs every [[pull]] entry in order. A failing entry is reported
// and logged and the others still run; the result is an error if any failed.
func runPull(opts *options) error {
	cfg, p, err := opts.resolve()
	if err != nil {
		return err
	}
	switch {
	case len(cfg.Pulls) == 0:
		return fmt.Errorf("nothing to pull: no [[pull]] entries in %s\nadd one, e.g.\n\n  [[pull]]\n  name  = \"mocks\"\n  types = [\"html\", \"png\", \"jpg\", \"jpeg\", \"gif\", \"svg\", \"webp\"]", p.ConfigFile)
	case cfg.Remote.Target == "":
		return errors.New("no remote target configured (set [remote] target in .rly/config.local or ~/.rly/global.config, $RLY_REMOTE, or --remote)")
	case cfg.Remote.Root == "":
		return errNoRemoteRoot(p)
	}
	if _, err := exec.LookPath(rsyncCmd); err != nil {
		return fmt.Errorf("rly pull needs rsync: %w", err)
	}
	present, err := remotePullFolders(cfg)
	if err != nil {
		return err
	}
	failed := 0
	for _, e := range cfg.Pulls {
		if !present[e.Name] {
			msg := fmt.Sprintf("%s: nothing yet (no %s/%s/ on %s)", e.Name, rlyDirName, e.Name, cfg.Remote.Target)
			fmt.Fprintln(os.Stderr, "rly: pulled", msg)
			logActivity(p, "pull", "ok", msg)
			continue
		}
		src := cfg.Remote.Target + ":" + remotePullPath(cfg.Remote.Root, e.Name)
		r, err := pullEntry(cfg, p, e, src)
		if err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "rly: pull %s: %v\n", e.Name, err)
			logActivity(p, "pull", "failed", fmt.Sprintf("%s: %v", e.Name, err))
			continue
		}
		msg := fmt.Sprintf("%s: %s ← %s", e.Name, r, src)
		fmt.Fprintln(os.Stderr, "rly: pulled", msg)
		logActivity(p, "pull", "ok", msg)
		if e.Open && r.added+r.updated > 0 {
			if err := openFunc(r.dir); err != nil {
				fmt.Fprintf(os.Stderr, "rly: warning: can't open %s: %v\n", r.dir, err)
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d pull(s) failed", failed, len(cfg.Pulls))
	}
	return nil
}

// remotePullFolders checks, over one ssh connection, that the remote root
// exists and which .rly/<name> pull folders exist under it.
func remotePullFolders(cfg *Config) (map[string]bool, error) {
	root := strings.TrimRight(cfg.Remote.Root, "/")
	var names []string
	for _, e := range cfg.Pulls {
		names = append(names, shellQuote(e.Name))
	}
	script := fmt.Sprintf("cd %s 2>/dev/null || exit %d; for d in %s; do test -d %s/\"$d\" && echo \"$d\"; done; exit 0",
		remoteDirExpr(root), exitNoRoot, strings.Join(names, " "), rlyDirName)
	cmd := sshCommand(cfg, script)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == exitNoRoot {
			return nil, fmt.Errorf("pull from %s failed: %s doesn't exist there\nset [remote] root in .rly/config.local to the project's path on %s", cfg.Remote.Target, root, cfg.Remote.Target)
		}
		return nil, fmt.Errorf("pull from %s failed: %w", cfg.Remote.Target, err)
	}
	present := map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			present[l] = true
		}
	}
	return present, nil
}

// remotePullPath is <root>/.rly/<name>/ for rsync. A leading "~/" is
// dropped: rsync paths without a leading "/" are relative to the remote home.
func remotePullPath(root, name string) string {
	path := strings.TrimRight(root, "/") + "/" + rlyDirName + "/" + name + "/"
	if root == "~" || strings.HasPrefix(root, "~/") {
		path = strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/")
	}
	return path
}

type pullResult struct {
	dir            string
	added, updated int
	bytes          int64
}

func (r pullResult) String() string {
	if r.added == 0 && r.updated == 0 {
		return "nothing new"
	}
	return fmt.Sprintf("%d new, %d updated (%s)", r.added, r.updated, formatSize(r.bytes))
}

// pullEntry rsyncs one entry's whitelisted files into its local folder,
// append-only, and reports what changed there.
func pullEntry(cfg *Config, p *Project, e PullEntry, src string) (pullResult, error) {
	r := pullResult{dir: filepath.Join(p.RlyDir, e.Name)}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return r, err
	}
	before, err := listFiles(r.dir)
	if err != nil {
		return r, err
	}
	// No --delete: removing a file on the remote never removes it here.
	args := []string{"-a", "-z", "-m", "-e", cfg.Remote.SSH, "--include=*/"}
	for _, t := range e.Types {
		args = append(args, "--include=*."+t)
	}
	args = append(args, "--exclude=*", src, r.dir+"/")
	cmd := exec.Command(rsyncCmd, args...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return r, fmt.Errorf("rsync from %s failed: %w", src, err)
	}
	// Compare listings rather than parse rsync output, which differs
	// between rsync and macOS's openrsync.
	after, err := listFiles(r.dir)
	if err != nil {
		return r, err
	}
	for path, a := range after {
		b, ok := before[path]
		switch {
		case !ok:
			r.added++
		case a.size != b.size || !a.mtime.Equal(b.mtime):
			r.updated++
		default:
			continue
		}
		r.bytes += a.size
	}
	return r, nil
}

type fileStamp struct {
	size  int64
	mtime time.Time
}

// listFiles maps each regular file under dir (relative path) to its size
// and modification time.
func listFiles(dir string) (map[string]fileStamp, error) {
	out := map[string]fileStamp{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[rel] = fileStamp{size: fi.Size(), mtime: fi.ModTime()}
		return nil
	})
	return out, err
}
