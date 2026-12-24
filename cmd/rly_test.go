package cmd

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"52428800": 52428800,
		"50M":      50 << 20,
		"50m":      50 << 20,
		"50MB":     50 << 20,
		"50MiB":    50 << 20,
		"512K":     512 << 10,
		"512kb":    512 << 10,
		"1G":       1 << 30,
		"1.5G":     3 << 29,
		" 2 M ":    2 << 20,
		"100B":     100,
	} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "-1", "-5M", "abc", "5X", "1.5", "M"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) should fail", bad)
		}
	}
	for n, want := range map[int64]string{50 << 20: "50M", 3 << 29: "1.5G", 512: "512B", 1536: "1.5K"} {
		if got := formatSize(n); got != want {
			t.Errorf("formatSize(%d) = %s, want %s", n, got, want)
		}
	}
}

func TestSkipMatch(t *testing.T) {
	skip := []string{"ollama", "debug-*.log", "x.log"}
	for name, want := range map[string]bool{
		"ollama.log": true, "debug-1.log": true, "x.log": true, "server.log": false,
	} {
		if got := skipMatch(name, skip); got != want {
			t.Errorf("skipMatch(%q) = %v", name, got)
		}
	}
}

func TestRemoteDirExpr(t *testing.T) {
	for in, want := range map[string]string{
		"~":         `"$HOME"`,
		"~/a b":     `"$HOME"/'a b'`,
		"/srv/it's": `'/srv/it'\''s'`,
		"rel/dir":   `'rel/dir'`,
	} {
		if got := remoteDirExpr(in); got != want {
			t.Errorf("remoteDirExpr(%q) = %s, want %s", in, got, want)
		}
	}
}

var rlyEnv = []string{"RLY_CONFIG", "RLY_STAGING", "RLY_REMOTE", "RLY_REMOTE_PATH", "RLY_LOGS", "RLY_MAX_BUNDLE_BYTES"}

// clearEnv unsets rly's env vars and points HOME at an empty dir, so no
// real ~/.rly/global.config leaks into a test.
func clearEnv(t *testing.T) {
	for _, k := range rlyEnv {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", t.TempDir())
}

// newProject creates root/.rly with the given config and config.local.
func newProject(t *testing.T, config, local string) *Project {
	root := t.TempDir()
	r, err := initProject(root)
	if err != nil {
		t.Fatal(err)
	}
	p := r.p
	os.WriteFile(p.ConfigFile, []byte(config), 0o644)
	os.WriteFile(p.localConfigFile(), []byte(local), 0o644)
	return p
}

func TestPrecedence(t *testing.T) {
	clearEnv(t)
	p := newProject(t, `
staging_dir = "out"
max_bundle_bytes = 1000
[remote]
target = "filehost"
root = "~/file/root"
[[log]]
path = "logs/*.log"
skip = ["a", "b"]
`, `
max_bundle_bytes = "2K"
[remote]
target = "localhost"
[[log]]
path = "logs"
skip = ["c"]
`)
	t.Setenv("RLY_REMOTE", "envhost")
	t.Setenv("RLY_STAGING", "/from/env")
	cfg, err := loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Remote.Target != "localhost" || cfg.Remote.Root != "~/file/root" || len(cfg.Logs) != 1 || len(cfg.Logs[0].Skip) != 1 || cfg.MaxBundleBytes != 2048 {
		t.Fatalf("config.local overlay wrong: %+v", cfg)
	}
	if err := cfg.applyOverrides(Overrides{Remote: "flaghost"}); err != nil {
		t.Fatal(err)
	}
	cfg.applyDefaults(p)
	if cfg.StagingDir != "/from/env" || cfg.Remote.Target != "flaghost" {
		t.Fatalf("unexpected %+v", cfg)
	}
	if cfg.Logs[0].Path != filepath.Join(p.Root, "logs") {
		t.Fatalf("relative log path not resolved from root: %+v", cfg.Logs)
	}
}

func TestDefaults(t *testing.T) {
	clearEnv(t)
	p := newProject(t, "", "")
	cfg, err := loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	cfg.applyDefaults(p)
	if cfg.StagingDir != filepath.Join(p.Root, ".rly", "staging") {
		t.Errorf("staging = %s", cfg.StagingDir)
	}
	if len(cfg.Logs) != 0 {
		t.Errorf("there should be no default log source: %+v", cfg.Logs)
	}
	if cfg.MaxBundleBytes != 50<<20 {
		t.Errorf("max bundle bytes = %d", cfg.MaxBundleBytes)
	}
}

func TestPushDest(t *testing.T) {
	clearEnv(t)
	p := newProject(t, "", "")
	load := func(o Overrides) *Config {
		cfg, err := loadConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.applyOverrides(o); err != nil {
			t.Fatal(err)
		}
		cfg.applyDefaults(p)
		return cfg
	}

	// No root is never guessed at push time: the error says how to set it.
	if _, err := load(Overrides{}).pushDest(p, bundlesName); err == nil || !strings.Contains(err.Error(), "[remote] root") || !strings.Contains(err.Error(), "rly init") {
		t.Errorf("want hint about [remote] root, got %v", err)
	}

	// With a root, bundles and files land in their .rly/ folders under it,
	// and the root itself is what must exist on the remote.
	os.WriteFile(p.localConfigFile(), []byte("[remote]\nroot = \"~/src/proj/\"\n"), 0o644)
	cfg := load(Overrides{})
	for kind, want := range map[string]string{bundlesName: "~/src/proj/.rly/bundles", filesName: "~/src/proj/.rly/files"} {
		if d, err := cfg.pushDest(p, kind); err != nil || d.dir != want || d.root != "~/src/proj" {
			t.Errorf("%s: %+v %v, want %s", kind, d, err, want)
		}
	}

	// --remote-path wins for one run, used as-is, with no root check.
	if d, _ := load(Overrides{RemotePath: "/srv/in/"}).pushDest(p, bundlesName); d.dir != "/srv/in" || d.root != "" {
		t.Errorf("--remote-path: %+v", d)
	}
	// Outside any project, push --file lands in ~/.rly/files.
	if d, _ := (&Config{}).pushDest(nil, filesName); d.dir != "~/.rly/files" || d.root != "" {
		t.Errorf("project-less: %+v", d)
	}
}

func TestGuessRemoteRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := guessRemoteRoot(filepath.Join(home, "work", "proj")); got != "~/work/proj" {
		t.Errorf("under home: %q", got)
	}
	if got := guessRemoteRoot(t.TempDir()); got != "" {
		t.Errorf("outside home: %q", got)
	}
	if got := guessRemoteRoot(home); got != "" {
		t.Errorf("home itself: %q", got)
	}
}

