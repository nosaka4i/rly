# `rly pull` — CLI mockup

Run from anywhere inside the project checkout (on the Mac). Pulls every `[[pull]]` entry.

```
~/work/src/github.com/nosaka4i/sentient % rly pull
rly: pulled mockups: 3 new, 1 updated (410K) ← nosaka:work/src/github.com/nosaka4i/sentient/.mockups/
```

(Finder opens `.mockups/` when the entry has `open = true`.)

Nothing new:

```
% rly pull
rly: pulled mockups: nothing new ← nosaka:work/src/github.com/nosaka4i/sentient/.mockups/
```

One entry failing (rsync's own error lines appear above it), the others still run:

```
% rly pull
rsync: change_dir "/home/ubuntu/work/src/github.com/nosaka4i/sentient/nope" failed: No such file or directory (2)
rly: pull testout: rsync from nosaka:work/src/github.com/nosaka4i/sentient/nope/ failed: exit status 23
rly: pulled mockups: nothing new ← nosaka:work/src/github.com/nosaka4i/sentient/.mockups/
rly: 1 of 2 pull(s) failed
```

No entries configured:

```
% rly pull
rly: nothing to pull: no [[pull]] entries in /Users/me/work/src/github.com/nosaka4i/sentient/.rly/config
add one, e.g.

  [[pull]]
  name = "mockups"
  path = ".mockups"
  to = ".mockups"
  types = ["html", "png"]
```

Outside a project:

```
~ % rly pull
rly: not in an rly project: no .rly/config in /Users/me or any parent directory
run `rly init` in your project directory first
```

`.rly/activity.log` gets one line per entry:

```
2026-12-21T23:52:10+08:00 pull        ok       mockups: 3 new, 1 updated (410K) ← nosaka:work/src/github.com/nosaka4i/sentient/.mockups/
2026-12-21T23:52:11+08:00 pull        failed   testout: rsync from nosaka:…/nope/ failed: exit status 23
```
