# brainstorm

let's rethink rly and mocks entirely from first principles here.  this will be a re-write and quite possibly combine both
projects into one, the projects seem to do similar things.

the primary use case is to transfer a set of files from remote box to agent box or reversed.  in my use case, the agent
is running on linux, but the actual deployment happens on mac.  sftp, scp can certainly be directly used, but this
requires login and specific files need to be located and pushed to a certain location.  rly is supposed to move from
deployment server (mac) to linux, and the files (logs) can be configured in a config toml/yaml file, the remote location
seems to be in the repo folder and a .rly folder.

mocks works differently, it sends files, mockups created by agent box and puts this on deployment box, but the underlying
mechanism is the same, either scp or rsync.

rly is a command line tool that wraps the steps, mocks also, which means they need to be manually triggered, i'm thinking all
this can be automated with something like an mcp service that the agent talks to, the agent needs log files on the remote
machine, assuming this is all configured, requests such and such files, if ok'd by policy on rly service, rly sends file(s).

if user needs files, user prompts agent, agent then talks to rly to store those on the user's machine so long as the policy
is ok.

## current workflow (2026-12-21)

1. **Mockups, Linux → Mac.** The user asks the agent for a mockup of xyz. The agent writes it to
   `<repo>/.mocks/`. The user runs `mocks <repo>` on the Mac (rsync pull, opens Finder), looks at
   it and gives comments back in the session.
2. **Logs and DB, Mac → Linux.** The user runs the code on the Mac, then runs `rly bundle` there,
   which pushes the new log lines and a DB snapshot to the agent box. The user tells the agent to
   read the bundle.

In both, the user is the courier: a manual Mac-side command, plus telling the agent or switching
windows.

## target workflow (2026-12-21)

User asks for mockup(s) → agent writes them → agent calls rly through MCP → files sync to the
Mac → agent tells the user where to look (and the Mac can pop a notification).

