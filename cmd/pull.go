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
		Long: `Copy each [[pull]] entry's remote folder (relative to [remote] root) into
its local folder with rsync. Only files whose extension is in the entry's
types cross. Pulls are append-only: nothing here is ever deleted, even if
it is gone from the remote. open = true opens the folder afterwards.`,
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
		return fmt.Errorf("nothing to pull: no [[pull]] entries in %s\nadd one, e.g.\n\n  [[pull]]\n  name = \"mockups\"\n  path = \".mockups\"\n  to = \".mockups\"\n  types = [\"html\", \"png\"]", p.ConfigFile)
	case cfg.Remote.Target == "":
		return errors.New("no remote target configured (set [remote] target in config, $RLY_REMOTE, or --remote)")
	case cfg.Remote.Root == "":
		return errNoRemoteRoot(p)
	}
	if _, err := exec.LookPath(rsyncCmd); err != nil {
		return fmt.Errorf("rly pull needs rsync: %w", err)
	}
	failed := 0
	for _, e := range cfg.Pulls {
		src := cfg.Remote.Target + ":" + remotePullPath(cfg.Remote.Root, e.Path)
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
		if e.Open {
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

// remotePullPath joins root and path for rsync. A leading "~/" is dropped:
// rsync paths without a leading "/" are relative to the remote home.
func remotePullPath(root, path string) string {
	if !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "~") {
		path = strings.TrimRight(root, "/") + "/" + path
	}
	path = strings.TrimPrefix(path, "~/")
	if path == "~" {
		path = "."
	}
	return strings.TrimRight(path, "/") + "/"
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
	r := pullResult{dir: p.resolvePath(e.To)}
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