func TestMaxBundleBytesPrecedence(t *testing.T) {
	clearEnv(t)
	p := newProject(t, "max_bundle_bytes = \"1M\"\n", "")
	load := func(o Overrides) (ByteSize, error) {
		cfg, err := loadConfig(p)
		if err != nil {
			return 0, err
		}
		if err := cfg.applyOverrides(o); err != nil {
			return 0, err
		}
		cfg.applyDefaults(p)
		return cfg.MaxBundleBytes, nil
	}
	if got, _ := load(Overrides{}); got != 1<<20 {
		t.Errorf("config: %d", got)
	}
	t.Setenv("RLY_MAX_BUNDLE_BYTES", "2M")
	if got, _ := load(Overrides{}); got != 2<<20 {
		t.Errorf("env: %d", got)
	}
	if got, _ := load(Overrides{MaxBundleBytes: "3M"}); got != 3<<20 {
		t.Errorf("flag: %d", got)
	}
	if _, err := load(Overrides{MaxBundleBytes: "0"}); err == nil {
		t.Error("0 should be rejected")
	}
	os.WriteFile(p.ConfigFile, []byte("max_bundle_bytes = -5\n"), 0o644)
	if _, err := loadConfig(p); err == nil {
		t.Error("negative config value should be rejected")
	}
}

func TestNoProject(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	err := run([]string{"push", "--local"})
	if err == nil || !strings.Contains(err.Error(), "rly init") {
		t.Fatalf("want init hint, got %v", err)
	}
}

func TestFindProjectFromSubdir(t *testing.T) {
	clearEnv(t)
	p := newProject(t, "", "")
	sub := filepath.Join(p.Root, "a", "b")
	os.MkdirAll(sub, 0o755)
	t.Chdir(sub)
	got, err := findProject("")
	if err != nil {
		t.Fatal(err)
	}
	// Compare resolved paths: TempDir may sit behind a symlink (macOS).
	want, _ := filepath.EvalSymlinks(p.Root)
	if have, _ := filepath.EvalSymlinks(got.Root); have != want {
		t.Fatalf("root = %s, want %s", got.Root, p.Root)
	}
}

func TestInit(t *testing.T) {
	clearEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "work", "proj")
	os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	sub := filepath.Join(root, "pkg")
	os.Mkdir(sub, 0o755)
	t.Chdir(sub)
	if err := run([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{".rly/config", ".rly/config.local", ".rly/.gitignore", ".rly/staging"} {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("init should create %s at the git root: %v", f, err)
		}
	}
	gi, _ := os.ReadFile(filepath.Join(root, ".rly", ".gitignore"))
	if string(gi) != gitignoreTemplate {
		t.Errorf(".gitignore = %q", gi)
	}
	// The remote root is guessed into config.local, and the result loads.
	p, err := findProject("")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(p)
	if err != nil || cfg.Remote.Root != "~/work/proj" {
		t.Fatalf("root from init = %q, %v", cfg.Remote.Root, err)
	}
	// The template's commented examples, uncommented, use only known keys.
	example := regexp.MustCompile(`^# (\[|[a-z_]+ += )`)
	var lines []string
	for _, l := range strings.Split(configTemplate, "\n") {
		if example.MatchString(l) {
			l = strings.TrimPrefix(l, "# ")
		}
		lines = append(lines, l)
	}
	md, err := toml.Decode(strings.Join(lines, "\n"), &Config{})
	if err != nil || len(md.Undecoded()) > 0 || len(md.Keys()) < 20 {
		t.Errorf("config template examples: %v, unknown %v, %d keys", err, md.Undecoded(), len(md.Keys()))
	}

	cfgFile := filepath.Join(root, ".rly", "config")
	os.WriteFile(cfgFile, []byte("# mine\n"), 0o644)
	if err := run([]string{"init"}); err == nil || !strings.Contains(err.Error(), "nothing to add") {
		t.Fatalf("second init should refuse, got %v", err)
	}
	if b, _ := os.ReadFile(cfgFile); string(b) != "# mine\n" {
		t.Fatal("init overwrote existing config")
	}

	// A project from an older rly gets the missing .gitignore lines and
	// keeps its own; a missing config.local is created; config stays.
	giPath := filepath.Join(root, ".rly", ".gitignore")
	os.WriteFile(giPath, []byte("/staging/\n/config.local\n/mine\n"), 0o644)
	os.Remove(filepath.Join(root, ".rly", "config.local"))
	if err := run([]string{"init"}); err != nil {
		t.Fatalf("init on an old project should fill gaps: %v", err)
	}
	gi, _ = os.ReadFile(giPath)
	for _, want := range []string{"/mine\n", "/*\n", "!/config\n", "!/.gitignore\n"} {
		if !strings.Contains(string(gi), want) {
			t.Errorf(".gitignore missing %q: %q", want, gi)
		}
	}
	if strings.Count(string(gi), "/staging/") != 1 {
		t.Errorf(".gitignore duplicated lines: %q", gi)
	}
	if b, _ := os.ReadFile(cfgFile); string(b) != "# mine\n" {
		t.Fatal("init overwrote existing config")
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".rly", "config.local")); !strings.Contains(string(b), `root = "~/work/proj"`) {
		t.Errorf("config.local = %q", b)
	}

	// An existing config.local is never edited, only reported if it has no root.
	os.WriteFile(filepath.Join(root, ".rly", "config.local"), []byte("[remote]\nssh = \"ssh\"\n"), 0o644)
	r, err := initProject(root)
	if err != nil || !r.localLacksRoot || r.root != "~/work/proj" || r.nothing() {
		t.Errorf("config.local without root: %+v %v", r, err)
	}
}