Where the pieces sit (Linux can't reach the Mac, so this is forced):

* **Linux: `rly mcp`**, a stdio MCP server Claude Code starts. Thin: it only forwards requests.
* **Mac: the rly daemon** (launchd), which opens and holds the connection to Linux, e.g. a long-lived
  `ssh nosaka rly hub` whose stdin/stdout carries requests. No open ports, no tunnel config. It
  does the real work (rsync pull, gather + push bundle) and enforces policy, approval, rate limits
  and the audit log, because it's the side that owns the data.
* `rly hub` on Linux joins the two: the MCP server reaches it over a unix socket under `.rly/`.
* Mac offline or asleep → the MCP call fails right away with "Mac not connected", never hangs.

Reverse case: the user deploys on the Mac and runs tests, then tells the agent "done". The agent
asks rly for what it needs (logs, DB snapshot, …); the Mac daemon gathers and pushes it, and the
MCP call returns where it landed plus the manifest summary, so the agent reads it right away.

* The agent asks for **named sources from the project config** (`logs`, `db`, `health`), not
  arbitrary paths, so the config's collect list doubles as the policy for this direction.
* Still incremental: each request carries only what's new since the last one the agent got.

Open: the user doesn't like a constantly open ssh connection. Transfers are rsync/scp on demand
either way; the open question is only how the Mac learns the agent wants something, since Linux
can't reach it:

* **Held-open session** (`ssh nosaka rly hub`): instant. Not a port-forwarding tunnel; Linux can
  only send rly messages to the daemon, not get a shell on the Mac.
* **Polling:** the Mac runs a short `ssh nosaka rly poll` every N seconds, takes any queued
  requests, runs rsync/scp, disconnects. Nothing stays open; a request waits up to N seconds,
  and each poll pays an ssh handshake (~1s over the Mac → US link).
* **Manual**, as today.

Agent-side interface (decided 2026-12-21): **a plain CLI the agent runs, not MCP or REST**, the
same model as `git backlog`: the agent invokes it directly, allowlisted in `.claude/settings.json`.
`rly request mocks` / `rly request logs db --wait` writes a request file to a queue under `.rly/`
on Linux; the Mac's `rly poll` picks it up, does the transfer and writes a result file; `--wait`
blocks until the result arrives (or times out) and prints it, so the agent gets the answer in the
same call.

* Why not REST: needs a long-running service on Linux with a port and its own auth, and the agent
  would call it through curl anyway. Nothing gained over files plus a CLI.
* Why not MCP first: Claude Code drives CLIs well, and `rly *` can be allowlisted. MCP adds typed
  tools and works for agents without a shell, but it's the same operations. It can be a thin
  `rly mcp` wrapper later.

Goal: **no manual `rly` or `mocks` runs in the normal loop.** What remains for the user: one-time
setup (install the daemon under launchd, `rly init` per project), answering approval prompts
the policy asks for, and telling the agent "done" after a test run. The CLI stays for setup,
debugging and as a fallback when the daemon is down.

Queue = a plain folder on Linux, Maildir-style (write temp + rename into `new/`, move to `taken/`,
result file beside it). Only Linux-side rly touches it; the Mac runs `ssh nosaka rly poll` and
reads requests from stdout. So **one `rly` binary on both machines**, with different subcommands
used on each (Linux: `request`, `poll`, `status`; Mac: the poller, bundle, push). Today's
push-only design needed just a POSIX shell on the remote; this is the trade for agent-invoked
requests.

Alternatives to "rly on both + file queue + polling" (2026-12-21):

* **No rly on Linux:** the agent writes request files with plain shell; the Mac polls with
  `ssh nosaka 'ls …; cat …; mv …'`. Nothing to install, but the queue logic lives in shell strings
  and `--wait` becomes a hand-written loop.
* **No queue for mockups:** the Mac just runs the `mocks` rsync every N seconds (a no-op when
  nothing is new) and notifies when files arrive. Requests are then only needed for logs/DB, where
  the agent picks the moment.
* **Reverse tunnel + forced command:** the Mac holds `ssh -R`; the agent runs
  `ssh mac rly serve`, with `authorized_keys` on the Mac pinning that command. Instant and
  sshd-enforced, but a standing connection (the user dislikes this).
* **Pub/sub service** (ntfy, MQTT, Redis): the agent publishes and the Mac subscribes. Adds a
  daemon and a port, or a third-party host the Mac's network may block.
* **Syncthing:** continuous two-way mirror, no requests, no policy.

User rejects periodic polling too (wakes every N seconds even when idle; worst-case wait is N).
That leaves a hard limit: Linux can't reach the Mac, so the Mac must either hold a connection,
check periodically, or be triggered by hand. No fourth option without a third party the Mac
already stays connected to. Middle ground under discussion: **long-poll**, where the Mac runs
`ssh nosaka rly wait`, which blocks until a request arrives (instant pickup), handles it and
reconnects, with a reconnect every ~10 min while idle. It's an rly-only channel, not a port
forward, but it is a held connection.

User dislikes all of these. Reframes:

* **Drop agent-triggered requests; hook the user's own actions.** The user is always at the Mac at
  the moment that matters. Logs: run tests through `rly run -- <cmd>` (or the dev launcher), which
  bundles and pushes when the command exits, so the bundle is already on Linux by the time the user
  says "done". Mockups: the user is going to look anyway, so `mocks` (sync + open) *is* the look;
  one command, no waiting on a poll.
* **Question the constraint:** a mesh VPN (Tailscale, WireGuard) would let Linux reach the Mac
  directly, so the agent could just scp/rsync. Cost: a VPN daemon on both, and whether its
  coordination/relay servers are reachable from the Mac's network.

Idea: **serve mockups over HTTP from the Linux box instead of syncing them**; the agent replies
with a URL. Exposing a port is unwanted, so the only port-free way is an ssh forward
(`ssh -L 8080:localhost:8080 nosaka`, server bound to localhost), opened while looking. That's
still one Mac command per viewing session, like `mocks`, so the gain over rsync is small: always
the latest version, links between pages, maybe live reload. Lost: the Mac's append-only copy under
`~/mockups/`. Server would be an existing one (caddy, miniserve, `python3 -m http.server`).

Leaning (2026-12-21, still noodling): **keep the current manual workflow**; it works, and every
automated trigger costs a held connection, polling, or an open port. If anything changes, it's
small: fold `mocks` into rly (config instead of hardcoded host/paths), and maybe `rly run -- <cmd>`
to bundle on exit. The open questions below only matter if agent-triggered requests come back.

Decided (2026-12-21): **fold `mocks` into rly as a pull (Linux → Mac, started from the Mac)**: no
polling, no queue, no daemon. Same manual trigger as today, but configured instead of hardcoded.
rsync without `--delete` (append-only on the Mac), optionally opening Finder afterwards.
Pulls are scoped by file type: an `include` list per pull (default along the lines of `*.html`,
`*.png`, `*.jpg`, `*.jpeg`, `*.gif`, `*.svg`, `*.webp`, `*.pdf`, `*.css`, `*.js`), mapped to rsync
filters (`--include='*/' --include='*.png' … --exclude='*' --prune-empty-dirs`). Anything else in
the folder (scripts, stray files) never crosses.
Open: where the pull's config lives on the Mac, since some projects (rly, sentient) have no
checkout there, so there's no `.rly/config` to walk up to.

Possible split, keeping rly project-configured: **what to pull** (folder, file types) goes in the
project's checked-in `.rly/config`, which lives in the repo on Linux. **Where things are** (ssh
alias, where repos live on the remote, local destination such as `~/mockups/<project>`) is
personal and machine-level, in one small Mac-side file. `rly pull <project>` reads the project's
config over ssh (`ssh nosaka cat <repo>/.rly/config`), then rsyncs.

