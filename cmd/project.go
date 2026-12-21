package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	rlyDirName      = ".rly"
	configName      = "config"
	localConfigName = "config.local"
	stagingName     = "staging"
	// Size guard for one bundle's uncompressed data (~5MB gzipped at ~10:1).
	defaultMaxBundleBytes = 50 << 20
	// Pushes land in <remote root>/.rly/inbox; a project-less push --file,
	// which has no root, lands in ~/.rly/inbox.
	remoteInbox        = ".rly/inbox"
	defaultRemoteBase  = "~/.rly/inbox"
	defaultHTTPTimeout = 10 * time.Second
	defaultSnapTimeout = 2 * time.Minute
)

// Config is the merged shape of .rly/config and .rly/config.local. Env vars
// and flags only override individual values for one invocation.
type Config struct {
	StagingDir string `toml:"staging_dir"`
	// MaxBundleBytes bounds a bundle's uncompressed size before rly asks
	// (or, without a terminal, refuses); --full is exempt.
	MaxBundleBytes ByteSize         `toml:"max_bundle_bytes"`
	Remote         RemoteConfig     `toml:"remote"`
	Logs           []LogSource      `toml:"logs"`
	HTTP           []HTTPTarget     `toml:"http"`
	Snapshots      []SnapshotConfig `toml:"snapshot"`
	Pulls          []PullEntry      `toml:"pull"`
}

type RemoteConfig struct {
	// Target is anything ssh accepts as a destination: an alias from
	// ~/.ssh/config, host, or user@host.
	Target string `toml:"target"`
	// Root is the project's root on the remote. It defaults to the local
	// project root's path relative to $HOME, which the remote resolves
	// against its own home (both machines keep repos at the same place).
	Root string `toml:"root"`
	// Path is where pushes land on the remote side; "~/" is expanded
	// remotely and a relative path is relative to the remote home.
	// Defaults to <root>/.rly/inbox.
	Path string `toml:"path"`
	// SSH is the ssh command to use, e.g. "ssh -p 2222". Defaults to "ssh".
	SSH string `toml:"ssh"`
}

// PullEntry is one [[pull]] entry: a folder on the remote whose files of
// the listed types are copied (append-only) into a local folder.
type PullEntry struct {
	Name string `toml:"name"`
	// Path is the remote folder, relative to [remote] root unless absolute.
	Path string `toml:"path"`
	// To is the local folder, relative to the project root.
	To string `toml:"to"`
	// Types is the required whitelist of file extensions, without dots.
	Types []string `toml:"types"`
	// Open opens the local folder after the pull (open / xdg-open).
	Open bool `toml:"open,omitempty"`
}

