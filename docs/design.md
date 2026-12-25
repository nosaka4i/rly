# Relaying dev logs, state and mockups between machines

**Status: built — see [main.go](../main.go) and [cmd/](../cmd): one file per subcommand ([root.go](../cmd/root.go), [push.go](../cmd/push.go), [pull.go](../cmd/pull.go), [init.go](../cmd/init.go), [config.go](../cmd/config.go), [version.go](../cmd/version.go)) plus [bundle.go](../cmd/bundle.go), [state.go](../cmd/state.go), [project.go](../cmd/project.go), [ssh.go](../cmd/ssh.go), [activity.go](../cmd/activity.go), [size.go](../cmd/size.go), [fileid_unix.go](../cmd/fileid_unix.go). v0.2.0 (2026-12-24): one layout under `.rly/` on both machines, the remote root written by `rly init`, `~/.rly/global.config`, `rly config` with origins; v0.2.1: staging is always `.rly/staging` (no `staging_dir`); v0.2.2: no `[remote] ssh` key; decided in [brainstorm.md](brainstorm.md). CLI mockups: [docs/mocks/cli/](mocks/cli/).**

## Context

The AI coding agent runs on a small Linux box in the US. The app it is
working on (nosaka: a node server, plus ollama and whisper.cpp, which need
far more than the box's ~2GB of RAM) runs and is tested on a Mac in China.
The agent can't reach the Mac (NAT, firewall), and Claude isn't offered
there, so the agent can't run on the Mac either. Until rly, the only way
the agent saw a test run was the user copy-pasting terminal output, and a
bash prototype (`tools/rly/rly.sh` in the nosaka monorepo; see
[requirements.md](requirements.md)) that bundled hardcoded nosaka logs.

The other direction had its own tool: the agent writes mockups (HTML,
images) into the repo, and a hardcoded `mocks <repo>` script rsynced them
to the Mac and opened the folder.

Both are started by hand on the Mac, over the same ssh access, and move
the same kind of thing. rly's purpose: **sync short-term assets that don't
belong in a repo (logs, DB snapshots, mockups, docs, test output) between
the machine running the code and the machine running the agent, scoped to
a project.** Where this conflicts with [requirements.md](requirements.md)
(e.g. its "not a file-sync tool" non-goal), the brainstorm decisions win.

It is for the **dev/test loop only**. For production use a real logging
stack: Grafana Loki, OpenSearch or ELK, fed by Vector, Fluent Bit or the
OpenTelemetry Collector.

Non-goals: live streaming, process supervision (starting and stopping the
app is the dev launcher's job), two-way or general-purpose sync (each
transfer goes one way, between rly's own folders, started by the user).

## The mechanism

### CLI ([main.go](../main.go), [cmd/root.go](../cmd/root.go))

Built with cobra. A fresh command tree per `run()` so tests can call it
repeatedly. Both directions are started from the Mac, because Linux can't
reach it.

| Command | |
|---|---|
| `rly` | prints help, never acts |
| `rly push` | gather what's new, archive, push Mac → Linux (`--full`, `--local`, `--yes`) |
| `rly push --file PATH` | push files as `<timestamp>-<name>`; repeatable; works outside any project |
| `rly pull` | rsync every `[[pull]]` folder, Linux → Mac |
| `rly init [DIR]` | create `.rly/` at DIR, else the git root, else cwd; in `~`, same as `--global` |
| `rly init --global` | create `~/.rly/global.config` (machine-wide defaults), from anywhere |
| `rly config` | print the resolved config with each value's origin |
| `rly version` | `0.2.2` |

`completion` exists but is hidden from help. `--file` combined with any
bundle flag (`--full`, `--local`, `--log`, `--max-bundle-bytes`, `--yes`)
is an error. To undo `rly init`, delete `.rly/` (and
`~/.rly/global.config`); there is no reset command, as there is no
`git deinit`.

### Layout: the same `.rly/` on both machines ([cmd/project.go](../cmd/project.go))

A project is **any folder with `.rly/config`**, git or not. Every project
has one `.rly/`, laid out the same on the Mac and on Linux, so a path means
the same thing on both sides:

```
.rly/config        TOML, checked in: what to collect and pull
.rly/config.local  personal settings: [remote] root (written by init), target
.rly/bundles/      push bundles land here                    (Linux)
.rly/files/        push --file files land here               (Linux)
.rly/<name>/       one folder per [[pull]], e.g. mocks/, docs/ (both: written
                   on Linux, copied to the Mac)
.rly/staging/      bundles being built, and kept             (Mac)
.rly/state.json    what has been sent                        (Mac)
.rly/activity.log  what rly did                              (where rly runs)
.rly/.gitignore    written by init: everything but config
```

`.rly/.gitignore` is an allowlist (`/*`, `!/.gitignore`, `!/config`), so
every folder above, including any pull name, stays out of git without rly
touching the repo's own `.gitignore`. Outside any project, `push --file`
lands in `~/.rly/files/` on the remote.

`findProject` walks up from cwd to the nearest `.rly/config`, like git
finds `.git`; `--config`/`RLY_CONFIG` overrides it. No project means an
error telling you to run `rly init`, never a guess. Only a `config` file
counts: a bare `.rly/` folder (like `~/.rly/` holding `global.config` and
`files/`) doesn't make a project.

`rly init` walks up to the nearest `.git` (folder or file) for the root,
else uses cwd; DIR skips the walk. It only fills gaps, never rewriting a
file: a missing `config` gets the commented template, a missing
`config.local` gets the guessed remote root, missing `.gitignore` lines are
appended, and a `config.local` without a root is reported with the line to
add. When the root is `~` it writes the global config instead.

### Config layers ([cmd/project.go](../cmd/project.go))

Precedence: **flag > env > `.rly/config.local` > `.rly/config` >
`~/.rly/global.config` > default**. The files are overlaid as raw TOML maps
(`mergeMaps`): tables merge key by key, scalars and arrays replace. Each
file is also decoded on its own (`readLayer`) so an **unknown key is an
error naming the file and key** (`.rly/config: unknown key pull.path`),
which catches typos and keys that moved.

| Key | Where | Default |
|---|---|---|
| `[remote] target` | any layer | none: push only bundles locally, pull errors |
| `[remote] root` | project only (config.local) | none: written by `rly init` |
| `max_bundle_bytes` | any layer | `50M` (`ByteSize`, [cmd/size.go](../cmd/size.go)) |
| `[[log]] path/name/skip` | project only | none |
| `[[http]] name/url/timeout` | project only | none |
| `[[snapshot]] name/command/output/dir/timeout` | project only | none |
| `[[pull]] name/types/open` | project only | none |

List keys are singular (one block, one entry, like Cargo's `[[bin]]`);
folders are plural. Relative paths in config resolve from the project
root; paths given as flags or env resolve from cwd, as typed.

**`~/.rly/global.config`** holds only machine-wide settings (`target`,
`max_bundle_bytes`); anything else there is refused, so a stray
`[[pull]]` can't run in every project. It is optional, and exists only
after `rly init --global` or `rly init` in `~`; without it nothing
changes. It lets committed project configs leave out the user-specific
`target`, and it is the only config a `push --file` outside any project
reads. Outside a project with no target anywhere, rly fails with a hint to
pass `--remote` or run `rly init --global`; `--remote` is never saved.

Log sources are where the logs already are; rly imposes no layout:

```toml
[[log]]
path = "logs/*.log"                  # project-relative glob (nosaka tees here)

[[log]]
path = "~/.ollama/logs/server.log"   # a file where a tool keeps it
name = "ollama.log"                  # name inside the bundle
```

`name` is only allowed on a non-glob `path`. Two sources resolving to the
same bundle name is an error before anything is gathered. `--log PATH`
(repeatable) or `RLY_LOGS` (comma-separated) replaces the configured
sources for one run.

### Remote root ([cmd/project.go](../cmd/project.go), [cmd/ssh.go](../cmd/ssh.go))

`[remote] root` is the project's root on the remote (`~/` is the remote's
home; a relative path is relative to it). `rly init` writes it into
`config.local`, guessed as the same path under home as here
(`~/work/src/github.com/nosaka4i/sentient`), and prints it so the user can
correct it. It is **never guessed at push or pull time**: a missing root is
an error that says to run `rly init`.

Pushes go to fixed folders under it (`pushDest`): bundles to
`<root>/.rly/bundles/`, files to `<root>/.rly/files/`. `--remote-path` (or
`RLY_REMOTE_PATH`) sends one run somewhere else, used as-is on the remote;
there is no config key for it.

### Bundle pipeline ([cmd/bundle.go](../cmd/bundle.go))

`buildBundle` stages into a temp dir under `staging/`, then:

1. **Logs**: each file matched by a `[[log]]` source (minus that source's
   `skip`) is copied into `logs/<name>` from its saved offset to its last
   `\n`. A source matching nothing is noted under "Skipped". A partial
   trailing line waits for the next bundle. The whole file goes when there
   is no saved offset (first bundle), when the file shrank or its inode
   changed ([cmd/fileid_unix.go](../cmd/fileid_unix.go)), and with
   `--full`. There are no line caps.
2. **HTTP**: GET each target. The body is saved (even on non-2xx) and kept
   only if its sha256 differs from the last bundle.
3. **Snapshots**: `sh -c` the command from the project root, with `{out}`
   replaced by the shell-quoted output path (and `$RLY_OUT`). For example
   `sqlite3 app.db ".backup {out}"`, which is WAL-safe where `cp` isn't.
   The output is kept only if its hash changed.
4. Nothing new means no bundle ("nothing new since …").
5. **Size check**: before compressing, sum the staged bytes. If the total
   is over `max_bundle_bytes` and this isn't `--full`, call `confirmSize`:
   `--yes` proceeds; a terminal gets `continue? [y/N]`; no terminal means
   an error. Declining bundles nothing and saves no state.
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
{ test -d ROOT || exit 97; } && { mkdir -p DIR || exit 98; } &&
  cat > DIR/.NAME.part && mv -f DIR/.NAME.part DIR/NAME
```

- **The root must already exist** (`test -d`): only `.rly/bundles` or
  `.rly/files` below it are created, so a wrong root fails ("`~/…/sentient`
  doesn't exist there; set `[remote] root` in `.rly/config.local`") instead
  of `mkdir -p` growing a stray tree. A `--remote-path` run has no root
  check.
- **Exit codes 97/98** tell rly's own failures apart from ssh's. A
  `--remote-path` that can't be created adds: "use an explicit path on the
  remote side: `--remote-path` is used as-is there (quote `~` as `'~/…'` so
  your local shell doesn't expand it)". rly never rewrites the path: it
  can't know whether the shell expanded a `~`.
- The remote needs only a POSIX shell. A leading `~` is expanded remotely
  as `"$HOME"`, and everything else is single-quoted. Authentication is the
  user's own ssh setup (config aliases, keys, agent, ProxyJump); rly
  handles no credentials and has no ssh setting: ports and keys go in
  `~/.ssh/config`. The test-only `RLY_SSH` env var swaps the command for
  a fake ssh.

### Pull ([cmd/pull.go](../cmd/pull.go))

The Linux → Mac direction. A `[[pull]]` entry's **name is its folder on
both sides**: `<root>/.rly/<name>/` on the remote is copied to
`.rly/<name>/` here. There is no `path` or `to`.

```toml
[[pull]]
name  = "mocks"
types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp"]
open  = true           # open the folder when something new arrives

[[pull]]
name  = "docs"
types = ["pdf", "md", "txt"]
```

Validation, before any transfer: `name` unique, non-empty, a plain folder
name (no `/`, `.`, `..` or glob characters), and not one of the reserved
`bundles`, `files`, `staging`; **`types` required and non-empty** (a
missing list is an error, never "everything"); each type a bare extension
(a leading `.` is stripped; no `/` or glob characters).

`rly pull` takes no arguments. One ssh call first checks that the root
exists and which pull folders exist under it (`remotePullFolders`); a
folder that doesn't exist yet reports "nothing yet" and isn't a failure.
Then, for each existing folder in order:

```
rsync -a -z -m -e ssh \
  --include='*/' --include='*.html' … --exclude='*' \
  '<target>:<root>/.rly/<name>/' '<project>/.rly/<name>/'
```

- **Append-only**: no `--delete`. Removing or replacing a file on Linux
  never removes what the Mac already has.
- **Whitelist**: only the listed extensions cross; `-m` keeps folders that
  would be empty off the Mac.
- **What changed** is found by listing the local folder (path, size,
  mtime) before and after rsync, not by parsing rsync output, so it doesn't
  depend on which rsync is installed: `mocks: 3 new, 1 updated (410K) ←
  nosaka:…/.rly/mocks/`.
- **`open = true`** runs `open` on macOS (`xdg-open` elsewhere, skipped if
  neither exists), only when something new arrived.
- A failing entry is reported and the others still run; the exit status is
  non-zero if any entry failed.

Checked 2026-12-21: the Mac's `/usr/bin/rsync` is openrsync (protocol 29,
"rsync 2.6.9 compatible"), and `-a -m --include='*/' --include='*.png'
--exclude='*'` copies only the `.png` locally. Confirmed over ssh against
the GNU rsync 3.2.8 on `nosaka` on 2026-12-22 with a real `rly pull`.

### `rly config` ([cmd/config.go](../cmd/config.go))

Prints every resolved setting with its origin as a trailing TOML comment
(`# ~/.rly/global.config`, `# .rly/config.local`, `# env RLY_REMOTE`,
`# flag --max-bundle-bytes`, `# default`), like `git config --show-origin`. A list
is tagged with the file whose list won. It also shows where pushes land
and where each pull comes from. Top-level keys come before `[remote]`, so
the output stays valid TOML. Outside a project it shows the global layer
and defaults. See [mocks/cli/config.md](mocks/cli/config.md).

### Activity log ([cmd/activity.go](../cmd/activity.go))

`.rly/activity.log`, on whichever machine ran the command, appended with
one plain-text line per `push`, `push --file` and `pull`, successful or
not:

```
2026-12-24T23:50:01+08:00 push        ok       20261224-235001-bundle.tar.gz 1.2M → nosaka:~/…/.rly/bundles/
2026-12-24T23:51:30+08:00 push        nothing  nothing new since 20261224-235001-bundle
2026-12-24T23:52:10+08:00 pull        ok       mocks: 3 new, 1 updated (410K) ← nosaka:…/.rly/mocks/
2026-12-24T23:55:40+08:00 push        failed   ssh: connect timed out (1 bundle pending)
2026-12-24T23:58:02+08:00 push --file ok       test-output.txt 12K → nosaka:~/…/.rly/files/…
```

Opened with `O_APPEND` and written in one `write` per line. A
`push --file` outside any project has no `.rly/` and logs nothing. Failing
to write the log is a warning, never a failed transfer. Not rotated (see
Deferred).

### Testing ([cmd/rly_test.go](../cmd/rly_test.go))

- **Remote:** a fake `ssh` script, named by the test-only `RLY_SSH` env var
  (there is no ssh config key; options belong in `~/.ssh/config`), runs the
  remote command locally with `HOME` set to a temp dir, so the remote side
  is a real directory.
- **HOME:** every test points `HOME` at an empty temp dir, so a real
  `~/.rly/global.config` never leaks in.
- **HTTP:** `httptest` servers.
- **Discovery:** `t.Chdir` exercises project discovery.
- **Timestamps:** `nowFunc` gives distinct ones.
- **Size prompt:** `stdinIsTerminal`/`promptIn` drive it.
- **Pull:** rsync with `-e` pointing at the same fake ssh; tests skip if
  `rsync` isn't installed. Covers the whitelist, append-only behaviour, the
  changed-file report, folders not on the remote yet, an rsync failure
  (unreadable folder), a missing root, and validation. `open` is swapped
  out like `nowFunc`.
- **Templates:** the config and global templates' commented examples,
  uncommented, must decode with no unknown keys.
- **`rly config`:** origins per layer, env and flag, and that the output
  parses as a valid config.

## Why one layout under `.rly/`, not top-level folders or an inbox

Pushes first landed in one `~/.rly/inbox/<project>/` on Linux, then in
`<repo>/.rly/inbox/`. Sorting by kind (bundles, files, each pull) makes
the folder say what is in it, and an agent knows where to look and where
to write. Putting the folders under `.rly/` rather than at the repo's top
level (`.bundles/`, `.files/`, `.mocks/`) keeps generic names from
clashing with a project's own folders, and lets the committed
`.rly/.gitignore` cover them all. Rejected too: editing the repo's
`.gitignore` (rly doesn't own it; `cargo init` and `dvc add` do this) and
self-ignoring folders with a `*` `.gitignore` inside (pytest, mypy and
ruff caches, `venv`, `uv`): unnecessary once `.rly/.gitignore` covers
them. The same layout on both machines suits a sync tool: a path means the
same thing everywhere.

## Why the pull name is the folder, not `path` and `to`

With free `path`/`to`, every project invented its own layout and the
config was confusing (which side is `path`?). Fixing the folder to
`.rly/<name>/` is prescriptive in the same way as bundles and files, needs
no layout decisions, and still allows any number of pulls (`mocks`,
`docs`, `reports`). `[[pull]]` stays a list with `name` rather than
`[pull.<name>]` tables, for consistency with `[[log]]`, `[[http]]` and
`[[snapshot]]`.

## Why the remote root is written by init, not guessed at push time

The same-path-under-home guess suits machines that keep repos in the same
place, but not everyone does, and a wrong guess used to fail silently:
`mkdir -p` created a stray tree. Writing the guess into `config.local` at
init makes it visible and editable, keeps the shared config free of
per-machine paths, and the existence check turns any remaining mistake
into a clear error.

## Why `~/.rly/global.config`, not `~/.config/rly/config` or `~/.rly/config`

`~/.rly/config` would make all of `$HOME` a project for the tree walk.
`~/.config/rly/` would be a second place to look; `~/.rly/` already holds
rly's machine-level files (`files/` on the remote). Restricting it to
machine-wide keys keeps project behaviour in the project, and it is a base
layer like `~/.gitconfig`: the nearest config that sets a value wins.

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

## Why one `push`/`pull` pair

`push` (Mac → Linux) and `pull` (Linux → Mac) name the direction from the
side the user is on. `push --file PATH` keeps single files under the same
verb with an explicit mode; `send FILE` was the alternative, at the cost
of a third verb. `--local` keeps a bundle locally (pending for the next
push).

## Why rsync for pull, but the ssh pipe for push

The pipe was chosen for push because macOS rsync lacks `--mkpath` and a
one-file push gains nothing from rsync. A folder pull is the opposite
case: rsync's "what's missing" comparison and include/exclude filters are
exactly the job. Writing our own (list remote files over ssh, then tar the
missing ones) would reimplement rsync for no gain.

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
arguments.

## Why bare `rly` prints help, not bundles

Bundling sends data, possibly a DB snapshot, to another machine, which is
the wrong thing for a curious no-argument run to do. docker, kubectl, git
and gh all print help.

## Why per-project `.rly/`, found by walking up

What to collect (logs, endpoints, snapshot commands, pulls) belongs to the
project and should be checked in. The bash prototype's original sin was a
silent `$(pwd)/.debug` that scattered bundles across subdirectories.
Walking up to the nearest `.rly/config` fixes that, as `.git` discovery
does. Personal bits go in `config.local`, machine-wide ones in
`~/.rly/global.config`.

## Why a list of log sources, not one log dir

One directory (`[logs] dir` + `pattern`) forced every project into one
layout, which is awkward for logs that aren't the project's (ollama,
whisper.cpp) or that a tool already writes somewhere conventional
(`~/.ollama/logs/`, `~/Library/Logs/<app>/`). A list of paths and globs
covers both styles: one glob for a project that tees everything into its
own folder (nosaka uses `logs/*.log`), or one entry per file where tools
keep them.

## Why one ssh pipe, not rsync or native SFTP (push)

- **rsync**: macOS ships an old rsync (or openrsync) without `--mkpath`,
  and needing rsync on both ends buys nothing for one-file pushes.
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

With incremental bundles, a line cap only drops data, and with zero
duplication anything dropped is never sent. A silent per-log byte cap has
the same flaw. Checking uncompressed size before compressing is cheap and
early (the compressed size is only known at the end). Asking keeps the user
in control, refusing without a terminal keeps scripts safe, and declining
loses nothing.

## Open questions

- **Paths with spaces** in a remote root: old-protocol rsync splits the
  remote argument on spaces; quote for the remote shell, or reject them.
- **Extension case**: should `png` also match `.PNG`?
- **Login shells**: the remote scripts are POSIX sh; a remote user whose
  login shell is fish would break them.

## Related, deferred separately

- **Agent-triggered requests** (`rly request …` with a file queue on
  Linux) and with them **policy, approvals and rate limiting** on the
  Mac. Deferred until the manual trigger hurts; see brainstorm.
- **Retention**: a `rly prune --older-than 30d` for `staging/`,
  `bundles/` and `files/` (never pulled folders). Same for rotating
  `activity.log`.
- **`rly config --global target X`**-style setters: editing a short TOML
  file by hand is easy, and a setter would drop the template's comments.
- **`rly sync`**: a live, de-duplicated mirror, appending log bytes and
  replacing state files over one ssh call per sync, with an optional
  `--watch`. Same state model, different output shape.
- **Serving mockups over HTTP** from Linux instead of pulling them.
