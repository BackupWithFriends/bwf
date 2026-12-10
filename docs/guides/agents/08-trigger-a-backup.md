# 08. Trigger a backup

**Purpose.** Start a backup now, and check that it finished and (on a server)
that the friends hold the copy. Safe to do on request: a backup only adds
data.

**Where it runs.**

- **Server**: `bwf set run REF` for a set of the server. Docker: `docker exec
  bwf bwf ...`; package: `bwf ...`; archive: `bwf --data DIR ...`.
- **Client**: `bwf backup now`, as the client's user. A client's set
  **cannot be started from the server**: `this set is backed up by NAME; start
  a backup on that client`.

## Preconditions: check first (read-only)

Server:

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

Client:

```
bwf status --json
bwf backup --json
bwf doctor --json
```

- `role` `"device"`; `link.state` `active`; `sources[]` is not empty
  (task 07); `link.awaiting_confirm` is not true (a reattached client runs
  nothing until the server owner confirms: `backup now --wait` then exits 1
  at once with `waiting for SERVER to confirm this computer`).
- `box.connection`: `connected`. If not, the run waits for the server
  (`run.state: "waiting"`) and starts by itself when the server is back.
- Note `run.last_success_at` (may be absent).

## Steps: server

```
bwf set run Photos --json
```

Prints the `Set` at once with `run.state` `running` or `waiting` (it waits
for another backup of this server to end).

```
timeout 7200 bwf set run Photos --wait --timeout 2h --json
```

`--wait` follows the run (polls every 0.5 s) and exits 1 with `the backup of
"Photos" failed: ...` if it failed; exit 0 and, with `--json`, the final
`Set` otherwise (read `run.warning`). `--timeout DURATION` ends the wait with
exit status **124**; the backup goes on. Without `--wait`, poll:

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

- For each `destinations[]`: `mirror.state` is `idle`,
  `mirror.files_behind` is 0, and `mirror.newest_snapshot_mirrored` is
  the id of your new snapshot (the newest in `bwf snapshots SET --json`).
  Do not rely on `mirror.last_complete_at` being later than
  `run.last_success_at`: a round that listed the repository just before
  the snapshot was written can end after it, complete, without it.
- Other states: `waiting` (friend not connected, or not backed up yet),
  `error` (see `mirror.last_error`, retried with back-off), `quota_full`,
  `set_limit`, `unsupported`, `damaged`. Do not retry in a loop; report.

Text form: `bwf status` prints `SET (ID): idle, last success ..., N
snapshots`, a `progress:` line while running, and `copy on FRIEND: idle,
complete TIME`.

## Steps: client

```
bwf backup now --wait --timeout 2h --json
```

`backup now` starts a run and, with `--wait`, follows it (it polls the
history every 2 s). With no `--timeout` there is **no deadline**: give
`--timeout DURATION`; at the deadline it exits with status **124** and the
backup goes on. On a client that is not connected to its server, or that waits
for the server owner's confirmation, `--wait` says so at once (`not connected
to a server yet`, `not connected to SERVER yet`, `waiting for SERVER to
confirm this computer`) and exits 1 without starting a run. Without `--wait` it returns at once: `Backup started.`, or `The backup
waits for the server; it starts as soon as the server is connected.`; with
`--json` it prints `run` (`state`, ...). Then poll `bwf backup --json`
every 10 s: `run.state` `running` then `idle`, `run.last_success_at` later
than the one you noted.

With `--wait --json` it prints the finished run (`started_at`, `ended_at`,
`kind`, `result`, `snapshot`, `files_new`, `files_changed`,
`bytes_added`, `error`, `warning`). Exit 0 with `result` `ok`, or `warning`
(a partial backup: read `warning`). Exit 1 with `the backup failed: ...` or
`cancelled`. Text form: `Backup ok: snapshot ID, N new files, SIZE added.`
In a terminal it prints a progress line about every 10 s.

Then the server's view: `bwf backup --json` `box_view` (`snapshots`,
`size_bytes`, `copies[]` with `friend` and `state`). The server copies the
client's set to its friends later.

## Success criteria

- Server: `run.state: "idle"`, new `run.last_success_at`, no `run.last_error`;
  each chosen friend's `mirror.state: "idle"`, `files_behind: 0` and
  `newest_snapshot_mirrored` equal to the new snapshot's id.
- Client: `result` `ok` (or an explained `warning`), a new `snapshot`;
  `run.state: "idle"`.

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `a backup of "X" is already running or waiting to run` (server, 1) | already going | follow it |
| `this set is backed up by NAME; start a backup on that client` (server, 1) | client set | run it on the client |
| `restic is not available: ...` (1) | restic missing or too old | `doctor`; the human fixes it |
| `bring the copy home first: bwf set fetch X --from FRIEND` (1) | adopted set | human decides; `set fetch` |
| `a backup is already running` (client, 1) | already going | follow it |
| `this computer is not connected with a server yet` (client, 1) | no server | task 05 |
| `the backup failed: ...` (client, 1) | the run failed | show `error`; `bwf doctor`; do not loop |
| `bwfd is stopping` (1) | restart under way | wait, retry once |
| `sources: ... does not exist` in `last_error` or `source_missing` | folder missing or the mount is gone | report the path |
| `box_view.store_full` / `device_store_full`, `...has no more space for this computer` | the client's storage limit on the server is used up | the server owner raises it: `bwf client edit NAME --quota SIZE` (human) |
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
