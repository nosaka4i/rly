# `rly push` — CLI mockup

Run inside the project checkout (on the Mac). Bundles land in `<root>/.rly/bundles/` on the
remote, `--file` pushes in `<root>/.rly/files/`; `--remote-path` overrides either for one run.

```
% rly push
rly: bundling
  + logs/server.log: +412 lines (bytes 10233–58120)
  + snapshot/app.db (from db)
  = http/health.json: unchanged
rly: wrote /Users/me/work/src/github.com/nosaka4i/nosaka/.rly/staging/20261224-235001-bundle.tar.gz
rly: pushed to nosaka:~/work/src/github.com/nosaka4i/nosaka/.rly/bundles/20261224-235001-bundle.tar.gz
```

Keep it locally for now (`--local`):

```
% rly push --local
rly: bundling
  + logs/server.log: +12 lines (bytes 58120–59002)
rly: wrote …/.rly/staging/20261224-235510-bundle.tar.gz
rly: not pushed (--local); 1 bundle(s) pending for the next push
```

One or more files as-is (`--file`):

```
% rly push --file test-output.txt --file run.log
rly: pushed to nosaka:~/work/src/github.com/nosaka4i/nosaka/.rly/files/20261224-235802-test-output.txt
rly: pushed to nosaka:~/work/src/github.com/nosaka4i/nosaka/.rly/files/20261224-235802-run.log
```

Outside any project: `target` from `~/.rly/global.config` (or `--remote`), lands in
`~/.rly/files/`:

```
~/tmp % rly push --file 6014d63a.jsonl
rly: pushed to nosaka:~/.rly/files/20261224-114825-6014d63a.jsonl

~/tmp % rly push --file 6014d63a.jsonl
rly: no remote: not in an rly project and no target in /Users/me/.rly/global.config
pass --remote <ssh target>, or run `rly init --global` and set target there
```

Remote path that can't be created (e.g. the local shell expanded an unquoted `~`):

```
% rly push --file x.jsonl --remote-path ~/.rly/files/sentient
mkdir: cannot create directory '/Users': Permission denied
rly: push to nosaka failed: /Users/me/.rly/files/sentient doesn't exist there and couldn't be created
use an explicit path on the remote side: --remote-path is used as-is there
(quote ~ as '~/…' so your local shell doesn't expand it)
```

The project's remote root doesn't exist on the remote (no silent `mkdir -p` of the whole tree):

```
% rly push
…
rly: push to nosaka failed: ~/work/src/github.com/nosaka4i/sentient doesn't exist there
set [remote] root in .rly/config.local to the project's path on nosaka
```

No root set (fresh clone, `config.local` missing):

```
% rly push
rly: .rly/config.local has no [remote] root; run rly init to create it
```

Mistakes:

```
% rly push test-output.txt
rly: rly push takes no arguments; to push a file use: rly push --file test-output.txt

% rly push --file test-output.txt --full
rly: --file can't be combined with --full: it pushes the given files as-is, without bundling
```

`.rly/activity.log`:

```
2026-12-24T23:50:01+08:00 push        ok       20261224-235001-bundle.tar.gz 1.2M → nosaka:~/…/nosaka/.rly/bundles/
2026-12-24T23:51:30+08:00 push        nothing  nothing new since 20261224-235001-bundle
2026-12-24T23:55:10+08:00 push        local    20261224-235510-bundle.tar.gz 3.1K kept locally (--local); 1 pending
2026-12-24T23:58:02+08:00 push --file ok       test-output.txt 12K → nosaka:~/…/nosaka/.rly/files/20261224-235802-test-output.txt
```
