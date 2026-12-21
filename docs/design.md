# Relaying dev logs, state and mockups between machines

**Status: built — see [main.go](../main.go) and [cmd/](../cmd): one file per subcommand ([root.go](../cmd/root.go), [push.go](../cmd/push.go), [pull.go](../cmd/pull.go), [init.go](../cmd/init.go), [config.go](../cmd/config.go), [version.go](../cmd/version.go)) plus [bundle.go](../cmd/bundle.go), [state.go](../cmd/state.go), [project.go](../cmd/project.go), [ssh.go](../cmd/ssh.go), [activity.go](../cmd/activity.go), [size.go](../cmd/size.go), [fileid_unix.go](../cmd/fileid_unix.go). The 2026-12 changes (`bundle` → `push`, `push FILE` → `push --file`, `rly pull`, `.rly/activity.log`, in-repo inbox) were built 2026-12-21 and pass the tests here, but haven't yet been run against the real Mac ↔ `nosaka` pair; decided in [brainstorm.md](brainstorm.md).**

## Context

The AI coding agent runs on a small Linux box in the US. The app it is
working on (nosaka: a node server, plus ollama and whisper.cpp, which need
far more than the box's ~2GB of RAM) runs and is tested on a Mac in China.
The agent can't reach the Mac (NAT, firewall), and Claude isn't offered
there, so the agent can't run on the Mac either. Until rly, the only way
the agent saw a test run was the user copy-pasting terminal output, and a
bash prototype (`tools/rly/rly.sh` in the nosaka monorepo; see
[requirements.md](requirements.md)) that bundled hardcoded nosaka logs.

The other direction had its own tool. The agent writes mockups (HTML,
images) into the repo, and the user pulls them to the Mac with a
hardcoded script:

```sh
rsync -avz "nosaka:work/src/github.com/nosaka4i/$1/.mocks/" "$HOME/mockups/$1/"
open "$HOME/mockups/$1"
```

Both tools are started by hand on the Mac, over the same ssh access, and
move the same kind of thing: short-term assets that don't belong in the
repo. rly's purpose, restated 2026-12-21: **sync short-term assets that
don't belong in a repo (logs, DB snapshots, mockups, test output) between
the machine running the code and the machine running the agent, scoped to
a project.** Where this conflicts with [requirements.md](requirements.md)
(e.g. its "not a file-sync tool" non-goal), the brainstorm decisions win.

It is for the **dev/test loop only**. For production use a real logging
stack: Grafana Loki, OpenSearch or ELK, fed by Vector, Fluent Bit or the
OpenTelemetry Collector.

Non-goals: live streaming, process supervision (starting and stopping the
app is the dev launcher's job), two-way or general-purpose sync (each
transfer goes one way, from configured sources, started by the user).

## The mechanism

### CLI ([main.go](../main.go), [cmd/root.go](../cmd/root.go))

Built with cobra. A fresh command tree per `run()` so tests can call it
repeatedly. Both directions are started from the Mac, because Linux can't
reach it.

| Command | |
|---|---|
| `rly` | prints help, never acts |
| `rly push` | gather what's new, archive, push Mac → Linux (`--full`, `--local`, `--yes`); was `rly bundle` |
| `rly push --file PATH` | push one file as `<timestamp>-<name>`; repeatable; works without a project given `--remote`; was `rly push FILE` |
| `rly pull` | rsync every `[[pull]]` entry in the config, Linux → Mac |
| `rly init [DIR]` | create `.rly/` at DIR, else the git root, else cwd |
| `rly config` | print the merged, resolved config |
| `rly version` | `0.1.0` (bumped from `0.0.1` for the push/pull renames) |

`completion` exists but is hidden from help. `rly bundle` is renamed, not
aliased: there are no other users yet. `--no-push` becomes `--local`,
since `rly push --no-push` reads as nonsense. `--file` combined with any
bundle flag (`--full`, `--local`, `--log`, `--max-bundle-bytes`, `--yes`)
is an error.

### Project layout and discovery ([cmd/project.go](../cmd/project.go))

Every project directory (a git repo or any folder) has its own `.rly/`,
on both machines (the Mac needs a checkout of each project it pulls for):

```
.rly/config        TOML, checked in: what to collect and pull
.rly/config.local  personal overrides (ssh alias…), gitignored
.rly/staging/      archives, gitignored                       (Mac)
.rly/state.json    what has been sent, gitignored             (Mac)
.rly/activity.log  what rly did, gitignored                   (where rly runs)
.rly/inbox/        pushed bundles and files land, gitignored  (Linux)
.rly/.gitignore    written by init
```

`findProject` walks up from cwd to the nearest `.rly/config`, like git
finds `.git`; `--config`/`RLY_CONFIG` overrides it. No project means an
error telling you to run `rly init`, never a guess. Only a `config` file
counts: a bare `.rly/` folder doesn't make a project.

Precedence: **flag > env > config.local > config**. `config.local` is
overlaid on `config` as raw TOML maps (`mergeMaps`): tables merge key by
key, scalars and arrays replace. Relative paths in config resolve from the
project root; paths given as flags or env resolve from cwd, as typed.

Keys: `staging_dir`, `max_bundle_bytes` (`ByteSize` in
[cmd/size.go](../cmd/size.go): `"50M"`, `"1.5G"` or an integer), `[remote]
target/path/ssh` (+ `root`, proposed), `[[logs]] path/name/skip`,
`[[http]] name/url/timeout`, `[[snapshot]] name/command/output/dir/timeout`,
`[[pull]] name/path/to/types/open`. There is no default log
source and no default pull entry.

Log sources are where the logs already are; rly imposes no layout:

```toml
[[logs]]
path = "logs/*.log"                  # project-relative glob (nosaka tees here)

[[logs]]
path = "~/.ollama/logs/server.log"   # a file where a tool keeps it
name = "ollama.log"                  # name inside the bundle
```

`name` is only allowed on a non-glob `path`. Two sources resolving to the
same bundle name is an error before anything is gathered. `--log PATH`
(repeatable) or `RLY_LOGS` (comma-separated) replaces the configured
sources for one run. An old `[logs]` table (`dir`/`pattern`) is rejected
with the new form in the error message.

### Remote paths ([cmd/project.go](../cmd/project.go))

Both machines keep repos at the same path under `$HOME`
(`~/work/src/github.com/nosaka4i/<repo>`). So:

- **`[remote] root`**, the project's root on the remote, defaults to the
  local project root's path relative to `$HOME`, e.g. `work/src/github.com/nosaka4i/sentient`
  (passed relative, so the remote's own home is used). A local root
  outside `$HOME` with no `root` set is an error naming the key.
- **`[remote] path`**, where pushes land, defaults to `<root>/.rly/inbox`
  (was `~/.rly/inbox/<project dir name>`). A project-less
  `push --file --remote X` still defaults to `~/.rly/inbox`.
- Both can be set in `config.local` when layouts differ.

### Bundle pipeline ([cmd/bundle.go](../cmd/bundle.go))

`buildBundle` stages into a temp dir under `staging/`, then:

1. **Logs**: each file matched by a `[[logs]]` source (minus that
   source's `skip`) is copied into `logs/<name>` from its saved offset to
   its last `\n`. A source matching nothing is noted under "Skipped". A
   partial trailing line waits for the next bundle. The whole file goes
   when there is no saved offset (first bundle), when the file shrank or
   its inode changed ([cmd/fileid_unix.go](../cmd/fileid_unix.go)), and with
   `--full`. There are no line caps.
2. **HTTP**: GET each target. The body is saved (even on non-2xx) and kept
   only if its sha256 differs from the last bundle.
3. **Snapshots**: `sh -c` the command from the project root, with `{out}`
   replaced by the shell-quoted output path (and `$RLY_OUT`). For example
   `sqlite3 app.db ".backup {out}"`, which is WAL-safe where `cp` isn't.
   The output is kept only if its hash changed.
4. Nothing new means no bundle ("nothing new since …").
5. **Size check**: before compressing, sum the staged bytes. If the total
   is over `max_bundle_bytes` (default 50M, ~5M gzipped) and this isn't
   `--full`, call `confirmSize`: `--yes` proceeds; a terminal gets
   `continue? [y/N]`; no terminal means an error. Declining bundles
   nothing and saves no state.
6. Write `MANIFEST.md` (previous bundle, new log lines with byte ranges,
   unchanged items, skipped items with reasons). Then write
   `YYYYMMDD-HHMMSS-bundle.tar.gz` atomically (`.part` then rename),
   moving the name forward a second if it collides.

One failing source never fails the bundle; it is listed under "Skipped".

### State and zero duplication ([cmd/state.go](../cmd/state.go))

`state.json` holds the last bundle name, per-log `{offset, dev, ino}` keyed
by the log's absolute source path (so renaming `name` or reordering
sources never resends anything), the HTTP and snapshot hashes, and
`pending`: archives not yet pushed, oldest first. State is saved
atomically **as soon as the archive is written locally**, and the archive
joins `pending`. Every `rly push` first pushes pending archives in order,
stopping at the first failure, and then pushes the new one. So each byte
lives in exactly one archive, and a failed push is retried rather than
re-bundled. A corrupt state file is treated as a first run, with a
warning.

### Push transport ([cmd/ssh.go](../cmd/ssh.go))

There is one `ssh <target> '<script>'` per file, with the file on stdin:

```
mkdir -p DIR && cat > DIR/.NAME.part && mv -f DIR/.NAME.part DIR/NAME
```

The remote needs only a POSIX shell. A leading `~` in the remote path is
expanded remotely as `"$HOME"`, and everything else is single-quoted.
Authentication is the user's own ssh setup (config aliases, keys, agent,
ProxyJump); rly handles no credentials. `remote.ssh` swaps the command,
e.g. `ssh -p 2222` (tests use it to point at a fake ssh). A relative
remote path (the new default) is relative to the remote home, as with ssh
itself.

### Pull ([cmd/pull.go](../cmd/pull.go))

The Linux → Mac direction, replacing the `mocks` script. Configured per
project; nothing is built in:

```toml
[[pull]]
name  = "mockups"
path  = ".mockups"     # folder on the remote, relative to [remote] root
to    = ".mockups"     # local folder, relative to the project root
types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp", "pdf", "css", "js"]
open  = true           # open the folder afterwards (default false)
```

The in-repo mockups folder is renamed `.mockups/` (was `.mocks/`). It is
already ignored by the repo's checked-in `.gitignore`, so the Mac checkout
ignores it too; rly doesn't touch the repo's `.gitignore`.

Validation, before any transfer: `name` unique and non-empty; `path` and
`to` non-empty; **`types` required and non-empty** (a missing list is an
error, never "everything"); each type a bare extension (a leading `.` is
stripped; no `/` or glob characters).

`rly pull` takes no arguments and runs, for each entry in order:

```
rsync -a -z -m -e '<remote.ssh>' \
  --include='*/' --include='*.html' … --exclude='*' \
  '<target>:<root>/<path>/' '<project root>/<to>/'
```

- **Append-only**: no `--delete`. Removing or replacing a file on Linux
  never removes what the Mac already has.
- **Whitelist**: only the listed extensions cross; `-m` keeps folders that
  would be empty off the Mac.
- **What changed** is found by listing `<to>` (path, size, mtime) before
  and after rsync, not by parsing rsync output, so it doesn't depend on
  which rsync is installed. Reported as e.g.
  `mockups: 3 new, 1 updated (410K) ← nosaka:…/.mockups`.
- **`open = true`** runs `open <to>` on macOS (`xdg-open` elsewhere,
  skipped if neither exists) after the pull, as the script did.
- A missing remote folder is reported for that entry and the others still
  run; the exit status is non-zero if any entry failed.

Checked 2026-12-21: the Mac's `/usr/bin/rsync` is openrsync (protocol 29,
"rsync 2.6.9 compatible"), and `-a -m --include='*/' --include='*.png'
--exclude='*'` copies only the `.png` locally. Not yet run over ssh
against the GNU rsync on `nosaka`.