Alternative from the user: **the Mac's mockups folder is itself an rly project**, with
`~/mockups/.rly/config` holding the remote, where repos live on Linux, and the file types.
`rly pull <repo>` lands in `~/mockups/<repo>/`. That fits the existing walk-up discovery with no
new global-config concept; from outside the folder, `RLY_CONFIG` in the shell profile (or
`--config`) points at it. The folder is `~/mockups` (confirmed).

But today's `mocks <repo>` works from any directory with no setup, and that has to stay true.
`RLY_CONFIG` would hijack project discovery for every command (e.g. `rly bundle` in a Mac
checkout), and an alias is a workaround. Leaning: **`rly pull` reads a user-level config at a
fixed, standard location** (`~/.config/rly/config`, XDG), found from anywhere: remote, where repos
live on Linux, file types, and `pull_root = "~/mockups"`. `rly pull rly` → `~/mockups/rly/`. The
project `.rly/` model stays as it is for bundle/push.

Two scopes in one tool, like git's `.git/config` vs `~/.gitconfig`:

* **Global** (user-level, `~/.config/rly/config`, run from anywhere): `rly pull <repo>`, and
  `rly push FILE`, which already works without a project.
* **Project** (`.rly/`, found by walking up): `rly bundle`, because what to collect (log paths,
  endpoints, DB snapshot) differs per project.

For pull, the project is just an argument: `rly pull <repo>` maps to `<repos>/<repo>/.mocks/` on
Linux and `~/mockups/<repo>/` on the Mac, the per-project folders the user already keeps. Possible
extra: bare `rly pull` pulls every repo that has a `.mocks/` folder.

Rethink (user, 2026-12-21): **mockups belong to the project too**, e.g. sentient's mockups are
sentient's. So logs and mockups are both configured at the repo level (`.rly/config`), and
`rly pull` runs from inside the repo, like `rly bundle`. This keeps one scope (project) and drops
the global config. Consequences:

* The Mac needs a checkout (or at least a folder with `.rly/config`) of every project whose
  mockups the user wants. True for nosaka; maybe not for rly or sentient today.
* Natural landing spot becomes the Mac checkout's own `.mockups/` (gitignored), mirroring Linux,
  instead of `~/mockups/<repo>/`. Either works; `pull` target is configurable.
