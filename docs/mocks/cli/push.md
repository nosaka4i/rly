# `rly push` — CLI mockup

Replaces `rly bundle`. Run inside the project checkout (on the Mac).

```
% rly push
rly: bundling
  + logs/server.log: +412 lines (bytes 10233–58120)
  + snapshot/app.db (from db)
  = http/health.json: unchanged
rly: wrote /Users/me/work/src/github.com/nosaka4i/nosaka/.rly/staging/20261221-235001-bundle.tar.gz
rly: pushed to nosaka:work/src/github.com/nosaka4i/nosaka/.rly/inbox/20261221-235001-bundle.tar.gz
```

Keep it locally for now (`--local`, was `--no-push`):

```
% rly push --local
rly: bundling
  + logs/server.log: +12 lines (bytes 58120–59002)
rly: wrote …/.rly/staging/20261221-235510-bundle.tar.gz
rly: not pushed (--local); 1 bundle(s) pending for the next push
```

One or more files as-is (`--file`, was `rly push FILE`):

```
% rly push --file test-output.txt --file run.log
rly: pushed to nosaka:work/src/github.com/nosaka4i/nosaka/.rly/inbox/20261221-235802-test-output.txt
rly: pushed to nosaka:work/src/github.com/nosaka4i/nosaka/.rly/inbox/20261221-235802-run.log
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
2026-12-21T23:50:01+08:00 push        ok       20261221-235001-bundle.tar.gz 1.2M → nosaka:work/…/nosaka/.rly/inbox/
2026-12-21T23:51:30+08:00 push        nothing  nothing new since 20261221-235001-bundle
2026-12-21T23:55:10+08:00 push        local    20261221-235510-bundle.tar.gz 3.1K kept locally (--local); 1 pending
2026-12-21T23:58:02+08:00 push --file ok       test-output.txt 12K → nosaka:work/…/nosaka/.rly/inbox/20261221-235802-test-output.txt
```
