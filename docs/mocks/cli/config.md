# `rly config` — CLI mockup

Prints every resolved setting with where it came from. Precedence, highest first:
flag > env > `.rly/config.local` > `.rly/config` > `~/.rly/global.config` > default.
Origins are TOML comments, so the output stays valid TOML (top-level keys come before
`[remote]`, since anything after a table header belongs to that table).

Inside a project:

```
% rly config
# project root: /Users/me/work/src/github.com/nosaka4i/sentient
# read:         /Users/me/.rly/global.config
#               .rly/config
#               .rly/config.local

max_bundle_bytes = "50M"                            # default
staging_dir = ".rly/staging"                        # default

[remote]
target = "nosaka"                                   # ~/.rly/global.config
root = "~/work/src/github.com/nosaka4i/sentient"    # .rly/config.local
ssh = "ssh"                                         # default

# pushes land in (on nosaka)
#   bundles  ~/work/src/github.com/nosaka4i/sentient/.rly/bundles/
#   files    ~/work/src/github.com/nosaka4i/sentient/.rly/files/
# pulls land in (here)
#   mocks    .rly/mocks/  <- nosaka:~/work/src/github.com/nosaka4i/sentient/.rly/mocks/

[[log]]                                             # .rly/config
path = "~/Library/Logs/sentient/*.log"

[[snapshot]]                                        # .rly/config
name = "db"
command = "sqlite3 data/app.db .dump"
output = "app.sql"

[[pull]]                                            # .rly/config
name = "mocks"
types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp"]
open = true
```

Flags and env show up as origins too:

```
% RLY_REMOTE=lin2 rly config --max-bundle-bytes 200M
…
max_bundle_bytes = "200M"                           # flag --max-bundle-bytes
…
target = "lin2"                                     # env RLY_REMOTE
```

Outside a project (global config and defaults only):

```
% cd ~/tmp && rly config
# no project here (no .rly/config above /Users/me/tmp)
# read:         /Users/me/.rly/global.config

max_bundle_bytes = "50M"                            # default

[remote]
target = "nosaka"                                   # ~/.rly/global.config
ssh = "ssh"                                         # default

# pushes land in (on nosaka)
#   files    ~/.rly/files/
```

Nothing configured anywhere:

```
% cd ~/tmp && rly config
# no project here (no .rly/config above /Users/me/tmp)
# no global config (~/.rly/global.config); run: rly init --global

max_bundle_bytes = "50M"                            # default

[remote]
# target not set: pass --remote, or run rly init --global
ssh = "ssh"                                         # default
```
