package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	rlyDirName      = ".rly"
	configName      = "config"
	localConfigName = "config.local"
	// globalConfigName lives in ~/.rly/; not "config", so the walk up to
	// the nearest .rly/config never mistakes $HOME for a project.
	globalConfigName = "global.config"
	stagingName      = "staging"
	// Size guard for one bundle's uncompressed data (~5MB gzipped at ~10:1).
	defaultMaxBundleBytes = 50 << 20
	// rly's folders inside .rly/, the same on both machines: pushes land in
	// <remote root>/.rly/bundles and .rly/files; each [[pull]] syncs
	// .rly/<name>. A push --file outside any project lands in ~/.rly/files.
	bundlesName        = "bundles"
	filesName          = "files"
	projectlessFiles   = "~/.rly/files"
	defaultHTTPTimeout = 10 * time.Second
	defaultSnapTimeout = 2 * time.Minute
)

// reservedNames are .rly/ folders rly writes itself; no [[pull]] may use one.
var reservedNames = []string{bundlesName, filesName, stagingName}

// Config is the merged shape of .rly/config and .rly/config.local. Env vars
// and flags only override individual values for one invocation.
type Config struct {
	StagingDir string `toml:"staging_dir"`
	// MaxBundleBytes bounds a bundle's uncompressed size before rly asks
	// (or, without a terminal, refuses); --full is exempt.
	MaxBundleBytes ByteSize         `toml:"max_bundle_bytes"`
	Remote         RemoteConfig     `toml:"remote"`
	Logs           []LogSource      `toml:"log"`
	HTTP           []HTTPTarget     `toml:"http"`
	Snapshots      []SnapshotConfig `toml:"snapshot"`
	Pulls          []PullEntry      `toml:"pull"`
}

type RemoteConfig struct {
	// Target is anything ssh accepts as a destination: an alias from
	// ~/.ssh/config, host, or user@host.
	Target string `toml:"target"`
	// Root is the project's root on the remote; "~/" is expanded there and
	// a relative path is relative to the remote home. rly init writes it to
	// config.local (guessed as the same path under $HOME); it is never
	// guessed at push or pull time.
	Root string `toml:"root"`
	// SSH is the ssh command to use, e.g. "ssh -p 2222". Defaults to "ssh".
	SSH string `toml:"ssh"`
	// Path is --remote-path / RLY_REMOTE_PATH: a one-run destination for
	// pushes instead of <root>/.rly/bundles or files. Not a config key.
	Path string `toml:"-"`
}

