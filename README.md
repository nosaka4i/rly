# rly

Relay short-term project assets — logs, DB snapshots, mockups, test output —
between the machine running your code and the machine where you (or an AI
coding agent) work, over your existing SSH access.

- **`rly push`** snapshots what's happening here (tee'd logs, HTTP state
  endpoints, DB backups) into one timestamped archive and pushes it to the
  remote, so an agent there can read the logs directly instead of you
  copy-pasting terminal output.
- **`rly pull`** copies whitelisted files (e.g. HTML and image mockups the
  agent wrote) from folders on the remote into this checkout.

Both are started from the local side, so the remote never needs to reach
you (NAT and firewalls are fine).

- **Bundle, don't stream**: each push is one `YYYYMMDD-HHMMSS-bundle.tar.gz`.
- **No duplication**: each bundle holds only what's new since the last one,
  so every log line is sent exactly once.
- **No code changes**: processes just `tee` their output into a log dir.
- **Bounded**: a bundle over `max_bundle_bytes` (default 50M uncompressed)
  needs your OK before it's built; nothing is ever silently dropped.
- **Graceful**: anything unreachable is skipped and noted in `MANIFEST.md`.
- **Only ssh needed**: a push is a single `ssh` call; a pull is `rsync`
  over ssh. No new server or credentials. Aliases from `~/.ssh/config` work
  as-is.
- **Whitelisted, append-only pulls**: only listed file types cross, and
  nothing local is ever deleted.
- **Activity log**: every push and pull is one line in `.rly/activity.log`.

**Scope: dev/test only.** `rly` is for the development and testing loop, not
production. For production observability, use a proper centralized logging
stack such as Grafana Loki, OpenSearch, or the ELK stack, with shippers like
Vector, Fluent Bit, or the OpenTelemetry Collector.

## Install

```sh
go install github.com/nosaka4i/rly@latest
```

## Quick start

```sh
cd ~/proj                # any project directory; git not required
rly init                 # creates .rly/ (at the git root if inside a repo)
$EDITOR .rly/config      # set remote target, log sources, snapshots, pulls; check it in
./server 2>&1 | tee -a logs/server.log     # however your processes run
rly push                 # bundle what's new + push
rly push --file ./test-output.txt   # push one file, timestamp-prefixed
rly pull                 # pull the configured folders (e.g. mockups)
```

## Commands

| Command | |
|---|---|
| `rly push` | Bundle what's new since the last bundle into the staging dir, push it. `--full` for everything, `--local` to keep it pending locally |
| `rly push --file PATH` | Push files as-is as `<timestamp>-<name>` (repeatable); skips all gathering. Works outside a project with `--remote` |
| `rly pull` | rsync every `[[pull]]` entry's remote folder here: whitelisted types only, append-only |
| `rly init [DIR]` | Create `.rly/` in the project (git root, else current dir, or DIR): config template, `.gitignore`, staging dir. On an existing project, adds missing `.gitignore` lines |
| `rly config` | Print the resolved configuration |

Running `rly` with no command prints help. Every command takes `--help`.

Tab completion: `source <(rly completion bash)` (also `zsh`, `fish`,
`powershell`).

## Configuration

Each project directory — a git repo or any other folder — has its own
`.rly/` directory:

```
.rly/
  config         # what to collect and pull — TOML, checked in
  config.local   # personal overrides (e.g. your ssh alias) — gitignored
  staging/       # bundles are built here — gitignored
  state.json     # what earlier bundles already sent — gitignored
  activity.log   # one line per push/pull — gitignored
  inbox/         # on the receiving side: pushes land here — gitignored
  .gitignore     # written by `rly init`
```

`rly` finds it by walking up from the current directory, the way git finds
`.git`, so running from any subdirectory uses the same project. Relative
paths in the config are resolved from the project root. Outside a project, `rly`
tells you to run `rly init`; it never guesses.

Precedence: **flag > env var > `.rly/config.local` > `.rly/config`**.
`config.local` uses the same keys; tables merge key by key, and arrays
replace.

```toml
# staging_dir = ".rly/staging"   # default
# max_bundle_bytes = "50M"       # default; ask before bigger bundles

[remote]
target = "devbox"            # ssh alias, host, or user@host
# root = "work/src/github.com/me/proj"  # default: same path under $HOME as here
# path = "~/.rly/inbox/proj" # where pushes land; default: <root>/.rly/inbox
# ssh = "ssh -p 2222"

# Log sources: any number, wherever the logs live. No default.
[[logs]]
path = "logs/*.log"          # glob, relative to the project root
skip = ["noisy"]             # optional; "noisy" matches noisy.log

[[logs]]
path = "~/.ollama/logs/server.log"
name = "ollama.log"          # optional name inside the bundle (files only)

[[http]]
name = "health"
url = "http://localhost:3000/health"
timeout = "10s"

# WAL-safe sqlite backup; {out} is the path the command must write to.
[[snapshot]]
name = "db"
command = "sqlite3 data/app.db \".backup {out}\""
output = "app.db"

# Pull the agent's mockups into this checkout (rly pull).
[[pull]]
name = "mockups"
path = ".mockups"            # remote folder, relative to [remote] root
to = ".mockups"              # local folder, relative to the project root
types = ["html", "png", "jpg", "svg", "pdf", "css", "js"]  # required whitelist
open = true                  # open the folder afterwards
```