* The repo is then symmetric: `.mockups/` flows Linux → Mac, logs/DB flow Mac → Linux.

Decided (2026-12-21): **pull is project-scoped**, configured in `.rly/config` and run from inside
the repo. Outside any project (e.g. from `~`) it errors and says to run `rly init`, as every
project command does today; no global config, no silent fallback.

## open questions (revised 2026-12-21, after dropping agent-triggered requests)

1. ~~Pull landing spot~~ — decided: the Mac checkout's own `.mockups/` (gitignored, mirrors
   Linux), so each project pulled needs a checkout on the Mac. Replaces `~/mockups/<repo>/`.
   The in-repo folder is renamed **`.mockups/`** (was `.mocks/`) on both sides; switch over
   when `rly pull` replaces the `mocks` script (which still pulls `.mocks/`), and update the
   CLAUDE.md mockup rule then.
2. ~~Where the repo lives on Linux~~ — decided: default to the same path relative to `$HOME` as
   the local checkout (both machines use `$HOME/work/src/github.com/nosaka4i/<repo>`), so no
   config needed; override in `config.local` when layouts differ.
3. ~~Pull config shape~~ — decided: **generic `[[pull]]` entries, nothing hardcoded** (name,
   remote folder, file types, local folder), mirroring `[[logs]]`. No built-in default; mockups
   are just one configured entry, shown as a commented example in the `rly init` template.
   Each entry's `types` is a **required whitelist of file extensions**: only those files cross;
   a missing or empty list is a config error, never "everything".
4. ~~macOS rsync~~ — checked 2026-12-21: the Mac's `/usr/bin/rsync` is openrsync (protocol 29,
   "rsync 2.6.9 compatible"). `rsync -a -m --include='*/' --include='*.png' --exclude='*'`
   worked locally: only `x.png` copied, `y.sh` left out. Still to confirm over ssh against
   `nosaka` (GNU rsync there) during the first real pull.
5. ~~Open Finder after pull~~ — decided: per entry, `open = true` in `[[pull]]` (off by
   default). Uses `open` on macOS, `xdg-open` elsewhere, skipped if neither exists.
6. ~~Retention / expiry~~ — deferred: not important now; delete by hand. Later idea:
   `rly prune --older-than 30d` for staging and the inbox (never mockups).
7a. ~~rly's own log~~ — decided 2026-12-21: `.rly/activity.log`. Today rly only prints progress to stderr, plus a
   `MANIFEST.md` inside each bundle and `state.json`; nothing records what rly did over time.
   Proposal: `.rly/activity.log`, gitignored (added to `.rly/.gitignore`), one plain-text line
   per transfer: time, command, outcome, what moved (archive or file count, size), where it went.
   Name proposed as `activity.log` rather than `rly.log` so it isn't mistaken for an app log a
   `[[logs]]` glob should collect.
7. ~~Requirements list above~~ — central logging is covered by `.rly/activity.log`. Central
   approving, access policy and rate limiting are deferred until agent-triggered requests come
   back; with every transfer user-started, the `types` whitelist and the user's own ssh keys
   cover access.
8. ~~Refactor or rewrite~~ — decided: **enhance the current code**, not a rewrite. Rename
   `bundle` → `push` and `push FILE` → `push --file PATH`; add `pull` (`[[pull]]`, types
   whitelist, `open`), `.rly/activity.log`, and the same-path-under-`$HOME` remote default.
9. ~~Name~~ — decided: keep `rly`.
10. ~~Where pushed bundles land on Linux~~ — decided: **under the repo**, default
    `<same repo path under $HOME>/.rly/inbox/` (was `~/.rly/inbox/<project dir name>`);
    `/inbox/` added to `.rly/.gitignore`; `[remote] path` still overrides.

Decided (2026-12-21): **symmetric verbs: `rly push` (logs/state, Mac → Linux, today's
`rly bundle`) and `rly pull` (mockups, Linux → Mac)**. Today's single-file `rly push FILE`
becomes **`rly push --file PATH`** (repeatable): the mode is explicit, it skips all gathering, and
combining it with the bundle flags (`--full`, `--log`, …) is an error.

