# 08. Trigger a backup

**Purpose.** Start a backup now, and check that it finished and (on a box)
that the friends hold the copy. Safe to do on request: a backup only adds
data.

**Where it runs.**

- **Box**: `bwf set run REF` for a set of the box. Docker: `docker exec
  bwf bwf ...`; package: `bwf ...`; archive: `bwf --data DIR ...`.
- **Laptop**: `bwf backup now`, as the laptop's user. A laptop's set
  **cannot be started from the box**: `this set is backed up by NAME; start
  a backup on that device`.

## Preconditions: check first (read-only)

Box:

```
bwf status --json
bwf set show REF --json
bwf doctor --json
```

- `role` `"box"`; `restic.available` true.
- The set exists, is not `fetch_needed`, `source` is not `"device"`.
- `run.state` is `idle` (or `paused`: a manual run still works). If it is
  `running` or `waiting`, a backup is already on its way: do not start
  another, just follow it.
- `run.last_success_at` now: note it (it may be absent). Note
  `run.snapshots` too.
- Friends: `destinations[].partner` and `partners[].connection`. A friend
  that is not `connected` gets its copy later: `destinations[].mirror.state`
  `waiting`.

Laptop:

```
bwf status --json
bwf backup --json
bwf doctor --json
```

- `role` `"device"`; `link.state` `active`; `sources[]` is not empty
  (task 07); `link.awaiting_confirm` is not true (a reattached laptop runs
  nothing until the box owner confirms: `backup now --wait` would never end).
- `box.connection`: `connected`. If not, the run waits for the box
  (`run.state: "waiting"`) and starts by itself when the box is back.
- Note `run.last_success_at` (may be absent).

## Steps: box

```
bwf set run Photos --json
```

Prints the `Set` at once with `run.state` `running` or `waiting` (it waits
for another backup of this box to end). There is **no `--wait`**: poll.

```
bwf set show Photos --json
```

every 10 seconds (a first backup of a large folder can take hours: agree
a deadline with the human; the daemon continues if you stop). Fields:

- `run.state`: `running` (with `run.operation`, `run.progress`:
  `files_done`, `files_total`, `bytes_done`, `bytes_total`,
  `seconds_left`), then `idle`.
- Done when `run.state` is `idle`, **and** `run.last_success_at` is later
  than the one you noted, **and** `run.last_error` is absent.
- `run.warning` / `warnings[]` code `backup_partial` or `source_missing`:
  the backup ran but skipped files. Report them.
- `run.snapshots` went up by one (retention may remove old ones).

Then the copies on friends (they follow the backup, often minutes later):

- For each `destinations[]`: `mirror.state` goes `copying` then `idle`;
  `mirror.last_complete_at` is later than your backup's
  `run.last_success_at`; `mirror.files_behind` is 0.
- Other states: `waiting` (friend not connected, or not backed up yet),
  `error` (see `mirror.last_error`, retried with back-off), `quota_full`,
  `set_limit`, `unsupported`, `damaged`. Do not retry in a loop; report.

Text form: `bwf status` prints `SET (ID): idle, last success ..., N
snapshots`, a `progress:` line while running, and `copy on FRIEND: idle,
complete TIME`.

## Steps: laptop

```
timeout 7200 bwf backup now --wait --json
```

`backup now` starts a run and, with `--wait`, follows it **with no
deadline** (it polls the history every 2 s): always put a `timeout` around
it. Without `--wait` it returns at once: `Backup started.`, or `The backup
waits for the box; it starts as soon as the box is connected.`; with
`--json` it prints `run` (`state`, ...). Then poll `bwf backup --json`
every 10 s: `run.state` `running` then `idle`, `run.last_success_at` later
than the one you noted.

With `--wait --json` it prints the finished run (`started_at`, `ended_at`,
`kind`, `result`, `snapshot`, `files_new`, `files_changed`,
`bytes_added`, `error`, `warning`). Exit 0 with `result` `ok`, or `warning`
(a partial backup: read `warning`). Exit 1 with `the backup failed: ...` or
`cancelled`. Text form: `Backup ok: snapshot ID, N new files, SIZE added.`
In a terminal it prints a progress line about every 10 s.

Then the box's view: `bwf backup --json` `box_view` (`snapshots`,
`size_bytes`, `copies[]` with `friend` and `state`). The box copies the
laptop's set to its friends later.

## Success criteria

- Box: `run.state: "idle"`, new `run.last_success_at`, no `run.last_error`;
  each chosen friend's `mirror.state: "idle"` with a fresh
  `last_complete_at`.
- Laptop: `result` `ok` (or an explained `warning`), a new `snapshot`;
  `run.state: "idle"`.

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `a backup of "X" is already running or waiting to run` (box, 1) | already going | follow it |
| `this set is backed up by NAME; start a backup on that device` (box, 1) | device set | run it on the laptop |
| `restic is not available: ...` (1) | restic missing or too old | `doctor`; the human fixes it |
| `bring the copy home first: bwf set fetch X --from FRIEND` (1) | adopted set | human decides; `set fetch` |
| `a backup is already running` (laptop, 1) | already going | follow it |
| `this device is not enrolled with a box yet` (laptop, 1) | no box | task 05 |
| `the backup failed: ...` (laptop, 1) | the run failed | show `error`; `bwf doctor`; do not loop |
| `bwfd is stopping` (1) | restart under way | wait, retry once |
| `sources: ... does not exist` in `last_error` or `source_missing` | folder missing or the mount is gone | report the path |
| `box_view.store_full` / `device_store_full`, `...has no more space for this laptop` | the laptop's storage limit on the box is used up | the box owner raises it: `bwf device edit NAME --quota SIZE` (human) |
| `mirror.state: quota_full` | the friend's quota for you is full | ask the human to talk to the friend |

Run `bwf doctor --json` after a failure and quote `checks[]` with `status`
`fail` or `warn`, and their `fix`. A backup that fails once is retried by the
schedule; do not start many.

## Idempotent or not

Safe to repeat, but only one runs at a time (a second `set run` while one is
running fails with the "already running" conflict). Each success adds a
snapshot and costs time and bandwidth; do not run it in a loop. A
backup never deletes data except by the set's retention rule.

## Human-in-the-loop

None for the run itself. Stop and ask if: the folder is new and the human
did not choose it; an OS permission prompt appears (macOS); the friend's
quota is full; `last_error` says the files cannot be read (a permission
change is theirs); a deadline passes with no progress.