### Activity log ([cmd/activity.go](../cmd/activity.go))

`.rly/activity.log`, on whichever machine ran the command, appended with
one plain-text line per `push`, `push --file` and `pull`, successful or
not:

```
2026-12-21T23:50:01+08:00 push        ok       20261221-235001-bundle.tar.gz 1.2M → nosaka:…/.rly/inbox
2026-12-21T23:51:30+08:00 push        nothing  nothing new since 20261221-235001-bundle
2026-12-21T23:52:10+08:00 pull        ok       mockups: 3 new, 1 updated (410K) ← nosaka:…/.mockups
2026-12-21T23:55:40+08:00 push        failed   ssh: connect timed out (1 bundle pending)
2026-12-21T23:58:02+08:00 push --file ok       test-output.txt 12K → nosaka:…/.rly/inbox
```

Opened with `O_APPEND` and written in one `write` per line. A project-less
`push --file` has no `.rly/` and logs nothing. Failing to write the log is
a warning, never a failed transfer. Not rotated (see Deferred).

`init` writes `/activity.log` and `/inbox/` into the `.rly/.gitignore`
template. For projects created before this change, `rly init` on an
existing project appends any missing lines to `.rly/.gitignore` and leaves
`config` alone, instead of only refusing.

### Testing ([cmd/rly_test.go](../cmd/rly_test.go))