Dropped with agent-triggered requests: queue/project mapping, polling interval, approval model,
Mac daemon config, rate limits, audit log, arrival notifications.

## purpose (2026-12-21)

rly remotely syncs short-term assets that don't belong in a repo: log files, mockups, test output,
DB snapshots. Either direction, scoped to a project. Not source code (that's git), and not
long-term storage.

Both existing tools are started from the Mac (Linux can't reach it): rly pushes Mac → Linux, and
the `mocks <repo>` script (lives on the Mac only) pulls Linux → Mac with rsync of
`nosaka:work/src/github.com/nosaka4i/<repo>/.mocks/` into `~/mockups/<repo>/`. Same initiator,
same transport, opposite data direction.

The `mocks` script (Mac, `/bin/sh`):

```sh
rsync -avz "nosaka:work/src/github.com/nosaka4i/$1/.mocks/" "$HOME/mockups/$1/"
open "$HOME/mockups/$1"
```

No `--delete`, so the Mac copy is append-only (deleting on Linux never removes a mockup the user
has). rsync works out what's new itself, so no state file. Hardcoded: host alias, path layout
(`work/src/github.com/nosaka4i/<repo>`), source folder (`.mocks/`), destination
(`~/mockups/<repo>`). The `open` (Finder) step is a nice touch worth keeping as an option.

## requirements

* there probably needs to be some configuration to tell rly where to send things, which folder, use which account.
* this solution should rely on ssh secure keys to access ie ~/.ssh/config
* this should work at the project level, all things on the agent box stored within the respective repo in .rly, this can be configurable
* potentially this can be automated by exposing rly as a service, potentially local mcp service with json-rpc protocol
* central logging mechanism
* central approving mechanism
* policy to limit what can be accessed
* rate limiting so the agent cannot spam users

## prior art (researched 2026-12-21)

Constraint that filters everything: the agent box (Linux) can't reach the Mac (NAT/firewall), so
any connection has to be opened by the Mac.

* **SSH MCP servers** (hypnosis/ssh-mcp-server, tufantunc/ssh-mcp, netixc/ssh-mcp, ssh-mcp-rs,
  nikolanddtesla/ssh-mcp-server): run next to the agent and ssh *out* to a host. Tools for exec,
  upload/download, log tail/search; hypnosis has allow/deny path lists. Wrong direction on their
  own, but they work if the Mac opens a reverse tunnel (`autossh -R 2222:localhost:22 nosaka`).
  Their policy lives on the agent side (config the agent can edit), so it isn't a real boundary.
* **Policy gateways** (Microsoft Agent Governance Toolkit, mcp-gatehouse, Docker MCP access
  policies): proxies or in-server tiers that do policy, rate limits, human approval (fail closed)
  and an append-only JSONL audit log. Generic, not file-transfer-specific; agent-side.
* **Tunnels** (ngrok, Pinggy, Pomerium, MCP Context Forge reverse proxy, Anthropic MCP tunnels):
  expose a Mac-side MCP server. Public endpoints/third-party services; not needed when ssh -R works.
* **Sync tools** (Syncthing, mutagen): continuous mirroring; no on-demand request, policy or
  approval. Mutagen (Mac-side daemon, ssh, delta + two-way sync) was considered for the transport
  and dropped: our assets are append-only logs (offsets already cover them) and new versioned
  files (mockups are never edited in place), so its delta transfer and conflict handling buy
  nothing, at the cost of a daemon, a helper binary on the remote, and unclear upkeep since
  Docker bought it.
* **sshd alone**: on the Mac, `authorized_keys` `restrict,command=...` or `ForceCommand internal-sftp`
  + `ChrootDirectory` gives enforced, Mac-side path scoping with no code.

Gap nothing fills: Mac-side enforcement of policy + approval + rate limiting + audit, plus rly's
incremental logs and snapshots (no SSH MCP server does offsets/dedup or WAL-safe DB snapshots).