// validatePulls checks [[pull]] entries and normalizes their types.
func validatePulls(pulls []PullEntry, file string) error {
	seen := map[string]bool{}
	for i := range pulls {
		e := &pulls[i]
		switch {
		case e.Name == "":
			return fmt.Errorf("%s: [[pull]] entry %d has no name", file, i+1)
		case seen[e.Name]:
			return fmt.Errorf("%s: two [[pull]] entries are named %q", file, e.Name)
		case e.Path == "":
			return fmt.Errorf("%s: [[pull]] %q has no path (the remote folder)", file, e.Name)
		case e.To == "":
			return fmt.Errorf("%s: [[pull]] %q has no to (the local folder)", file, e.Name)
		case len(e.Types) == 0:
			return fmt.Errorf("%s: [[pull]] %q has no types; list the file extensions to pull, e.g. types = [\"html\", \"png\"]", file, e.Name)
		}
		seen[e.Name] = true
		for j, t := range e.Types {
			t = strings.TrimPrefix(strings.TrimSpace(t), ".")
			if t == "" || strings.ContainsAny(t, `/\`) || hasGlobMeta(t) {
				return fmt.Errorf("%s: [[pull]] %q: type %q must be a plain file extension like \"png\"", file, e.Name, e.Types[j])
			}
			e.Types[j] = t
		}
	}
	return nil
}

// LogSource is one [[logs]] entry: a log file or a glob of them, wherever
// they live. There is no default source.
type LogSource struct {
	// Path is a file or a glob; relative paths resolve from the project root.
	Path string `toml:"path"`
	// Name is the file's name inside the bundle (logs/<name>); only valid
	// when Path is a single file. Defaults to the file's base name.
	Name string `toml:"name,omitempty"`
	// Skip lists names or globs to exclude; "foo" also matches "foo.log".
	Skip []string `toml:"skip,omitempty"`
}

// hasGlobMeta reports whether path contains glob metacharacters.
func hasGlobMeta(path string) bool {
	return strings.ContainsAny(path, `*?[`)
}

// validateLogs checks [[logs]] entries as written in the config.
func validateLogs(sources []LogSource, file string) error {
	for i, s := range sources {
		switch {
		case s.Path == "":
			return fmt.Errorf("%s: [[logs]] entry %d has no path", file, i+1)
		case s.Name == "":
		case hasGlobMeta(s.Path):
			return fmt.Errorf("%s: [[logs]] path %q is a glob, so it can't have name %q (name is for a single file)", file, s.Path, s.Name)
		case s.Name == "." || s.Name == ".." || filepath.Base(s.Name) != s.Name:
			return fmt.Errorf("%s: [[logs]] name %q must be a plain file name", file, s.Name)
		}
	}
	return nil
}

const oldLogsFormat = `the [logs] table (dir/pattern/skip) was replaced by a list of log sources; use e.g.

  [[logs]]
  path = "logs/*.log"       # file or glob, relative to the project root
  skip = ["noisy"]          # optional

  [[logs]]
  path = "~/.ollama/logs/server.log"
  name = "ollama.log"       # optional name inside the bundle`

type HTTPTarget struct {
	Name    string `toml:"name"`
	URL     string `toml:"url"`
	Timeout string `toml:"timeout"`
}

type SnapshotConfig struct {
	Name    string `toml:"name"`
	Command string `toml:"command"`
	Output  string `toml:"output"`
	Dir     string `toml:"dir"`
	Timeout string `toml:"timeout"`
}

// Overrides holds per-invocation values from flags; empty means "not set".
type Overrides struct {
	StagingDir     string
	Remote         string
	RemotePath     string
	Logs           []string // replaces the configured log sources
	MaxBundleBytes string
}

// Project locates a project directory's .rly (a git repo or any folder).
// Relative paths in its config are resolved against Root, never against the
// working directory.
type Project struct {
	Root       string // directory containing .rly
	RlyDir     string // Root/.rly
	ConfigFile string // RlyDir/config, or an explicit --config/RLY_CONFIG
}

func (p *Project) localConfigFile() string {
	return filepath.Join(filepath.Dir(p.ConfigFile), localConfigName)
}

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func expandHome(p string) string {
	if p == "~" {
		return homeDir()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir(), p[2:])
	}
	return p
}

var errNoProject = errors.New("not in an rly project")

// findProject resolves the config file: flag > RLY_CONFIG > nearest
// .rly/config walking up from the working directory, like git finds .git.
func findProject(flagValue string) (*Project, error) {
	explicit := flagValue
	if explicit == "" {
		explicit = os.Getenv("RLY_CONFIG")
	}
	if explicit != "" {
		cfg, err := filepath.Abs(expandHome(explicit))
		if err != nil {
			return nil, err
		}
		rlyDir := filepath.Dir(cfg)
		return &Project{Root: filepath.Dir(rlyDir), RlyDir: rlyDir, ConfigFile: cfg}, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		cfg := filepath.Join(dir, rlyDirName, configName)
		if st, err := os.Stat(cfg); err == nil && st.Mode().IsRegular() {
			return &Project{Root: dir, RlyDir: filepath.Join(dir, rlyDirName), ConfigFile: cfg}, nil
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return nil, fmt.Errorf("%w: no %s/%s in %s or any parent directory\nrun `rly init` in your project directory first", errNoProject, rlyDirName, configName, cwd)
}

// loadConfig reads .rly/config and overlays .rly/config.local if present:
// tables merge key by key, any other value (including arrays) replaces.
func loadConfig(p *Project) (*Config, error) {
	merged := map[string]any{}
	if _, err := toml.DecodeFile(p.ConfigFile, &merged); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("config file %s not found\nrun `rly init` first", p.ConfigFile)
		}
		return nil, fmt.Errorf("parse %s: %w", p.ConfigFile, err)
	}
	local := map[string]any{}
	if _, err := toml.DecodeFile(p.localConfigFile(), &local); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("parse %s: %w", p.localConfigFile(), err)
	}
	for file, m := range map[string]map[string]any{p.ConfigFile: merged, p.localConfigFile(): local} {
		if _, old := m["logs"].(map[string]any); old {
			return nil, fmt.Errorf("%s: %s", file, oldLogsFormat)
		}
	}
	mergeMaps(merged, local)

	var buf strings.Builder
	if err := toml.NewEncoder(&buf).Encode(merged); err != nil {
		return nil, err
	}
	cfg := &Config{}
	if _, err := toml.Decode(buf.String(), cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p.ConfigFile, err)
	}
	if err := validateLogs(cfg.Logs, p.ConfigFile); err != nil {
		return nil, err
	}
	if err := validatePulls(cfg.Pulls, p.ConfigFile); err != nil {
		return nil, err
	}
	return cfg, nil
}

func mergeMaps(dst, src map[string]any) {
	for k, v := range src {
		if sv, ok := v.(map[string]any); ok {
			if dv, ok := dst[k].(map[string]any); ok {
				mergeMaps(dv, sv)
				continue
			}
		}
		dst[k] = v
	}
}

// applyOverrides layers env vars, then flags, over the file config. Paths
// given this way are relative to the working directory, as typed.
func (c *Config) applyOverrides(o Overrides) error {
	set := func(dst *string, env, flag string, isPath bool) {
		v := os.Getenv(env)
		if flag != "" {
			v = flag
		}
		if v == "" {
			return
		}
		if isPath {
			if abs, err := filepath.Abs(expandHome(v)); err == nil {
				v = abs
			}
		}
		*dst = v
	}
	set(&c.StagingDir, "RLY_STAGING", o.StagingDir, true)
	set(&c.Remote.Target, "RLY_REMOTE", o.Remote, false)
	set(&c.Remote.Path, "RLY_REMOTE_PATH", o.RemotePath, false)

	logs := o.Logs
	if len(logs) == 0 {
		// Comma-separated only, so paths may contain spaces.
		for _, l := range strings.Split(os.Getenv("RLY_LOGS"), ",") {
			if l = strings.TrimSpace(l); l != "" {
				logs = append(logs, l)
			}
		}
	}
	if len(logs) > 0 {
		c.Logs = nil
		for _, l := range logs {
			if abs, err := filepath.Abs(expandHome(l)); err == nil {
				l = abs
			}
			c.Logs = append(c.Logs, LogSource{Path: l})
		}
	}

	maxBundle := ""
	set(&maxBundle, "RLY_MAX_BUNDLE_BYTES", o.MaxBundleBytes, false)
	if maxBundle != "" {
		n, err := parseSize(maxBundle)
		if err != nil {
			return fmt.Errorf("max bundle bytes: %w", err)
		}
		c.MaxBundleBytes = ByteSize(n)
	}
	return nil
}

// resolvePath expands ~ and anchors relative paths at the project root.
func (p *Project) resolvePath(path string) string {
	path = expandHome(path)
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(p.Root, path)
}

func (c *Config) applyDefaults(p *Project) {
	if c.MaxBundleBytes <= 0 {
		c.MaxBundleBytes = defaultMaxBundleBytes
	}
	if c.Remote.SSH == "" {
		c.Remote.SSH = "ssh"
	}
	if p == nil {
		// Project-less push --file: no root to mirror, nothing below applies.
		if c.Remote.Path == "" {
			c.Remote.Path = defaultRemoteBase
		}
		return
	}
	if c.Remote.Root == "" {
		// Empty if the project is outside $HOME; push and pull then ask for
		// [remote] root or path.
		c.Remote.Root = homeRelative(p.Root)
	}
	if c.Remote.Path == "" && c.Remote.Root != "" {
		c.Remote.Path = strings.TrimRight(c.Remote.Root, "/") + "/" + remoteInbox
	}
	if c.StagingDir == "" {
		c.StagingDir = filepath.Join(p.RlyDir, stagingName)
	}
	c.StagingDir = p.resolvePath(c.StagingDir)
	for i := range c.Logs {
		c.Logs[i].Path = p.resolvePath(c.Logs[i].Path)
	}
	for i := range c.Snapshots {
		if c.Snapshots[i].Dir == "" {
			c.Snapshots[i].Dir = p.Root
		}
		c.Snapshots[i].Dir = p.resolvePath(c.Snapshots[i].Dir)
	}
}

// homeRelative returns dir relative to $HOME in slash form, or "" if dir is
// not strictly inside it. Symlinks are resolved if the plain paths don't
// match (e.g. /home vs /System/Volumes/Data/home).
func homeRelative(dir string) string {
	rel := func(home, d string) string {
		r, err := filepath.Rel(home, d)
		if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return ""
		}
		return filepath.ToSlash(r)
	}
	home := homeDir()
	if r := rel(home, dir); r != "" {
		return r
	}
	h, err1 := filepath.EvalSymlinks(home)
	d, err2 := filepath.EvalSymlinks(dir)
	if err1 != nil || err2 != nil {
		return ""
	}
	return rel(h, d)
}

// errNoRemoteRoot explains why a remote root or path couldn't be derived.
func errNoRemoteRoot(p *Project) error {
	return fmt.Errorf("can't tell where %s lives on the remote: it isn't under $HOME\nset [remote] root (the project's path on the remote) in %s", p.Root, p.localConfigFile())
}

func parseTimeout(s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	return time.ParseDuration(s)
}

// findGitRoot returns the nearest ancestor of dir containing .git, or "".
func findGitRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

const configTemplate = `# rly project configuration — check this file in.
# Personal/machine-specific overrides go in .rly/config.local (gitignored),
# which uses the same keys. Env vars (RLY_*) and flags override both per run.
# Relative paths are resolved from the project root (the directory holding .rly).

# Where bundles are written locally (default: .rly/staging, gitignored).
# staging_dir = ".rly/staging"

# Size guard. If a bundle's new data (uncompressed) would exceed this, rly
# asks before sending it — or fails when not run from a terminal; --yes
# skips the question. --full bundles are never limited. Text logs compress
# roughly 10:1, so 50M is ~5M on the wire. Accepts "512K", "50M", "1G" or a
# byte count.
# max_bundle_bytes = "50M"

[remote]
# ssh destination: an alias from ~/.ssh/config, host, or user@host.
# Leave empty to only bundle locally.
target = ""
# The project's root on the remote. Default: the same path relative to
# $HOME as here (e.g. work/src/github.com/me/proj), which suits machines
# that keep repos in the same place. Set it in config.local otherwise.
# root = "work/src/github.com/me/proj"
# Where pushes land ("~/" is expanded there). Default: <root>/.rly/inbox
# path = "~/.rly/inbox/myproject"
# ssh = "ssh -p 2222"

# Log sources: any number of files or globs, wherever the logs live; there
# is no default. Relative paths resolve from the project root, "~" expands.
# A log's first bundle (and any --full bundle) carries the whole file, later
# bundles only the lines added since.
# [[logs]]
# path = "logs/*.log"            # e.g. ./server 2>&1 | tee -a logs/server.log
# skip = ["noisy"]               # optional names/globs; "foo" matches foo.log
#
# [[logs]]
# path = "~/.ollama/logs/server.log"
# name = "ollama.log"            # optional name inside the bundle (files only)

# Live state snapshots: zero or more named HTTP GET targets.
# [[http]]
# name = "health"
# url = "http://localhost:3000/health"
# timeout = "10s"

# Snapshot commands, e.g. a WAL-safe sqlite backup. They run via sh -c from
# the project root (or 'dir'). {out} is replaced by the shell-quoted path the
# command must write to; $RLY_OUT holds it as well.
# [[snapshot]]
# name = "db"
# command = "sqlite3 data/app.db \".backup {out}\""
# output = "app.db"
# timeout = "2m"

# Pulls: folders on the remote copied here (rly pull). Only files with a
# listed extension cross; types is required. Nothing is ever deleted here.
# path is relative to [remote] root, to to the project root.
# [[pull]]
# name = "mockups"
# path = ".mockups"
# to = ".mockups"
# types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp", "pdf", "css", "js"]
# open = true                    # open the folder afterwards
`

const gitignoreTemplate = `# Managed by rly: bundles, sync state and personal overrides stay out of git.
/staging/
/inbox/
/config.local
/state.json
/activity.log
`

// initProject creates root/.rly with a config template, a .gitignore and
// the staging dir. An existing config is never touched: then only lines
// missing from .rly/.gitignore are appended (returned in added), and if
// none are missing it is an error.
func initProject(root string) (p *Project, added []string, err error) {
	p = &Project{Root: root, RlyDir: filepath.Join(root, rlyDirName)}
	p.ConfigFile = filepath.Join(p.RlyDir, configName)
	gi := filepath.Join(p.RlyDir, ".gitignore")
	if _, err := os.Stat(p.ConfigFile); err == nil {
		added, err := updateGitignore(gi)
		if err != nil {
			return p, nil, err
		}
		if len(added) == 0 {
			return p, nil, fmt.Errorf("%s already exists; edit it directly", p.ConfigFile)
		}
		return p, added, nil
	}
	if err := os.MkdirAll(filepath.Join(p.RlyDir, stagingName), 0o755); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(p.ConfigFile, []byte(configTemplate), 0o644); err != nil {
		return nil, nil, err
	}
	if _, err := os.Stat(gi); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(gi, []byte(gitignoreTemplate), 0o644); err != nil {
			return nil, nil, err
		}
	} else if _, err := updateGitignore(gi); err != nil {
		return nil, nil, err
	}
	return p, nil, nil
}

// updateGitignore appends the template's entries missing from path
// (creating it if needed) and returns them.
func updateGitignore(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(data), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var missing []string
	for _, l := range strings.Split(gitignoreTemplate, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") && !have[l] {
			missing = append(missing, l)
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	out := string(data)
	if len(data) == 0 {
		out = gitignoreTemplate[:strings.Index(gitignoreTemplate, "\n")+1]
	} else if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	out += strings.Join(missing, "\n") + "\n"
	return missing, os.WriteFile(path, []byte(out), 0o644)
}