// fakeSSH writes a script that ignores the host and runs the remote command
// locally in remoteHome, with HOME pointed at it, as sshd would. Like ssh,
// it joins the remaining arguments into one command (rsync passes several).
func fakeSSH(t *testing.T, remoteHome string) string {
	p := filepath.Join(t.TempDir(), "fakessh")
	h := shellQuote(remoteHome)
	script := fmt.Sprintf("#!/bin/sh\nshift\ncd %s && HOME=%s exec sh -c \"$*\"\n", h, h)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBundleEndToEnd(t *testing.T) {
	clearEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken" {
			http.Error(w, "nope", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	remoteHome := t.TempDir()
	os.Mkdir(filepath.Join(remoteHome, "proj"), 0o755)
	p := newProject(t, fmt.Sprintf(`
[remote]
target = "box"
root = "~/proj"
[[log]]
path = "logs/*.log"
skip = ["noisy"]
[[http]]
name = "health"
url = "%s/health"
[[http]]
name = "broken"
url = "%s/broken"
[[http]]
name = "down"
url = "http://127.0.0.1:1/x"
[[snapshot]]
name = "db"
command = "cat data/app.db > {out}"
output = "app.db"
[[snapshot]]
command = "exit 3"
output = "fails.db"
`, srv.URL, srv.URL), fmt.Sprintf("[remote]\nssh = %q\n", fakeSSH(t, remoteHome)))
	root := p.Root
	staging := filepath.Join(p.RlyDir, "staging")
	logs := filepath.Join(root, "logs")
	os.MkdirAll(logs, 0o755)
	os.MkdirAll(filepath.Join(root, "data"), 0o755)
	os.WriteFile(filepath.Join(root, "data", "app.db"), []byte("dbdata"), 0o644)
	os.WriteFile(filepath.Join(logs, "server.log"), []byte("1\n2\n3\n4\n"), 0o644)
	os.WriteFile(filepath.Join(logs, "noisy.log"), []byte("x\n"), 0o644)
	os.WriteFile(filepath.Join(logs, "notes.txt"), []byte("x\n"), 0o644)

	t.Chdir(logs) // discovery walks up; relative paths resolve from root
	if err := run([]string{"push"}); err != nil {
		t.Fatal(err)
	}

	pushed, _ := filepath.Glob(filepath.Join(remoteHome, "proj", ".rly", "bundles", "*-bundle.tar.gz"))
	if len(pushed) != 1 {
		t.Fatalf("expected one pushed bundle, got %v", pushed)
	}
	files := readTarGz(t, pushed[0])
	name := strings.TrimSuffix(filepath.Base(pushed[0]), ".tar.gz")
	get := func(p string) string { return files[name+"/"+p] }

	if got := get("logs/server.log"); got != "1\n2\n3\n4\n" {
		t.Errorf("server.log = %q", got)
	}
	if _, ok := files[name+"/logs/noisy.log"]; ok {
		t.Error("noisy.log should be skipped")
	}
	if _, ok := files[name+"/logs/notes.txt"]; ok {
		t.Error("notes.txt should not match pattern")
	}
	if get("http/health.json") != `{"ok":true}` {
		t.Errorf("health = %q", get("http/health.json"))
	}
	if !strings.Contains(get("http/broken.txt"), "nope") {
		t.Error("broken body should be saved")
	}
	if get("snapshot/app.db") != "dbdata" {
		t.Errorf("snapshot = %q", get("snapshot/app.db"))
	}
	man := get("MANIFEST.md")
	for _, want := range []string{"http/down", "fails.db", "500", "noisy.log: excluded"} {
		if !strings.Contains(man, want) {
			t.Errorf("manifest missing %q:\n%s", want, man)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(staging, ".rly-tmp-*")); len(left) != 0 {
		t.Errorf("temp dirs left behind: %v", left)
	}

	// Single-file push mode.
	src := filepath.Join(root, "out.txt")
	os.WriteFile(src, []byte("hello"), 0o644)
	if err := run([]string{"push", "--file", src, "--remote-path", "~/single"}); err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.Glob(filepath.Join(remoteHome, "single", "*-out.txt"))
	if local, _ := filepath.Glob(filepath.Join(staging, "*-out.txt")); len(local) != 0 {
		t.Error("single push must not touch staging")
	}
	if len(got) != 1 {
		t.Fatalf("single push: %v", got)
	}
	if b, _ := os.ReadFile(got[0]); string(b) != "hello" {
		t.Fatalf("single push content %q", b)
	}
	if _, err := time.Parse(timestampLayout, strings.TrimSuffix(filepath.Base(got[0]), "-out.txt")); err != nil {
		t.Errorf("bad timestamp prefix: %v", err)
	}

	// Without --remote-path, files land in <root>/.rly/files.
	if err := run([]string{"push", "--file", src}); err != nil {
		t.Fatal(err)
	}
	if got, _ := filepath.Glob(filepath.Join(remoteHome, "proj", ".rly", "files", "*-out.txt")); len(got) != 1 {
		t.Fatalf("push --file: %v", got)
	}

	// A --remote-path that can't be created gets the explicit-path hint.
	os.WriteFile(filepath.Join(remoteHome, "blocker"), nil, 0o644)
	err := run([]string{"push", "--file", src, "--remote-path", "~/blocker/sub"})
	if err == nil || !strings.Contains(err.Error(), "couldn't be created") || !strings.Contains(err.Error(), "explicit path on the remote side") {
		t.Errorf("want explicit-path hint, got %v", err)
	}

	// A root missing on the remote fails, and creates nothing there.
	os.WriteFile(p.ConfigFile, []byte("[remote]\ntarget = \"box\"\nroot = \"~/gone\"\n"), 0o644)
	err = run([]string{"push", "--file", src})
	if err == nil || !strings.Contains(err.Error(), "~/gone doesn't exist there") || !strings.Contains(err.Error(), "[remote] root") {
		t.Errorf("want missing-root error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(remoteHome, "gone")); err == nil {
		t.Error("a missing root must not be created")
	}
}

func readTarGz(t *testing.T, path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			out[h.Name] = string(b)
		}
	}
}

func TestInitOutsideGit(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	if err := run([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".rly", "config")); err != nil {
		t.Fatal("init outside git should use the current directory")
	}
}

func TestPushWithoutProject(t *testing.T) {
	clearEnv(t)
	remoteHome := t.TempDir()
	dir := t.TempDir()
	t.Chdir(dir)
	src := filepath.Join(dir, "out.txt")
	os.WriteFile(src, []byte("hi"), 0o644)

	if err := run([]string{"push", "--file", src}); err == nil || !strings.Contains(err.Error(), "--remote") {
		t.Fatalf("want hint about --remote, got %v", err)
	}
	// No project means no config to name the fake ssh, so put it on PATH.
	bin := t.TempDir()
	os.Symlink(fakeSSH(t, remoteHome), filepath.Join(bin, "ssh"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := run([]string{"push", "--file", src, "--remote", "box"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := filepath.Glob(filepath.Join(remoteHome, ".rly", "files", "*-out.txt")); len(got) != 1 {
		t.Fatalf("expected file in ~/.rly/files, got %v", got)
	}
}

func TestGlobalConfig(t *testing.T) {
	clearEnv(t)
	home := os.Getenv("HOME")
	global := filepath.Join(home, ".rly", "global.config")

	// init --global writes the template once, from anywhere; a plain init
	// whose directory is home does the same, and never makes ~/.rly/config.
	if err := run([]string{"init", "--global"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(global); string(b) != globalTemplate {
		t.Fatalf("global.config = %q", b)
	}
	if err := run([]string{"init", "--global"}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("second init --global: %v", err)
	}
	os.Remove(global)
	t.Chdir(home)
	if err := run([]string{"init"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(global); err != nil {
		t.Error("init in ~ should write the global config")
	}
	if _, err := os.Stat(filepath.Join(home, ".rly", "config")); err == nil {
		t.Error("init in ~ must not make ~/.rly/config")
	}
	// The template's examples, uncommented, are all allowed keys.
	os.WriteFile(global, []byte(strings.NewReplacer("# max_bundle_bytes", "max_bundle_bytes", "# target", "target", "# ssh =", "ssh =").Replace(globalTemplate)), 0o644)
	if _, err := readGlobal(); err != nil {
		t.Errorf("global template examples: %v", err)
	}

	// It is the bottom layer: fills gaps, loses to the project's files.
	os.WriteFile(global, []byte("max_bundle_bytes = \"1M\"\n[remote]\ntarget = \"globalbox\"\nssh = \"ssh -p 2\"\n"), 0o644)
	p := newProject(t, "max_bundle_bytes = \"2M\"\n", "")
	cfg, err := loadConfig(p)
	if err != nil || cfg.Remote.Target != "globalbox" || cfg.Remote.SSH != "ssh -p 2" || cfg.MaxBundleBytes != 2<<20 {
		t.Fatalf("global as base layer: %+v %v", cfg, err)
	}
	os.WriteFile(p.localConfigFile(), []byte("[remote]\ntarget = \"localbox\"\n"), 0o644)
	if cfg, _ := loadConfig(p); cfg.Remote.Target != "localbox" || cfg.Remote.SSH != "ssh -p 2" {
		t.Errorf("config.local should win, keeping global ssh: %+v", cfg.Remote)
	}

	// Per-project keys are refused in the global file.
	for _, bad := range []string{"[remote]\nroot = \"~/x\"\n", "[[pull]]\nname = \"m\"\ntypes = [\"png\"]\n", "staging_dir = \"x\"\n"} {
		os.WriteFile(global, []byte(bad), 0o644)
		if _, err := loadConfig(p); err == nil || !strings.Contains(err.Error(), "not allowed here") {
			t.Errorf("global %q: %v", bad, err)
		}
	}

	// Outside any project, push --file takes its target from the global
	// config and lands in ~/.rly/files on the remote.
	remoteHome := t.TempDir()
	os.WriteFile(global, []byte(fmt.Sprintf("[remote]\ntarget = \"box\"\nssh = %q\n", fakeSSH(t, remoteHome))), 0o644)
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, filepath.Join(dir, "x.txt"), "x")
	if err := run([]string{"push", "--file", "x.txt"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := filepath.Glob(filepath.Join(remoteHome, ".rly", "files", "*-x.txt")); len(got) != 1 {
		t.Errorf("project-less push via global config: %v", got)
	}
	os.Remove(global)
	if err := run([]string{"push", "--file", "x.txt"}); err == nil || !strings.Contains(err.Error(), "rly init --global") {
		t.Errorf("no global config: want init --global hint, got %v", err)
	}
}

func TestConfigOutput(t *testing.T) {
	clearEnv(t)
	home := os.Getenv("HOME")
	writeFile(t, filepath.Join(home, ".rly", "global.config"), "[remote]\ntarget = \"nosaka\"\n")
	p := newProject(t, `
[[log]]
path = "logs/*.log"
skip = ["noisy"]

[[pull]]
name = "mocks"
types = ["html", "png"]
open = true
`, "[remote]\nroot = \"~/work/proj\"\n")
	t.Chdir(p.Root)
	t.Setenv("RLY_MAX_BUNDLE_BYTES", "200M")

	show := func(args ...string) string {
		t.Helper()
		var buf strings.Builder
		opts := &options{}
		cmd := newConfigCmd(opts)
		if err := cmd.ParseFlags(args); err != nil {
			t.Fatal(err)
		}
		if err := runConfig(opts, &buf); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	out := show("--staging", "/tmp/st")
	lineWith := func(prefix string) string {
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, prefix) {
				return l
			}
		}
		return ""
	}
	for prefix, origin := range map[string]string{
		`target = "nosaka"`:         "# ~/.rly/global.config",
		`root = "~/work/proj"`:      "# .rly/config.local",
		`ssh = "ssh"`:               "# default",
		`max_bundle_bytes = "200M"`: "# env RLY_MAX_BUNDLE_BYTES",
		`staging_dir = "/tmp/st"`:   "# flag --staging",
		"[[log]]":                   "# .rly/config",
		"[[pull]]":                  "# .rly/config",
	} {
		if l := lineWith(prefix); !strings.HasSuffix(l, origin) {
			t.Errorf("%s: line %q, want origin %q\n%s", prefix, l, origin, out)
		}
	}
	for _, want := range []string{
		"#   bundles  ~/work/proj/.rly/bundles/",
		"#   files    ~/work/proj/.rly/files/",
		"#   mocks    .rly/mocks/  <- nosaka:~/work/proj/.rly/mocks/",
		`path = "logs/*.log"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	// The output is valid TOML with known keys only.
	md, err := toml.Decode(out, &Config{})
	if err != nil || len(md.Undecoded()) > 0 {
		t.Errorf("not valid config TOML: %v %v\n%s", err, md.Undecoded(), out)
	}

	// Outside any project: global layer and defaults, push --file's landing.
	t.Chdir(t.TempDir())
	out = show()
	for _, want := range []string{"# no project here", `target = "nosaka"`, "#   files    ~/.rly/files/"} {
		if !strings.Contains(out, want) {
			t.Errorf("outside a project, missing %q:\n%s", want, out)
		}
	}
	os.Remove(filepath.Join(home, ".rly", "global.config"))
	out = show()
	if !strings.Contains(out, "# no global config") || !strings.Contains(out, "# target not set") {
		t.Errorf("nothing configured:\n%s", out)
	}
}

// incrementalEnv is a project with one log, one HTTP target and one
// snapshot, pushing through a fake ssh, with a clock that ticks per call.
type incrementalEnv struct {
	t          *testing.T
	p          *Project
	logFile    string
	body       *string
	remoteHome string
	goodSSH    string
}

func newIncrementalEnv(t *testing.T) *incrementalEnv {
	clearEnv(t)
	body := `{"n":1}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	e := &incrementalEnv{t: t, body: &body, remoteHome: t.TempDir()}
	e.goodSSH = fakeSSH(t, e.remoteHome)
	os.Mkdir(filepath.Join(e.remoteHome, "proj"), 0o755)
	e.p = newProject(t, fmt.Sprintf(`
[remote]
target = "box"
root = "~/proj"
[[log]]
path = "logs/*.log"
[[http]]
name = "health"
url = "%s/h"
[[snapshot]]
name = "db"
command = "cat data.db > {out}"
output = "app.db"
`, srv.URL), "")
	e.setSSH(e.goodSSH)
	e.logFile = filepath.Join(e.p.Root, "logs", "a.log")
	os.MkdirAll(filepath.Dir(e.logFile), 0o755)
	os.WriteFile(filepath.Join(e.p.Root, "data.db"), []byte("db1"), 0o644)
	os.WriteFile(e.logFile, []byte("1\n2\n"), 0o644)
	t.Chdir(e.p.Root)

	clock := time.Date(2026, 10, 15, 12, 0, 0, 0, time.Local)
	old := nowFunc
	nowFunc = func() time.Time { clock = clock.Add(time.Minute); return clock }
	t.Cleanup(func() { nowFunc = old })
	return e
}

func (e *incrementalEnv) setSSH(cmd string) {
	os.WriteFile(e.p.localConfigFile(), []byte(fmt.Sprintf("[remote]\nssh = %q\n", cmd)), 0o644)
}

func (e *incrementalEnv) appendLog(s string) {
	f, err := os.OpenFile(e.logFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		e.t.Fatal(err)
	}
	f.WriteString(s)
	f.Close()
}

// pushed returns the remote bundles' contents in push order (names sort by
// time), each keyed by path inside the bundle.
func (e *incrementalEnv) pushed() []map[string]string {
	paths, _ := filepath.Glob(filepath.Join(e.remoteHome, "proj", ".rly", "bundles", "*-bundle.tar.gz"))
	sort.Strings(paths)
	var out []map[string]string
	for _, p := range paths {
		files := map[string]string{}
		for k, v := range readTarGz(e.t, p) {
			files[k[strings.Index(k, "/")+1:]] = v
		}
		out = append(out, files)
	}
	return out
}

func (e *incrementalEnv) state() *State {
	st, err := loadState(filepath.Join(e.p.RlyDir, stateName))
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func TestIncrementalBundles(t *testing.T) {
	e := newIncrementalEnv(t)
	bundle := func(args ...string) error { return run(append([]string{"push"}, args...)) }

	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	b := e.pushed()
	if len(b) != 1 || b[0]["logs/a.log"] != "1\n2\n" || b[0]["http/health.json"] != `{"n":1}` || b[0]["snapshot/app.db"] != "db1" {
		t.Fatalf("first bundle: %v", b)
	}

	// Nothing changed: no new bundle.
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	if n := len(e.pushed()); n != 1 {
		t.Fatalf("unchanged run created a bundle (%d total)", n)
	}

	// Appended lines only; the partial trailing line waits.
	e.appendLog("3\n4")
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	b = e.pushed()
	if len(b) != 2 || b[1]["logs/a.log"] != "3\n" {
		t.Fatalf("delta bundle: %q", b[len(b)-1]["logs/a.log"])
	}
	if _, ok := b[1]["http/health.json"]; ok {
		t.Error("unchanged http response re-sent")
	}
	if _, ok := b[1]["snapshot/app.db"]; ok {
		t.Error("unchanged snapshot re-sent")
	}
	if !strings.Contains(b[1]["MANIFEST.md"], "health.json: unchanged") || !strings.Contains(b[1]["MANIFEST.md"], "previous bundle: 20261015-") {
		t.Errorf("manifest:\n%s", b[1]["MANIFEST.md"])
	}

	// Completing the line, plus changed http and snapshot.
	e.appendLog("\n")
	*e.body = `{"n":2}`
	os.WriteFile(filepath.Join(e.p.Root, "data.db"), []byte("db2"), 0o644)
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	b = e.pushed()
	if len(b) != 3 || b[2]["logs/a.log"] != "4\n" || b[2]["http/health.json"] != `{"n":2}` || b[2]["snapshot/app.db"] != "db2" {
		t.Fatalf("third bundle: %v", b[2])
	}

	// Truncation resends from the start.
	os.WriteFile(e.logFile, []byte("x\n"), 0o644)
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	if got := e.pushed()[3]["logs/a.log"]; got != "x\n" {
		t.Fatalf("after truncation: %q", got)
	}

	// Replacement (new inode, larger than the old offset) resends too. The
	// new file is created before the old one goes, so the inode can't be
	// reused; a plain delete+recreate may reuse it and is then only caught
	// if the file is smaller than what was already sent.
	repl := e.logFile + ".new"
	os.WriteFile(repl, []byte("r1\nr2\nr3\n"), 0o644)
	os.Rename(repl, e.logFile)
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	if got := e.pushed()[4]["logs/a.log"]; got != "r1\nr2\nr3\n" {
		t.Fatalf("after replacement: %q", got)
	}

	// --full sends everything again.
	if err := bundle("--full"); err != nil {
		t.Fatal(err)
	}
	b = e.pushed()
	if len(b) != 6 || b[5]["logs/a.log"] != "r1\nr2\nr3\n" || b[5]["http/health.json"] != `{"n":2}` || b[5]["snapshot/app.db"] != "db2" {
		t.Fatalf("full bundle: %v", b[5])
	}
}

func TestFailedPushStaysPending(t *testing.T) {
	e := newIncrementalEnv(t)
	bundle := func(args ...string) error { return run(append([]string{"push"}, args...)) }
	if err := bundle(); err != nil {
		t.Fatal(err)
	}

	failing := filepath.Join(t.TempDir(), "failssh")
	os.WriteFile(failing, []byte("#!/bin/sh\ncat >/dev/null\nexit 1\n"), 0o755)
	e.setSSH(failing)
	e.appendLog("5\n")
	if err := bundle(); err == nil {
		t.Fatal("expected push failure")
	}
	if st := e.state(); len(st.Pending) != 1 || st.Logs[e.logFile].Offset != int64(len("1\n2\n5\n")) {
		t.Fatalf("state should advance with the bundle pending: %+v", st)
	}

	// --local adds a second pending bundle without trying to push.
	e.setSSH(e.goodSSH)
	e.appendLog("6\n")
	if err := bundle("--local"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.state().Pending); n != 2 {
		t.Fatalf("pending = %d, want 2", n)
	}

	// Nothing new, but pending bundles get pushed, oldest first.
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	b := e.pushed()
	if len(b) != 3 || b[1]["logs/a.log"] != "5\n" || b[2]["logs/a.log"] != "6\n" {
		t.Fatalf("pending push: %v", b)
	}
	if n := len(e.state().Pending); n != 0 {
		t.Fatalf("pending left: %d", n)
	}

	// A pending bundle plus a new one in the same run; no content repeats.
	e.setSSH(failing)
	e.appendLog("7\n")
	bundle()
	e.setSSH(e.goodSSH)
	e.appendLog("8\n")
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	b = e.pushed()
	if len(b) != 5 || b[3]["logs/a.log"] != "7\n" || b[4]["logs/a.log"] != "8\n" {
		t.Fatalf("pending+new: %v", b)
	}
}

func TestCopyLogDelta(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.log")
	os.WriteFile(src, []byte("aa\nbbb\ncc\npartial"), 0o644)
	cases := []struct {
		start int64
		want  string
		lines int
	}{
		{0, "aa\nbbb\ncc\n", 3}, // whole file; the partial line waits
		{3, "bbb\ncc\n", 2},
		{10, "", 0}, // only the partial line is left
	}
	for i, c := range cases {
		out := filepath.Join(dir, fmt.Sprintf("out%d", i), "a.log")
		d, err := copyLogDelta(src, out, c.start)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != c.want || d.lines != c.lines || d.from != c.start || d.end != 10 {
			t.Errorf("case %d: got %q %+v", i, got, d)
		}
	}
	// Large files cross the read-chunk boundary.
	var b strings.Builder
	for i := 0; i < 50000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	big := filepath.Join(dir, "big.log")
	os.WriteFile(big, []byte(b.String()+"tail"), 0o644)
	d, err := copyLogDelta(big, filepath.Join(dir, "bigout", "big.log"), 0)
	if err != nil || d.lines != 50000 || d.end != int64(b.Len()) {
		t.Fatalf("big: %+v %v", d, err)
	}
}

// fakeTerminal makes the size prompt think stdin is a terminal that answers
// with answer.
func fakeTerminal(t *testing.T, answer string) {
	oldTTY, oldIn := stdinIsTerminal, promptIn
	stdinIsTerminal = func() bool { return true }
	promptIn = strings.NewReader(answer)
	t.Cleanup(func() { stdinIsTerminal, promptIn = oldTTY, oldIn })
}

func noTerminal(t *testing.T) {
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = old })
}

func TestBundleSizeLimit(t *testing.T) {
	e := newIncrementalEnv(t)
	t.Setenv("RLY_MAX_BUNDLE_BYTES", "1K")
	bundle := func(args ...string) error { return run(append([]string{"push"}, args...)) }
	lines := func(from, to int) string {
		var b strings.Builder
		for i := from; i <= to; i++ {
			fmt.Fprintf(&b, "line %04d\n", i)
		}
		return b.String()
	}
	staged := func() []string {
		got, _ := filepath.Glob(filepath.Join(e.p.RlyDir, "staging", "*.tar.gz"))
		return got
	}
	statePath := filepath.Join(e.p.RlyDir, stateName)

	// First bundle of a log sends the whole file; at 2000 bytes it is over
	// the 1K limit, so without a terminal it is refused and nothing changes.
	os.WriteFile(e.logFile, []byte(lines(1, 200)), 0o644)
	noTerminal(t)
	err := bundle()
	if err == nil || !strings.Contains(err.Error(), "over max_bundle_bytes 1K") || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want over-limit error, got %v", err)
	}
	if len(staged()) != 0 || len(e.pushed()) != 0 {
		t.Fatal("over-limit refusal must not write or push a bundle")
	}
	if _, err := os.Stat(statePath); err == nil {
		t.Fatal("over-limit refusal must not write state")
	}

	// --yes sends it, whole.
	if err := bundle("--yes"); err != nil {
		t.Fatal(err)
	}
	if got := e.pushed()[0]["logs/a.log"]; got != lines(1, 200) {
		t.Fatalf("first bundle should carry the whole log, got %d bytes", len(got))
	}
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	if n := len(e.pushed()); n != 1 {
		t.Fatalf("data sent twice (%d bundles)", n)
	}

	// Over the limit at a terminal: "n" aborts cleanly, state untouched.
	e.appendLog(lines(201, 400))
	before, _ := os.ReadFile(statePath)
	fakeTerminal(t, "n\n")
	if err := bundle(); err != nil {
		t.Fatalf("declining should not be an error: %v", err)
	}
	if after, _ := os.ReadFile(statePath); string(after) != string(before) || len(e.pushed()) != 1 {
		t.Fatal("declining must not bundle or advance state")
	}

	// "y" proceeds, with only the new lines.
	fakeTerminal(t, "y\n")
	if err := bundle(); err != nil {
		t.Fatal(err)
	}
	if got := e.pushed()[1]["logs/a.log"]; got != lines(201, 400) {
		t.Fatalf("after yes: %d bytes", len(got))
	}

	// --full has no limit and never asks, even without a terminal.
	noTerminal(t)
	if err := bundle("--full"); err != nil {
		t.Fatal(err)
	}
	if got := e.pushed()[2]["logs/a.log"]; got != lines(1, 400) {
		t.Fatalf("full should carry the whole log, got %d bytes", len(got))
	}
}

// staged returns the local (unpushed) bundles' contents in order, each keyed
// by path inside the bundle.
func staged(t *testing.T, p *Project) []map[string]string {
	paths, _ := filepath.Glob(filepath.Join(p.RlyDir, "staging", "*-bundle.tar.gz"))
	sort.Strings(paths)
	var out []map[string]string
	for _, path := range paths {
		files := map[string]string{}
		for k, v := range readTarGz(t, path) {
			files[k[strings.Index(k, "/")+1:]] = v
		}
		out = append(out, files)
	}
	return out
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLogSources(t *testing.T) {
	clearEnv(t)
	config := func(otherName string) string {
		return fmt.Sprintf(`
[[log]]
path = "logs/*.log"
skip = ["noisy"]
[[log]]
path = "other/server.log"
name = %q
[[log]]
path = "missing/*.log"
`, otherName)
	}
	p := newProject(t, config("other.log"), "")
	writeFile(t, filepath.Join(p.Root, "logs", "server.log"), "s1\n")
	writeFile(t, filepath.Join(p.Root, "logs", "noisy.log"), "n1\n")
	other := filepath.Join(p.Root, "other", "server.log")
	writeFile(t, other, "o1\n")
	t.Chdir(p.Root)

	if err := run([]string{"push", "--local"}); err != nil {
		t.Fatal(err)
	}
	b := staged(t, p)
	if len(b) != 1 || b[0]["logs/server.log"] != "s1\n" || b[0]["logs/other.log"] != "o1\n" {
		t.Fatalf("first bundle: %v", b)
	}
	if _, ok := b[0]["logs/noisy.log"]; ok {
		t.Error("noisy.log should be skipped")
	}
	if man := b[0]["MANIFEST.md"]; !strings.Contains(man, "nothing matches") || !strings.Contains(man, "missing") {
		t.Errorf("manifest should note the source matching nothing:\n%s", man)
	}

	// State is keyed by source path: renaming a log in the bundle resends
	// nothing, and the next new line lands under the new name.
	os.WriteFile(p.ConfigFile, []byte(config("renamed.log")), 0o644)
	if err := run([]string{"push", "--local"}); err != nil {
		t.Fatal(err)
	}
	if n := len(staged(t, p)); n != 1 {
		t.Fatalf("renaming should not resend (%d bundles)", n)
	}
	f, _ := os.OpenFile(other, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("o2\n")
	f.Close()
	if err := run([]string{"push", "--local"}); err != nil {
		t.Fatal(err)
	}
	if b := staged(t, p); len(b) != 2 || b[1]["logs/renamed.log"] != "o2\n" {
		t.Fatalf("after rename: %v", b[len(b)-1])
	}
}

func TestLogSourceNameCollision(t *testing.T) {
	clearEnv(t)
	p := newProject(t, `
[[log]]
path = "a/server.log"
[[log]]
path = "b/*.log"
`, "")
	writeFile(t, filepath.Join(p.Root, "a", "server.log"), "a\n")
	writeFile(t, filepath.Join(p.Root, "b", "server.log"), "b\n")
	t.Chdir(p.Root)
	err := run([]string{"push", "--local"})
	if err == nil || !strings.Contains(err.Error(), "logs/server.log") || !strings.Contains(err.Error(), "name =") {
		t.Fatalf("want collision error, got %v", err)
	}
	if len(staged(t, p)) != 0 {
		t.Fatal("collision must not bundle anything")
	}
	if _, err := os.Stat(filepath.Join(p.RlyDir, stateName)); err == nil {
		t.Fatal("collision must not write state")
	}
}

func TestLogSourceValidation(t *testing.T) {
	clearEnv(t)
	for _, c := range []struct{ config, want string }{
		{"[[log]]\npath = \"logs/*.log\"\nname = \"x.log\"\n", "is a glob"},
		{"[[log]]\nname = \"x.log\"\n", "no path"},
		{"[[log]]\npath = \"a.log\"\nname = \"sub/x.log\"\n", "plain file name"},
	} {
		p := newProject(t, c.config, "")
		_, err := loadConfig(p)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("config %q: want error containing %q, got %v", c.config, c.want, err)
		}
	}
}

func TestUnknownKeys(t *testing.T) {
	clearEnv(t)
	for _, c := range []struct{ config, local, want string }{
		{"[[logs]]\npath = \"a.log\"\n", "", "config: unknown key logs"},
		{"[remote]\npath = \"~/in\"\n", "", "unknown key remote.path"},
		{"[[pull]]\nname = \"m\"\ntyps = [\"png\"]\n", "", "unknown key pull.typs"},
		{"", "[remote]\nroot = \"~/p\"\ntarget = 1\n", "config.local"},
		{"", "stagin_dir = \"x\"\n", "config.local: unknown key stagin_dir"},
	} {
		p := newProject(t, c.config, c.local)
		if _, err := loadConfig(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("config %q / local %q: want error containing %q, got %v", c.config, c.local, c.want, err)
		}
	}
}

func TestLogOverride(t *testing.T) {
	clearEnv(t)
	p := newProject(t, "[[log]]\npath = \"logs/*.log\"\n", "")
	writeFile(t, filepath.Join(p.Root, "logs", "a.log"), "a\n")
	writeFile(t, filepath.Join(p.Root, "sub", "b.log"), "b\n")
	t.Chdir(filepath.Join(p.Root, "sub"))

	// --log replaces the configured sources, relative to the cwd as typed.
	if err := run([]string{"push", "--local", "--log", "b.log"}); err != nil {
		t.Fatal(err)
	}
	b := staged(t, p)
	if len(b) != 1 || b[0]["logs/b.log"] != "b\n" {
		t.Fatalf("--log bundle: %v", b)
	}
	if _, ok := b[0]["logs/a.log"]; ok {
		t.Error("--log should replace the configured sources")
	}

	// RLY_LOGS does the same, comma-separated; a flag beats it.
	t.Setenv("RLY_LOGS", "b.log, ../logs/a.log")
	cfg, err := loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.applyOverrides(Overrides{}); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Logs) != 2 || cfg.Logs[1].Path != filepath.Join(p.Root, "logs", "a.log") {
		t.Fatalf("RLY_LOGS: %+v", cfg.Logs)
	}
	if err := cfg.applyOverrides(Overrides{Logs: []string{"x.log"}}); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Logs) != 1 || filepath.Base(cfg.Logs[0].Path) != "x.log" {
		t.Fatalf("--log over RLY_LOGS: %+v", cfg.Logs)
	}
}

func TestPushFileFlags(t *testing.T) {
	e := newIncrementalEnv(t)
	a := filepath.Join(e.p.Root, "a.txt")
	b := filepath.Join(e.p.Root, "sub", "b.txt")
	writeFile(t, a, "A")
	writeFile(t, b, "B")

	if err := run([]string{"push", a}); err == nil || !strings.Contains(err.Error(), "--file") {
		t.Errorf("positional file: want --file hint, got %v", err)
	}
	for _, flag := range []string{"--full", "--local", "--yes"} {
		if err := run([]string{"push", "--file", a, flag}); err == nil || !strings.Contains(err.Error(), "can't be combined") {
			t.Errorf("--file with %s: got %v", flag, err)
		}
	}
	if err := run([]string{"push", "--file", a, "--file", filepath.Join(e.p.Root, "a.txt")}); err == nil {
		t.Error("two files with the same name should be refused")
	}

	// Several files in one run; no bundle is built.
	if err := run([]string{"push", "--file", a, "--file", b}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if got, _ := filepath.Glob(filepath.Join(e.remoteHome, "proj", ".rly", "files", "*-"+name)); len(got) != 1 {
			t.Errorf("%s not pushed: %v", name, got)
		}
	}
	if len(e.pushed()) != 0 || len(staged(t, e.p)) != 0 {
		t.Error("push --file must not bundle")
	}
}

func TestActivityLog(t *testing.T) {
	e := newIncrementalEnv(t)
	logPath := filepath.Join(e.p.RlyDir, activityName)
	if err := run([]string{"push"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"push"}); err != nil { // nothing new
		t.Fatal(err)
	}
	e.appendLog("3\n")
	if err := run([]string{"push", "--local"}); err != nil {
		t.Fatal(err)
	}
	failing := filepath.Join(t.TempDir(), "failssh")
	os.WriteFile(failing, []byte("#!/bin/sh\ncat >/dev/null\nexit 1\n"), 0o755)
	e.setSSH(failing)
	run([]string{"push"})
	writeFile(t, filepath.Join(e.p.Root, "note.txt"), "n")
	e.setSSH(e.goodSSH)
	if err := run([]string{"push", "--file", "note.txt"}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := [][]string{
		{"push", "ok", "-bundle.tar.gz", "→ box:~/proj/.rly/bundles/"},
		{"push", "nothing", "nothing new since"},
		{"push", "local", "kept locally (--local); 1 pending"},
		{"push", "failed", "nothing new since", "1 pending"},
		{"push --file", "ok", "note.txt", "→ box:~/proj/.rly/files/"},
	}
	if len(lines) != len(want) {
		t.Fatalf("activity log has %d lines, want %d:\n%s", len(lines), len(want), data)
	}
	for i, parts := range want {
		if _, err := time.Parse(time.RFC3339, strings.Fields(lines[i])[0]); err != nil {
			t.Errorf("line %d: bad timestamp: %q", i, lines[i])
		}
		for _, p := range parts {
			if !strings.Contains(lines[i], p) {
				t.Errorf("line %d %q: missing %q", i, lines[i], p)
			}
		}
	}
}

// pullEnv is a project whose "remote" is a local temp dir reached through
// the fake ssh, with the project at proj/ under the remote home.
type pullEnv struct {
	p      *Project
	remote string // the remote project root
	opened []string
}

func newPullEnv(t *testing.T, pulls string) *pullEnv {
	t.Helper()
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	clearEnv(t)
	remoteHome := t.TempDir()
	e := &pullEnv{remote: filepath.Join(remoteHome, "proj")}
	os.MkdirAll(e.remote, 0o755)
	e.p = newProject(t, "[remote]\ntarget = \"box\"\nroot = \"proj\"\n"+pulls,
		fmt.Sprintf("[remote]\nssh = %q\n", fakeSSH(t, remoteHome)))
	t.Chdir(e.p.Root)
	old := openFunc
	openFunc = func(dir string) error { e.opened = append(e.opened, dir); return nil }
	t.Cleanup(func() { openFunc = old })
	return e
}

func (e *pullEnv) remoteFile(t *testing.T, rel, content string) {
	writeFile(t, filepath.Join(e.remote, rel), content)
}

func (e *pullEnv) local(rel string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(e.p.Root, rel))
	return string(b), err == nil
}

const mocksPull = `
[[pull]]
name = "mocks"
types = ["html", ".png"]
open = true
`

func TestPull(t *testing.T) {
	e := newPullEnv(t, mocksPull)
	e.remoteFile(t, ".rly/mocks/a-01.html", "<p>a</p>")
	e.remoteFile(t, ".rly/mocks/img/b.png", "png1")
	e.remoteFile(t, ".rly/mocks/make.sh", "rm -rf /")
	e.remoteFile(t, ".rly/mocks/scripts/gen.py", "x")

	if err := run([]string{"pull"}); err != nil {
		t.Fatal(err)
	}
	if got, ok := e.local(".rly/mocks/a-01.html"); !ok || got != "<p>a</p>" {
		t.Errorf("a-01.html = %q %v", got, ok)
	}
	if got, ok := e.local(".rly/mocks/img/b.png"); !ok || got != "png1" {
		t.Errorf("b.png = %q %v", got, ok)
	}
	if _, ok := e.local(".rly/mocks/make.sh"); ok {
		t.Error("make.sh is not whitelisted and must not be pulled")
	}
	if _, err := os.Stat(filepath.Join(e.p.RlyDir, "mocks", "scripts")); err == nil {
		t.Error("folders with nothing whitelisted must not be created")
	}
	if len(e.opened) != 1 || e.opened[0] != filepath.Join(e.p.RlyDir, "mocks") {
		t.Errorf("opened = %v", e.opened)
	}

	// Append-only: a file gone from the remote stays here; new and changed
	// files arrive and are reported.
	os.Remove(filepath.Join(e.remote, ".rly", "mocks", "a-01.html"))
	e.remoteFile(t, ".rly/mocks/a-02.html", "<p>a2</p>")
	e.remoteFile(t, ".rly/mocks/img/b.png", "png2!")
	os.Chtimes(filepath.Join(e.remote, ".rly", "mocks", "img", "b.png"), time.Now(), time.Now().Add(time.Hour))
	if err := run([]string{"pull"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.local(".rly/mocks/a-01.html"); !ok {
		t.Error("pull must never delete local files")
	}
	if got, _ := e.local(".rly/mocks/a-02.html"); got != "<p>a2</p>" {
		t.Errorf("a-02.html = %q", got)
	}
	if got, _ := e.local(".rly/mocks/img/b.png"); got != "png2!" {
		t.Errorf("updated b.png = %q", got)
	}

	log, _ := os.ReadFile(filepath.Join(e.p.RlyDir, activityName))
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "mocks: 2 new, 0 updated") ||
		!strings.Contains(lines[1], "mocks: 1 new, 1 updated") || !strings.Contains(lines[1], "← box:proj/.rly/mocks/") {
		t.Errorf("activity log:\n%s", log)
	}

	// Nothing new is reported as such, and doesn't open the folder.
	if err := run([]string{"pull"}); err != nil {
		t.Fatal(err)
	}
	log, _ = os.ReadFile(filepath.Join(e.p.RlyDir, activityName))
	if !strings.Contains(string(log), "mocks: nothing new") || len(e.opened) != 2 {
		t.Errorf("opened %v, activity log:\n%s", e.opened, log)
	}
}

func TestPullFailures(t *testing.T) {
	e := newPullEnv(t, mocksPull+`
[[pull]]
name = "docs"
types = ["txt"]

[[pull]]
name = "later"
types = ["txt"]
`)
	e.remoteFile(t, ".rly/mocks/a.html", "a")
	e.remoteFile(t, ".rly/docs/d.txt", "d")
	// An unreadable remote folder makes rsync fail for that entry only.
	docs := filepath.Join(e.remote, ".rly", "docs")
	os.Chmod(docs, 0o000)
	t.Cleanup(func() { os.Chmod(docs, 0o755) })
	err := run([]string{"pull"})
	if err == nil || !strings.Contains(err.Error(), "1 of 3") {
		t.Fatalf("want one failed pull, got %v", err)
	}
	if _, ok := e.local(".rly/mocks/a.html"); !ok {
		t.Error("a failing entry must not stop the others")
	}
	log, _ := os.ReadFile(filepath.Join(e.p.RlyDir, activityName))
	// A folder not on the remote yet is not a failure.
	for _, want := range []string{"pull        failed   docs:", "later: nothing yet (no .rly/later/ on box)"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("activity log missing %q:\n%s", want, log)
		}
	}
	if _, err := os.Stat(filepath.Join(e.p.RlyDir, "later")); err == nil {
		t.Error("a pull with nothing on the remote must not create its folder")
	}

	// A remote root that doesn't exist fails up front.
	os.WriteFile(e.p.localConfigFile(), []byte(strings.Replace(mustRead(t, e.p.localConfigFile()), "[remote]\n", "[remote]\nroot = \"gone\"\n", 1)), 0o644)
	if err := run([]string{"pull"}); err == nil || !strings.Contains(err.Error(), "gone doesn't exist there") {
		t.Errorf("missing root: %v", err)
	}

	// No entries, or no remote: clear errors before any transfer.
	os.WriteFile(e.p.ConfigFile, []byte("[remote]\ntarget = \"box\"\n"), 0o644)
	if err := run([]string{"pull"}); err == nil || !strings.Contains(err.Error(), "no [[pull]] entries") {
		t.Errorf("no entries: %v", err)
	}
	os.WriteFile(e.p.ConfigFile, []byte(mocksPull), 0o644)
	if err := run([]string{"pull"}); err == nil || !strings.Contains(err.Error(), "no remote target") {
		t.Errorf("no remote: %v", err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPullValidation(t *testing.T) {
	clearEnv(t)
	entry := func(extra string) string {
		return "[[pull]]\nname = \"m\"\n" + extra
	}
	for _, c := range []struct{ config, want string }{
		{entry(""), "has no types"},
		{entry("types = []\n"), "has no types"},
		{entry("types = [\"*.png\"]\n"), "plain file extension"},
		{entry("types = [\"a/png\"]\n"), "plain file extension"},
		{"[[pull]]\ntypes = [\"png\"]\n", "no name"},
		{"[[pull]]\nname = \"a/b\"\ntypes = [\"png\"]\n", "plain folder name"},
		{"[[pull]]\nname = \"..\"\ntypes = [\"png\"]\n", "plain folder name"},
		{"[[pull]]\nname = \"files\"\ntypes = [\"png\"]\n", "reserved name"},
		{"[[pull]]\nname = \"m\"\npath = \"a\"\ntypes = [\"png\"]\n", "unknown key pull.path"},
		{entry("types = [\"png\"]\n") + entry("types = [\"png\"]\n"), "two [[pull]] entries"},
	} {
		p := newProject(t, c.config, "")
		if _, err := loadConfig(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("config %q: want error containing %q, got %v", c.config, c.want, err)
		}
	}
	p := newProject(t, entry("types = [\".PNG\", \" svg \"]\n"), "")
	cfg, err := loadConfig(p)
	if err != nil || strings.Join(cfg.Pulls[0].Types, ",") != "PNG,svg" {
		t.Errorf("types not normalized: %+v %v", cfg, err)
	}
}

func TestRemotePullPath(t *testing.T) {
	for _, c := range []struct{ root, name, want string }{
		{"work/proj", "mocks", "work/proj/.rly/mocks/"},
		{"~/work/proj/", "mocks", "work/proj/.rly/mocks/"},
		{"/srv/proj", "docs", "/srv/proj/.rly/docs/"},
		{"~", "m", ".rly/m/"},
	} {
		if got := remotePullPath(c.root, c.name); got != c.want {
			t.Errorf("remotePullPath(%q, %q) = %q, want %q", c.root, c.name, got, c.want)
		}
	}
}
