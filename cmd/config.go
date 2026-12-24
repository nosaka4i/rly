package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func newConfigCmd(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Print the resolved configuration and where each value came from",
		Long: `Print every resolved setting with its origin as a trailing comment:
~/.rly/global.config, .rly/config, .rly/config.local, an env var, a flag,
or the default. Precedence, highest first: flag > env > .rly/config.local
> .rly/config > ~/.rly/global.config > default. Also shows where pushes land
and where each pull comes from. Outside a project, only the global config
and defaults apply. The output is valid TOML.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfig(opts, os.Stdout)
		},
	}
	opts.addBundleFlags(cmd)
	return cmd
}

// runConfig prints the resolved config, as in docs/mocks/cli/config.md.
func runConfig(opts *options, w io.Writer) error {
	cfg, p, err := opts.resolve()
	if errors.Is(err, errNoProject) {
		p = nil
		cfg, err = loadGlobalConfig()
		if err == nil {
			err = cfg.applyOverrides(opts.o)
		}
		if err == nil {
			cfg.applyDefaults(nil)
		}
	}
	if err != nil {
		return err
	}
	origins, read, err := configOrigins(p)
	if err != nil {
		return err
	}
	for key, o := range overrideOrigins(opts.o) {
		origins[key] = o
	}
	pr := &configPrinter{w: w, origins: origins, p: p}

	if p != nil {
		fmt.Fprintf(w, "# project root: %s\n", p.Root)
	} else {
		cwd, _ := os.Getwd()
		fmt.Fprintf(w, "# no project here (no %s/%s above %s)\n", rlyDirName, configName, cwd)
	}
	switch {
	case len(read) > 0:
		for i, f := range read {
			label := "#               "
			if i == 0 {
				label = "# read:         "
			}
			fmt.Fprintln(w, label+f)
		}
	default:
		fmt.Fprintf(w, "# no global config (%s); run: rly init --global\n", tilde(globalConfigFile()))
	}

	// Top-level keys first: in TOML anything after [remote] belongs to it.
	fmt.Fprintln(w)
	pr.kv("max_bundle_bytes", "max_bundle_bytes", quote(formatSize(int64(cfg.MaxBundleBytes))))
	if p != nil {
		pr.kv("staging_dir", "staging_dir", quote(pr.local(cfg.StagingDir)))
	}

	fmt.Fprintln(w, "\n[remote]")
	if cfg.Remote.Target != "" {
		pr.kv("target", "remote.target", quote(cfg.Remote.Target))
	} else {
		fmt.Fprintln(w, "# target not set: pass --remote, or run rly init --global")
	}
	if p != nil {
		if cfg.Remote.Root != "" {
			pr.kv("root", "remote.root", quote(cfg.Remote.Root))
		} else {
			fmt.Fprintln(w, "# root not set: run rly init")
		}
	}
	pr.kv("ssh", "remote.ssh", quote(cfg.Remote.SSH))

	pr.destinations(cfg)

	for _, l := range cfg.Logs {
		pr.table("log")
		pr.kv("path", "", quote(pr.local(l.Path)))
		if l.Name != "" {
			pr.kv("name", "", quote(l.Name))
		}
		if len(l.Skip) > 0 {
			pr.kv("skip", "", quoteList(l.Skip))
		}
	}
	for _, h := range cfg.HTTP {
		pr.table("http")
		pr.kv("name", "", quote(h.Name))
		pr.kv("url", "", quote(h.URL))
		if h.Timeout != "" {
			pr.kv("timeout", "", quote(h.Timeout))
		}
	}
	for _, s := range cfg.Snapshots {
		pr.table("snapshot")
		if s.Name != "" {
			pr.kv("name", "", quote(s.Name))
		}
		pr.kv("command", "", quote(s.Command))
		pr.kv("output", "", quote(s.Output))
		if s.Dir != "" && (p == nil || s.Dir != p.Root) {
			pr.kv("dir", "", quote(pr.local(s.Dir)))
		}
		if s.Timeout != "" {
			pr.kv("timeout", "", quote(s.Timeout))
		}
	}
	for _, e := range cfg.Pulls {
		pr.table("pull")
		pr.kv("name", "", quote(e.Name))
		pr.kv("types", "", quoteList(e.Types))
		if e.Open {
			pr.kv("open", "", "true")
		}
	}
	return nil
}

// configPrinter writes "key = value" lines with the origin aligned as a
// trailing TOML comment.
type configPrinter struct {
	w       io.Writer
	origins map[string]string
	p       *Project
}

const originColumn = 52

func (pr *configPrinter) kv(key, originKey, value string) {
	line := key + " = " + value
	if originKey == "" {
		fmt.Fprintln(pr.w, line)
		return
	}
	origin := pr.origins[originKey]
	if origin == "" {
		origin = "default"
	}
	pad := originColumn - len(line)
	if pad < 1 {
		pad = 1
	}
	fmt.Fprintf(pr.w, "%s%s# %s\n", line, strings.Repeat(" ", pad), origin)
}

// table starts a [[name]] entry, tagged with the file the list came from.
func (pr *configPrinter) table(name string) {
	line := "[[" + name + "]]"
	origin := pr.origins[name]
	if origin == "" {
		origin = "default"
	}
	fmt.Fprintf(pr.w, "\n%s%s# %s\n", line, strings.Repeat(" ", originColumn-len(line)), origin)
}

func (pr *configPrinter) destinations(cfg *Config) {
	w := pr.w
	where := cfg.Remote.Target
	if where == "" {
		where = "the remote"
	}
	fmt.Fprintf(w, "\n# pushes land in (on %s)\n", where)
	kinds := []string{bundlesName, filesName}
	if pr.p == nil {
		kinds = []string{filesName}
	}
	for _, kind := range kinds {
		d, err := cfg.pushDest(pr.p, kind)
		if err != nil {
			fmt.Fprintf(w, "#   %-8s ? (no [remote] root)\n", kind)
			continue
		}
		fmt.Fprintf(w, "#   %-8s %s/\n", kind, d.dir)
	}
	if len(cfg.Pulls) == 0 || pr.p == nil {
		return
	}
	fmt.Fprintln(w, "# pulls land in (here)")
	for _, e := range cfg.Pulls {
		src := "?"
		if cfg.Remote.Root != "" {
			src = where + ":" + strings.TrimRight(cfg.Remote.Root, "/") + "/" + rlyDirName + "/" + e.Name + "/"
		}
		fmt.Fprintf(w, "#   %-8s %s/%s/  <- %s\n", e.Name, rlyDirName, e.Name, src)
	}
}

// local shows a local path relative to the project root when it is inside
// it, else with ~ for the home directory.
func (pr *configPrinter) local(path string) string {
	if pr.p != nil {
		if rel, err := filepath.Rel(pr.p.Root, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return tilde(path)
}

// tilde writes paths under $HOME as ~/...
func tilde(path string) string {
	home := homeDir()
	if rel, err := filepath.Rel(home, path); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "~/" + filepath.ToSlash(rel)
	}
	return path
}

func quote(s string) string { return fmt.Sprintf("%q", s) }

func quoteList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// configOrigins maps each config key (remote.target, max_bundle_bytes, log,
// pull, ...) to the file that set it last, and lists the files read. A list
// key's origin is the file whose list won (lists replace, never merge).
func configOrigins(p *Project) (map[string]string, []string, error) {
	origins := map[string]string{}
	var read []string
	layer := func(m map[string]any, label, shown string) {
		if len(m) == 0 && shown == "" {
			return
		}
		read = append(read, shown)
		for k, v := range m {
			if sub, ok := v.(map[string]any); ok {
				for sk := range sub {
					origins[k+"."+sk] = label
				}
				continue
			}
			origins[k] = label
		}
	}
	if _, err := os.Stat(globalConfigFile()); err == nil {
		m, err := readGlobal()
		if err != nil {
			return nil, nil, err
		}
		layer(m, "~/.rly/global.config", globalConfigFile())
	}
	if p == nil {
		return origins, read, nil
	}
	for _, f := range []string{p.ConfigFile, p.localConfigFile()} {
		m, err := readLayer(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		label := f
		if rel, err := filepath.Rel(p.Root, f); err == nil && !strings.HasPrefix(rel, "..") {
			label = filepath.ToSlash(rel)
		}
		layer(m, label, label)
	}
	return origins, read, nil
}

// overrideOrigins names the env var or flag behind each overridden key.
func overrideOrigins(o Overrides) map[string]string {
	out := map[string]string{}
	set := func(key, env, flag, flagValue string) {
		switch {
		case flagValue != "":
			out[key] = "flag --" + flag
		case os.Getenv(env) != "":
			out[key] = "env " + env
		}
	}
	set("remote.target", "RLY_REMOTE", "remote", o.Remote)
	set("staging_dir", "RLY_STAGING", "staging", o.StagingDir)
	set("max_bundle_bytes", "RLY_MAX_BUNDLE_BYTES", "max-bundle-bytes", o.MaxBundleBytes)
	logs := ""
	if len(o.Logs) > 0 {
		logs = "x"
	}
	set("log", "RLY_LOGS", "log", logs)
	return out
}
