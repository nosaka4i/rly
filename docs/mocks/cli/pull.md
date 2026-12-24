# `rly pull` — CLI mockup

Run from anywhere inside the project checkout (on the Mac). Pulls every `[[pull]]` entry; an
entry's `name` is its folder on both sides: `<root>/.rly/<name>/` on the remote →
`.rly/<name>/` here.

```toml
[[pull]]
name  = "mocks"
types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp"]
open  = true

[[pull]]
name  = "docs"
types = ["pdf", "md", "txt"]
```

```
~/work/src/github.com/nosaka4i/sentient % rly pull
rly: pulled mocks: 3 new, 1 updated (410K) ← nosaka:~/work/src/github.com/nosaka4i/sentient/.rly/mocks/
rly: pulled docs: nothing new ← nosaka:~/work/src/github.com/nosaka4i/sentient/.rly/docs/
```

(Finder opens `.rly/mocks/` when the entry has `open = true` and something new arrived.)

The remote folder doesn't exist yet (nothing has been written there): not a failure.

```
% rly pull
rly: pulled mocks: nothing new ← nosaka:~/…/sentient/.rly/mocks/
rly: pulled docs: nothing yet (no .rly/docs/ on nosaka)
```

One entry failing (rsync's own error lines appear above it), the others still run:

```
% rly pull
rsync: connection unexpectedly closed (0 bytes received so far) [Receiver]
rly: pull docs: rsync from nosaka:~/…/sentient/.rly/docs/ failed: exit status 12
rly: pulled mocks: nothing new ← nosaka:~/…/sentient/.rly/mocks/
rly: 1 of 2 pull(s) failed
```

Config mistakes:

```
% rly pull
rly: .rly/config: [[pull]] "files" uses a reserved name (bundles, files and staging are rly's own folders)

% rly pull
rly: .rly/config: unknown key pull.path
```

Unknown keys are an error in every config file (catches typos like `typs`); today they're
silently ignored.

No entries configured:

```
% rly pull
rly: nothing to pull: no [[pull]] entries in /Users/me/work/src/github.com/nosaka4i/sentient/.rly/config
add one, e.g.

  [[pull]]
  name  = "mocks"
  types = ["html", "png", "jpg", "jpeg", "gif", "svg", "webp"]
```

Outside a project (pull is per project; the global config has no pulls):

```
~/tmp % rly pull
rly: not in an rly project: no .rly/config in /Users/me/tmp or any parent directory
run `rly init` in your project directory first
```

`.rly/activity.log` gets one line per entry:

```
2026-12-24T23:52:10+08:00 pull        ok       mocks: 3 new, 1 updated (410K) ← nosaka:~/…/sentient/.rly/mocks/
2026-12-24T23:52:11+08:00 pull        failed   docs: rsync from nosaka:~/…/docs/ failed: exit status 12
```
