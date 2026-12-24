# `rly init` — CLI mockup

Where `.rly/` goes: the enclosing git repo's root (walks up to the nearest `.git`), else the
current folder, or the `DIR` argument. If that folder is `~`, init writes the global config
instead (same as `--global`).

New project (from anywhere inside the repo):

```
% cd ~/work/src/github.com/nosaka4i/sentient/tools
% rly init
rly: created /Users/me/work/src/github.com/nosaka4i/sentient/.rly/
       config         project settings; edit it, then check it in
       config.local   remote root = "~/work/src/github.com/nosaka4i/sentient" (guessed: same
                      path under home on the remote; edit it if it differs there)
       .gitignore     keeps everything in .rly/ but config out of git
```

Pushes land in `.rly/bundles/` and `.rly/files/` on the remote, and pulls in `.rly/<name>/`
(e.g. `.rly/mocks/`). The committed `.rly/.gitignore` is an allowlist (`/*`, `!/.gitignore`,
`!/config`), so it covers all of them, and any pull name, without init touching the repo's own
`.gitignore`.

Not a git repo: same, in the current folder (`.gitignore` lines are harmless without git):

```
% cd ~/tmp/scratch
% rly init
rly: created /Users/me/tmp/scratch/.rly/
       …
```

Existing project (re-run after an upgrade) only fills gaps, never rewrites a file:

```
% rly init
rly: /Users/me/work/src/github.com/nosaka4i/sentient/.rly/config exists
rly: added to .rly/.gitignore: /* !/.gitignore !/config

% rly init
rly: /Users/me/work/src/github.com/nosaka4i/sentient/.rly/config exists; nothing to add, edit it directly
```

`config.local` exists but has no root (init doesn't edit it, only says what's missing):

```
rly: .rly/config.local has no [remote] root; add:
       [remote]
       root = "~/work/src/github.com/nosaka4i/sentient"
```

Global config:

```
% rly init --global
rly: created /Users/me/.rly/global.config
       set target = "<ssh alias>"; projects without their own target use it,
       and so does push --file outside any project

% cd ~ && rly init
rly: in ~: created /Users/me/.rly/global.config (same as rly init --global)
       …

% rly init --global
rly: /Users/me/.rly/global.config exists; edit it directly
```

`~/.rly/global.config` template:

```toml
# rly global configuration: machine-wide defaults for every project on this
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
```

`max_bundle_bytes` comes before `[remote]`: in TOML, anything after a table header belongs
to that table.