- **Remote:** a fake `ssh` script that runs the remote command locally with
  `HOME` set to a temp dir, so the remote side is a real directory.
- **HTTP:** `httptest` servers.
- **Discovery:** `t.Chdir` exercises project discovery.
- **Timestamps:** `nowFunc` gives distinct ones.
- **Size prompt:** `stdinIsTerminal`/`promptIn` drive it.
- **Pull:** rsync with `-e` pointing at the same fake ssh, so
  "remote" is a local temp dir; tests skip if `rsync` isn't installed.
  Covers the whitelist, append-only behaviour, the changed-file report,
  missing remote folders and `types` validation. `open` is swapped out
  like `nowFunc`.

## Why user-triggered transfers, not agent-triggered requests

The brainstorm started from an agent-facing service: the agent asks rly
for logs or sends mockups, and a policy on the Mac approves. But Linux
can't connect to the Mac, so the Mac can only learn about a request by
holding a connection open (a long-lived `ssh nosaka rly hub`, a long-poll,
or `ssh -R`), by polling every N seconds, or by the user starting it. The
user rejected the first two (a standing connection; constant wake-ups
with a worst-case wait of N), and serving mockups over HTTP from Linux
needs an open port or an `ssh -L` forward per viewing. The user is already
at the Mac at each moment that matters (looking at a mockup, finishing a
test run), so one command there costs little. The agent-facing interface,
if it comes back, would be a CLI the agent runs (like `git backlog`), not
MCP or REST.