// PullEntry is one [[pull]] entry: <root>/.rly/<name>/ on the remote, whose
// files of the listed types are copied (append-only) into .rly/<name>/ here.
type PullEntry struct {
	// Name is also the folder, on both sides.
	Name string `toml:"name"`
	// Types is the required whitelist of file extensions, without dots.
	Types []string `toml:"types"`
	// Open opens the local folder after a pull that brought something new.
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
		case e.Name == "." || e.Name == ".." || strings.ContainsAny(e.Name, `/\`) || hasGlobMeta(e.Name):
			return fmt.Errorf("%s: [[pull]] name %q must be a plain folder name (it is the folder .rly/<name>/)", file, e.Name)
		case slices.Contains(reservedNames, e.Name):
			return fmt.Errorf("%s: [[pull]] %q uses a reserved name (%s are rly's own folders)", file, e.Name, strings.Join(reservedNames, ", "))
		case seen[e.Name]:
			return fmt.Errorf("%s: two [[pull]] entries are named %q", file, e.Name)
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

// LogSource is one [[log]] entry: a log file or a glob of them, wherever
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

// validateLogs checks [[log]] entries as written in the config.
func validateLogs(sources []LogSource, file string) error {
	for i, s := range sources {
		switch {
		case s.Path == "":
			return fmt.Errorf("%s: [[log]] entry %d has no path", file, i+1)
		case s.Name == "":
		case hasGlobMeta(s.Path):
			return fmt.Errorf("%s: [[log]] path %q is a glob, so it can't have name %q (name is for a single file)", file, s.Path, s.Name)
		case s.Name == "." || s.Name == ".." || filepath.Base(s.Name) != s.Name:
			return fmt.Errorf("%s: [[log]] name %q must be a plain file name", file, s.Name)
		}
	}
	return nil
}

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

// globalConfigFile is ~/.rly/global.config, written by rly init --global.
func globalConfigFile() string {
	return filepath.Join(homeDir(), rlyDirName, globalConfigName)
}

// GlobalConfig is the shape of ~/.rly/global.config: machine-wide defaults
// only. Everything about one project (root, logs, snapshots, pulls,
// staging) belongs in that project's config.
type GlobalConfig struct {
	MaxBundleBytes ByteSize `toml:"max_bundle_bytes"`
	Remote         struct {
		Target string `toml:"target"`
		SSH    string `toml:"ssh"`
	} `toml:"remote"`
}

// readGlobal reads ~/.rly/global.config as a raw map; a missing file is an
// empty layer. Keys beyond GlobalConfig's are refused.
func readGlobal() (map[string]any, error) {
	file := globalConfigFile()
	m := map[string]any{}
	if _, err := toml.DecodeFile(file, &m); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var typed GlobalConfig
	md, err := toml.DecodeFile(file, &typed)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		keys := make([]string, len(u))
		for i, k := range u {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%s: %s not allowed here; the global config only holds [remote] target, ssh and max_bundle_bytes (the rest is per project)", file, strings.Join(keys, ", "))
	}
	return m, nil
}

// loadConfig layers ~/.rly/global.config, .rly/config and .rly/config.local,
// later files winning: tables merge key by key, any other value (including
// arrays) replaces.
func loadConfig(p *Project) (*Config, error) {
	merged, err := readGlobal()
	if err != nil {
		return nil, err
	}
	shared, err := readLayer(p.ConfigFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("config file %s not found\nrun `rly init` first", p.ConfigFile)
	}
	if err != nil {
		return nil, err
	}
	mergeMaps(merged, shared)
	local, err := readLayer(p.localConfigFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	mergeMaps(merged, local)
	return decodeMerged(merged, p.ConfigFile)
}

// loadGlobalConfig is the config outside any project: the global layer only.
func loadGlobalConfig() (*Config, error) {
	m, err := readGlobal()
	if err != nil {
		return nil, err
	}
	return decodeMerged(m, globalConfigFile())
}

// decodeMerged turns merged layers into a validated Config.
func decodeMerged(merged map[string]any, file string) (*Config, error) {
	var buf strings.Builder
	if err := toml.NewEncoder(&buf).Encode(merged); err != nil {
		return nil, err
	}
	cfg := &Config{}
	if _, err := toml.Decode(buf.String(), cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	if err := validateLogs(cfg.Logs, file); err != nil {
		return nil, err
	}
	if err := validatePulls(cfg.Pulls, file); err != nil {
		return nil, err
	}
	return cfg, nil
}

// readLayer reads one config file as a raw map, refusing keys rly doesn't
// know (typos, or keys that moved) and values of the wrong type, so each
// error names the file it is in. A missing file wraps fs.ErrNotExist.
func readLayer(file string) (map[string]any, error) {
	m := map[string]any{}
	if _, err := toml.DecodeFile(file, &m); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var typed Config
	md, err := toml.DecodeFile(file, &typed)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		keys := make([]string, len(u))
		for i, k := range u {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%s: unknown key %s", file, strings.Join(keys, ", "))
	}
	return m, nil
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
		return // project-less push --file: nothing below applies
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

// errNoRemoteRoot says how to set the missing [remote] root.
func errNoRemoteRoot(p *Project) error {
	return fmt.Errorf("%s has no [remote] root (the project's path on the remote)\nrun `rly init` to create it, or add it there:\n\n  [remote]\n  root = %q", p.localConfigFile(), guessRemoteRoot(p.Root))
}

// guessRemoteRoot is rly init's guess at a project's root on the remote:
// the same path under the remote's home ("~/work/src/..."), or "" if the
// project isn't under $HOME here.
func guessRemoteRoot(root string) string {
	if rel := homeRelative(root); rel != "" {
		return "~/" + rel
	}
	return ""
}

// pushDest is where one push lands: --remote-path for this run, else
// <root>/.rly/<kind> (kind is bundlesName or filesName), or ~/.rly/files
// for a push --file outside any project. root is the remote root that must
// already exist there, "" when none is checked.
type pushDest struct {
	dir, root string
}

func (c *Config) pushDest(p *Project, kind string) (pushDest, error) {
	switch {
	case c.Remote.Path != "":
		return pushDest{dir: strings.TrimRight(c.Remote.Path, "/")}, nil
	case p == nil:
		return pushDest{dir: projectlessFiles}, nil
	case c.Remote.Root == "":
		return pushDest{}, errNoRemoteRoot(p)
	}
	root := strings.TrimRight(c.Remote.Root, "/")
	return pushDest{dir: root + "/" + rlyDirName + "/" + kind, root: root}, nil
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
# ssh destination: an alias from ~/.ssh/config, host, or user@host. Leave
# unset to only bundle locally. A machine that reaches it differently (or
# shouldn't push at all: target = "") overrides it in config.local.
# target = "myserver"
# ssh = "ssh -p 2222"
# The project's root on the remote lives in config.local (root = "~/..."),
# written by rly init. Pushes land in <root>/.rly/bundles/ (bundles) and
# <root>/.rly/files/ (push --file).

# Log sources: any number of files or globs, wherever the logs live; there
# is no default. Relative paths resolve from the project root, "~" expands.
# A log's first bundle (and any --full bundle) carries the whole file, later
# bundles only the lines added since.
# [[log]]
# path = "logs/*.log"            # e.g. ./server 2>&1 | tee -a logs/server.log
# skip = ["noisy"]               # optional names/globs; "foo" matches foo.log
#
# [[log]]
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

# Pulls (rly pull): each entry's name is its folder on both sides, so
# <root>/.rly/<name>/ on the remote is copied to .rly/<name>/ here. Only
# files with a listed extension cross; types is required. Nothing is ever
# deleted here. bundles, files and staging are reserved names.
# [[pull]]
# name = "mocks"
# types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp"]
# open = true                    # open the folder when something new arrives
#
# [[pull]]
# name = "docs"
# types = ["pdf", "md", "txt"]
`

const globalTemplate = `# rly global configuration: machine-wide defaults for every project on this
# machine. A project's .rly/config or .rly/config.local overrides anything
# set here; env vars (RLY_*) and flags override both per run. It is also
# what push --file uses outside any project (landing in ~/.rly/files/ there).
# Only these keys are allowed here; logs, snapshots, pulls and root are per
# project.

# Ask before bundles larger than this. Default: 50M
# max_bundle_bytes = "50M"

[remote]
# ssh destination: an alias from ~/.ssh/config, host, or user@host.
# target = "myserver"
# ssh command, e.g. "ssh -p 2222". Default: ssh
# ssh = "ssh"
`

// initGlobal writes ~/.rly/global.config from the template; an existing
// one is never touched.
func initGlobal() (string, error) {
	file := globalConfigFile()
	if _, err := os.Stat(file); err == nil {
		return file, fmt.Errorf("%s exists; edit it directly", file)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return file, err
	}
	return file, os.WriteFile(file, []byte(globalTemplate), 0o644)
}

// isHome reports whether dir is $HOME, symlinks resolved.
func isHome(dir string) bool {
	home := homeDir()
	if dir == home {
		return true
	}
	a, err1 := filepath.EvalSymlinks(dir)
	b, err2 := filepath.EvalSymlinks(home)
	return err1 == nil && err2 == nil && a == b
}

// localTemplate is config.local as rly init writes it; %s is the root line.
const localTemplate = `# Personal / machine-specific rly settings (gitignored). Same keys as
# config; values here win over it and over ~/.rly/global.config.

[remote]
# The project's root on the remote ("~/" is the remote's home). rly init
# guessed the same path under home as here; edit it if it differs there.
%s
`

// gitignoreTemplate keeps everything in .rly/ but the shared config out of
// git: staging, bundles, files, pulled folders, state, activity log and
// config.local, including any folder a future rly adds.
const gitignoreTemplate = `# Managed by rly: only the shared config is checked in.
/*
!/.gitignore
!/config
`

// initResult says what initProject did, for rly init's messages.
type initResult struct {
	p              *Project
	created        bool     // .rly/config was new
	gitignoreAdded []string // lines appended to an existing .rly/.gitignore
	localCreated   bool     // config.local was written
	root           string   // the remote root guessed into config.local
	localLacksRoot bool     // config.local exists without [remote] root
}

// nothing reports whether initProject found nothing to do.
func (r initResult) nothing() bool {
	return !r.created && len(r.gitignoreAdded) == 0 && !r.localCreated && !r.localLacksRoot
}

// initProject creates root/.rly with a config template, a .gitignore, a
// config.local holding the guessed remote root, and the staging dir. It
// only fills gaps: existing files are never rewritten, except that lines
// missing from .rly/.gitignore are appended.
func initProject(root string) (initResult, error) {
	p := &Project{Root: root, RlyDir: filepath.Join(root, rlyDirName)}
	p.ConfigFile = filepath.Join(p.RlyDir, configName)
	r := initResult{p: p}
	if err := os.MkdirAll(filepath.Join(p.RlyDir, stagingName), 0o755); err != nil {
		return r, err
	}
	if _, err := os.Stat(p.ConfigFile); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(p.ConfigFile, []byte(configTemplate), 0o644); err != nil {
			return r, err
		}
		r.created = true
	}
	gi := filepath.Join(p.RlyDir, ".gitignore")
	if _, err := os.Stat(gi); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(gi, []byte(gitignoreTemplate), 0o644); err != nil {
			return r, err
		}
	} else if added, err := updateGitignore(gi); err != nil {
		return r, err
	} else if !r.created {
		r.gitignoreAdded = added
	}

	local := p.localConfigFile()
	m, err := readLayer(local)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.root = guessRemoteRoot(root)
		line := fmt.Sprintf("root = %q", r.root)
		if r.root == "" {
			line = `# root = "~/path/to/project"   # not under $HOME here, so set it by hand`
		}
		if err := os.WriteFile(local, []byte(fmt.Sprintf(localTemplate, line)), 0o644); err != nil {
			return r, err
		}
		r.localCreated = true
	case err != nil:
		return r, err
	default:
		remote, _ := m["remote"].(map[string]any)
		if s, _ := remote["root"].(string); s == "" {
			r.localLacksRoot = true
			r.root = guessRemoteRoot(root)
		}
	}
	return r, nil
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