| Setting | Env var | Flag |
|---|---|---|
| config file | `RLY_CONFIG` | `--config` |
| `staging_dir` | `RLY_STAGING` | `--staging` |
| `remote.target` | `RLY_REMOTE` | `--remote` |
| `remote.path` | `RLY_REMOTE_PATH` | `--remote-path` |
| `[[logs]]` sources | `RLY_LOGS` (comma-separated) | `--log PATH` (repeatable) |
| `max_bundle_bytes` | `RLY_MAX_BUNDLE_BYTES` | `--max-bundle-bytes` |

`--log`/`RLY_LOGS` replace the configured log sources for that run (paths
relative to the current directory). Each bundled log is named after its
file, or `name`; two sources landing on the same name is an error, so set
`name` on one of them.

Sizes accept `512K`, `50M`, `1.5G` (base 1024) or a plain byte count.

`--local` builds the bundle locally only; it stays pending and goes out
with the next `rly push`. With no remote target configured, the bundle is
kept locally and `rly` says so.

### Remote paths

By default rly assumes both machines keep the project at the same path
under `$HOME` (e.g. `~/work/src/github.com/me/proj` on both), so
`[remote] root` is that relative path and pushes land in
`<root>/.rly/inbox/`. A project outside `$HOME`, or a different layout on
the remote, needs `root` (or `path`) in `.rly/config.local`.

## Pulls

`rly pull` runs each `[[pull]]` entry in turn:

```sh
rsync -a -z -m --include='*/' --include='*.html' … --exclude='*' \
  devbox:<root>/<path>/ <project>/<to>/
```

- **Whitelist**: `types` is required; only those extensions cross, so a
  stray script in the remote folder never reaches you. Folders with nothing
  whitelisted aren't created.
- **Append-only**: no `--delete`; a file removed on the remote stays here.
- **Report**: `mockups: 3 new, 1 updated (410K) ← devbox:…/.mockups/`, in
  the terminal and in `.rly/activity.log`.
- `open = true` opens the folder afterwards (`open` on macOS, `xdg-open`
  elsewhere).
- One failing entry doesn't stop the others; the exit status says if any
  failed.

Needs `rsync` on both ends; macOS's built-in openrsync works.

## Activity log

Every `push`, `push --file` and `pull`, successful or not, appends one line
to `.rly/activity.log`:

```
2026-12-21T23:50:01+08:00 push        ok       20261221-235001-bundle.tar.gz 1.2M → devbox:…/.rly/inbox/
2026-12-21T23:51:30+08:00 push        nothing  nothing new since 20261221-235001-bundle
2026-12-21T23:52:10+08:00 pull        ok       mockups: 3 new, 1 updated (410K) ← devbox:…/.mockups/
```

## Incremental bundles

`rly push` records in `.rly/state.json` how far into each log it has
sent, and a hash of each HTTP response and snapshot. Each bundle then holds
only:

- **logs**: complete lines appended since the last bundle (a trailing
  partial line waits for the next one). A log's first bundle carries the
  whole file, and a log that shrank or was replaced (new inode) is sent
  again from the start. There are no line caps.
- **HTTP / snapshots**: only if the content changed.

If nothing is new, no bundle is made. State advances as soon as a bundle
is written locally; a bundle whose push fails (or `--local`, or no
remote) stays **pending** and is pushed, oldest first, at the start of the
next `rly push` — so each piece of data lives in exactly one bundle.
`--full` ignores the state and sends everything, every log from its start.
Delete `state.json` to start over.

### Size limit

Before compressing, `rly push` adds up the bundle's uncompressed size. If
it's over `max_bundle_bytes` (default 50M — about 5M on the wire, since text
logs compress roughly 10:1):

- **at a terminal**, it asks: `bundle would be 180M (~18M compressed), over
  max_bundle_bytes 50M; continue? [y/N]`. Anything but `y` aborts with
  nothing bundled and the state untouched — no data is lost or skipped.
- **without a terminal** (scripts), it exits with an error, again bundling
  nothing.
- `--yes` / `-y` skips the question. `--full` is never limited.

## Authentication

`rly` handles no credentials. Each push is one plain `ssh` call with the
file on stdin (no rsync needed), and each pull is `rsync -e ssh`:

```sh
ssh <target> 'mkdir -p <path> && cat > <tmp> && mv <tmp> <final>'
```

So authentication is whatever `ssh` already does for that target:
`~/.ssh/config` aliases, `IdentityFile`, `ssh-agent` / the macOS Keychain,
`ProxyJump`, and so on. To use a different command, set
`[remote] ssh = "ssh -p 2222"`.

**Recommended: key-based auth**, so pushes never prompt:

```sh
ssh-keygen -t ed25519        # only if you don't have a key yet
ssh-copy-id devbox           # installs your public key on the remote
```

Optionally give the host an alias in `~/.ssh/config`:

```
Host devbox
  HostName 203.0.113.10
  User ubuntu
  IdentityFile ~/.ssh/id_ed25519
```

Verify with `ssh devbox true`: if that connects without a password, `rly`
will too.

**Without a key:** if the server allows password auth, `ssh` prompts on the
terminal on every run (it reads the password from the tty, not stdin, so
this works). Many servers and cloud VMs disable password auth, in which case
the push fails with `Permission denied`. `rly push` keeps the bundle
locally as pending when a push fails, and pushes it on the next run.

## Bundle layout

```
20261015-143000-bundle/
  MANIFEST.md        # previous bundle; what's new (with byte ranges),
                     # unchanged, and skipped and why
  logs/*.log
  http/<name>.json|.txt
  snapshot/<output>
```

Snapshot commands run via `sh -c` in `dir` (default: the project root),
with `{out}` replaced by the shell-quoted output path and `$RLY_OUT` set to
it.