## Why one `push`/`pull` pair, not `bundle` plus separate scripts

`push` (Mac → Linux) and `pull` (Linux → Mac) name the direction from the
side the user is on. `bundle` described the mechanism, and left `push` for
the single-file case. `push --file PATH` keeps single files under the
same verb with an explicit mode; `send FILE` was the alternative, at the
cost of a third verb.

## Why rsync for pull, but the ssh pipe for push

The pipe was chosen for push because macOS rsync lacks `--mkpath` and a
one-file push gains nothing from rsync. A folder pull is the opposite
case: rsync's "what's missing" comparison and include/exclude filters are
exactly the job, and the `mocks` script has used them on this Mac. Writing
our own (list remote files over ssh, then tar the missing ones) would
reimplement rsync for no gain.

## Why project-scoped pull, not a user-level config

A Mac-wide config (`~/.config/rly/config` with a pull root of
`~/mockups`) would have kept `mocks <repo>` working from any directory
with no checkouts. But mockups belong to their project, as its logs do, so
both live in the project's `.rly/config`, and pulls land in the
project's own `.mockups/`. The cost is a Mac checkout per project, and
running `rly pull` from inside it; from `~` it errors like every project
command. A `~/.rly/config` would also have quietly become the project for
every folder under home.

## Why a required types whitelist

The remote folder is written by the agent. A whitelist of extensions,
required rather than defaulted, means a stray script or file there never
reaches the Mac, and an entry without one fails loudly instead of pulling
everything.

## Why not mutagen or Syncthing

Mutagen (Mac-side daemon, ssh transport, delta and two-way sync) and
Syncthing (continuous mirror) both run all the time. Our assets are
append-only logs, already handled by offsets, and new numbered mockup
files that are never edited in place, so delta transfer and conflict
handling buy nothing. Mutagen also installs a helper binary on the remote,
and its upkeep is unclear since Docker bought it.

## Why TOML, not YAML or JSON

The file is hand-edited and checked in, so it needs comments (JSON has
none). Its structure is shallow: a few tables and a few arrays of tables.
TOML fits that without YAML's indentation and typing pitfalls.

## Why cobra, not stdlib `flag`

It is the user's standard for every Go CLI. It brings generated per-command
help, completion, and flags that can appear before or after positional
arguments. stdlib `flag` was the first cut and was replaced.

## Why bare `rly` prints help, not bundles

The bash prototype bundled when run without arguments. But bundling sends
data, possibly a DB snapshot, to another machine, which is the wrong thing
for a curious no-argument run to do. docker, kubectl, git and gh all print
help.

## Why per-project `.rly/`, not `~/.rly/config`

