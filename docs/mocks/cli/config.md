# `rly config` — CLI mockup

Prints every resolved setting with where it came from. Precedence, highest first:
flag > env > `.rly/config.local` > `.rly/config` > `~/.rly/global.config` > default.

Inside a project:

```
% rly config
# project root: /Users/me/work/src/github.com/nosaka4i/sentient
# read:         /Users/me/.rly/global.config
#               .rly/config
#               .rly/config.local

[remote]
target = "nosaka"                                   # ~/.rly/global.config
root   = "~/work/src/github.com/nosaka4i/sentient"  # .rly/config.local
ssh    = "ssh"                                      # default

max_bundle_bytes = "50M"                            # default
staging_dir      = ".rly/staging"                   # default

# pushes land in (on nosaka)
#   bundles  ~/work/src/github.com/nosaka4i/sentient/.rly/bundles/
#   files    ~/work/src/github.com/nosaka4i/sentient/.rly/files/
# pulls land in (here)
#   mockups  .rly/mocks/  <- nosaka:~/work/src/github.com/nosaka4i/sentient/.rly/mocks/

[[logs]]                                            # .rly/config
path = "~/Library/Logs/sentient/*.log"

[[snapshot]]                                        # .rly/config
name    = "db"
command = "sqlite3 data/app.db .dump"
output  = "app.sql"

[[pull]]                                            # .rly/config
name  = "mockups"
path  = ".rly/mocks"
to    = ".rly/mocks"
types = ["html", "png", "svg"]
open  = true
```

Flags and env show up as origins too:

```
% RLY_REMOTE=lin2 rly config --max-bundle-bytes 200M
…
target = "lin2"                                     # env RLY_REMOTE
max_bundle_bytes = "200M"                           # flag --max-bundle-bytes
```

Outside a project (global config and defaults only):

```
% cd ~/tmp && rly config
# no project here (no .rly/config above /Users/me/tmp)
# read:         /Users/me/.rly/global.config

[remote]
target = "nosaka"                                   # ~/.rly/global.config
ssh    = "ssh"                                      # default

# push --file lands in (on nosaka)
#   files    ~/.rly/files/
```

Nothing configured anywhere:

```
% cd ~/tmp && rly config
# no project here (no .rly/config above /Users/me/tmp)
# no global config (~/.rly/global.config); run: rly init --global

[remote]
# target not set: pass --remote, or run rly init --global
ssh    = "ssh"                                      # default
```

Origins are TOML comments, so the output stays valid TOML (copy-pasteable into a config).
