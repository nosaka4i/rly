package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// remoteDirExpr renders a remote directory for the remote shell, letting a
// leading "~" expand there while quoting everything else.
func remoteDirExpr(p string) string {
	switch {
	case p == "~":
		return `"$HOME"`
	case strings.HasPrefix(p, "~/"):
		return `"$HOME"/` + shellQuote(p[2:])
	default:
		return shellQuote(p)
	}
}

// Exit codes the push script uses to tell its own failures apart.
const (
	exitNoRoot = 97 // the project's remote root doesn't exist
	exitMkdir  = 98 // the destination folder couldn't be created
)

// pushFile streams one local file to <dest.dir>/<remoteName> over a single
// ssh connection. It needs nothing on the remote side beyond a POSIX shell,
// and writes to a temp name first so readers never see partial files. When
// dest.root is set it must already exist there: only the folders below it
// are created, so a wrong root fails instead of growing a stray tree.
func pushFile(cfg *Config, dest pushDest, local, remoteName string) error {
	if cfg.Remote.Target == "" {
		return errors.New("no remote target configured (set [remote] target in .rly/config.local or ~/.rly/global.config, $RLY_REMOTE, or --remote)")
	}
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()

	dir := remoteDirExpr(dest.dir)
	final := dir + "/" + shellQuote(remoteName)
	part := dir + "/" + shellQuote("."+remoteName+".part")
	script := fmt.Sprintf("{ mkdir -p %s || exit %d; } && cat > %s && mv -f %s %s", dir, exitMkdir, part, part, final)
	if dest.root != "" {
		script = fmt.Sprintf("{ test -d %s || exit %d; } && %s", remoteDirExpr(dest.root), exitNoRoot, script)
	}

	cmd := sshCommand(cfg, script)
	cmd.Stdin = f
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		code := -1
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		switch {
		case code == exitNoRoot:
			return fmt.Errorf("push to %s failed: %s doesn't exist there\nset [remote] root in .rly/config.local to the project's path on %s", cfg.Remote.Target, dest.root, cfg.Remote.Target)
		case code == exitMkdir && cfg.Remote.Path != "":
			return fmt.Errorf("push to %s failed: %s doesn't exist there and couldn't be created\nuse an explicit path on the remote side: --remote-path is used as-is there\n(quote ~ as '~/…' so your local shell doesn't expand it)", cfg.Remote.Target, dest.dir)
		case code == exitMkdir:
			return fmt.Errorf("push to %s failed: can't create %s there", cfg.Remote.Target, dest.dir)
		}
		return fmt.Errorf("push to %s failed: %w", cfg.Remote.Target, err)
	}
	return nil
}

// sshCommand builds an ssh invocation of script on the remote target.
func sshCommand(cfg *Config, script string) *exec.Cmd {
	sshArgs := strings.Fields(cfg.Remote.SSH)
	if len(sshArgs) == 0 {
		sshArgs = []string{"ssh"}
	}
	args := append(sshArgs[1:], cfg.Remote.Target, script)
	return exec.Command(sshArgs[0], args...)
}

func remoteDisplay(cfg *Config, dest pushDest, name string) string {
	return cfg.Remote.Target + ":" + dest.dir + "/" + name
}