The first Go cut kept one config and staging dir in `$HOME`. But what to
collect (log dir, endpoints, snapshot command) belongs to the project and
should be checked in. The bash prototype's original sin was a silent
`$(pwd)/.debug` that scattered bundles across subdirectories. Walking up
to the nearest `.rly/` fixes that, as `.git` discovery does, without a
global file. Personal bits go in `config.local`.

## Why the inbox moves into the repo

Pushed bundles used to land in `~/.rly/inbox/<project dir name>`, outside
the repo. Logs are relative to the repo, and everything else on the agent
box (mockups, `.rly/`) already lives there, so `<repo>/.rly/inbox/` keeps
a project's assets in one place and needs no name mapping.

## Why a list of log sources, not one log dir

rly first read one directory (`[logs] dir` + `pattern`), defaulting to
`.rly/logs/`. That forced every project into one layout: all logs in one
folder, and implicitly inside rly's own working directory. That is awkward
for logs that aren't the project's (ollama, whisper.cpp) or that a tool
already writes somewhere conventional (`~/.ollama/logs/`,
`~/Library/Logs/<app>/`). A list of paths and globs covers both styles:
one glob for a project that tees everything into its own folder (nosaka
uses `logs/*.log`), or one entry per file where tools keep them. With no
default, `.rly/` holds only rly's own files.

## Why one ssh pipe, not rsync or native SFTP (push)

- **rsync**: the bash version used it, but macOS ships an old rsync (or
  openrsync) without `--mkpath`, and needing rsync on both ends buys
  nothing for one-file pushes.
- **Native Go SSH/SFTP**: this would have to reimplement `~/.ssh/config`
  parsing, agents, known_hosts and ProxyJump, and would drift from what
  `ssh` does.

Shelling out to `ssh` reuses all of the user's setup exactly. There is no
daemon on either side; `sshd` is already there.

## Why incremental bundles, not full snapshots each run

Full snapshots repeated about 9,800 of 10,000 log lines and the whole DB on
every run, and piled up identical archives on both machines. Logs are
append-only (tee never rewrites), so a byte offset is a complete record of
what has been sent. State is the HTTP and snapshot output, which only
needs sending when it changes. `--full` remains for an explicit standalone
snapshot.

## Why advance state on local write, not on successful push

If state only advanced after a push, a failed push would leave its data to
be bundled again next run, while the failed archive also sat in staging:
duplicate data. A pending queue keeps every byte in exactly one archive and
still guarantees delivery order.

## Why a confirm-before-send size limit, not tail lines or a silent trim

`tail_lines` existed because full-snapshot bundles carried an ever-growing
file. With incremental bundles it only dropped data, and with zero
duplication anything dropped is never sent. A silent per-log byte cap had
the same flaw. Checking uncompressed size before compressing is cheap and
early (the compressed size is only known at the end). Asking keeps the user
in control, refusing without a terminal keeps scripts safe, and declining
loses nothing.

## Open questions

- **rsync over ssh**: confirm openrsync (Mac) against GNU rsync
  (`nosaka`) with the filters, `-z` and `-e '<remote.ssh>'` on the first
  real pull. If it misbehaves, fall back to `brew install rsync`.
- **Paths with spaces** in a remote pull path: old-protocol rsync splits
  the remote argument on spaces; quote for the remote shell, or reject
  them.
- **Extension case**: should `png` also match `.PNG`?
- **CLI mockups** for `push` and `pull` output (`docs/mocks/cli/`), to
  build against.
- **Switch-over**: when `pull` ships, the `mocks` script retires, mockups
  move from `.mocks/` to `.mockups/` in each repo, and the CLAUDE.md
  mockup rule changes to match.

## Related, deferred separately

- **Agent-triggered requests** (`rly request …` with a file queue on
  Linux) and with them **policy, approvals and rate limiting** on the
  Mac. Deferred until the manual trigger hurts; see brainstorm.
- **Bundle retention**: a `rly prune --older-than 30d` for `staging/` and
  the inbox (never mockups). Not needed while bundles are incremental and
  small. Same for rotating `activity.log`.
- **`rly sync`**: a live, de-duplicated mirror (`<inbox>/live/`), appending
  log bytes and replacing state files over one ssh call per sync, with an
  optional `--watch`. Same state model, different output shape.
- **Serving mockups over HTTP** from Linux instead of pulling them.
- **Syncthing for a project's log folder**: continuous log mirroring as
  an alternative, outside rly.
