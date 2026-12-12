# 07. Edit backups on a client

**Purpose.** Choose which folders a client backs up to its home server, what
it leaves out, and when. Folders and schedule are set **only on the
client**; the server cannot choose which files a client sends. A new client
backs up **nothing** until folders are chosen.

**Where it runs.** On the client, as the user whose files they are.

- Linux package, Windows, macOS: `bwf ...` (`bwf.exe` on Windows)
- Archive: `bwf --data DIR ...`

## Preconditions: check first (read-only)

```
bwf status --json
bwf backup --json
bwf doctor --json
```

- `status --json`: `role` is `"device"`; `device.link.state` is `active`
  (task 05 first if it is not).
- `backup --json` is the client's `DeviceSelf`:
  - `sources[]`, `excludes[]`
  - `schedule` (`interval_s`, `at` as `HH:MM`, `jitter_s`)
  - `paused`
  - `link` (`state`, `box_name`, `awaiting_confirm`)
  - `box` (`name`, `connection`, `last_error`)
  - `run` (`state`: `idle`, `waiting`, `running`, `paused`, `unavailable`;
    `next_run_at`, `last_run_at`, `last_success_at`, `last_error`,
    `warning`, `missing_sources[]`, `progress`)
  - `box_view` (`snapshots`, `size_bytes`, `copies[]`)
  - `restic`, `warnings[]`
- Without `--json`, `bwf backup` also prints the **suggested folders** when
  none are chosen yet.
- `link.awaiting_confirm: true`: the server owner must confirm this client
  first (task 04). Folder changes still save; no backup runs until then.

Ask the human which folders to back up. Suggestions per system (what
`bwf backup edit --suggested` uses): Windows Documents, Desktop and
Pictures (found through Windows, so OneDrive moves are right); macOS
`~/Documents`, `~/Desktop`, `~/Pictures`; Linux the home folder without
caches and the trash. Caches and the trash are left out on every system.

## Steps

Show what is suggested (read-only, no change):

```
bwf backup
```

**Accept the suggestion** (only when the human said yes to those folders):

```
bwf backup edit --suggested
```

Careful: when the client has **no folders yet**, this saves them **and starts
a backup at once** (the command is taken as the confirmation). Output:
`Backing up: FOLDERS (leaving out caches and the trash).` then `Backup
started.` or `The backup waits for the server; it starts as soon as the server
is connected.` `--suggested` cannot be combined with `--source`,
`--exclude` or `--no-excludes`. With `--json` it prints the `DeviceSelf`.

The web page's folder list (Browse the folders…, and the Photos,
Documents and Home folder buttons) has no command of its own on a client;
the local API's read-only `GET /v1/presets`, `GET /v1/browse?path=P` and
`GET /v1/sizes?path=P` give the same lists and sizes to a program.

**Choose folders yourself:**

```
bwf backup edit --source ~/Documents --source ~/Pictures --exclude '*.tmp' --json
```

| Flag | Effect |
|---|---|
| `--source P` (repeat) | **replaces** the folder list (relative paths are made absolute from the current directory) |
| `--exclude PAT` (repeat) | **replaces** the exclude patterns (restic patterns) |
| `--no-excludes` | empties the exclude list (not with `--exclude`) |
| `--every D` | how often: `1h` to `12h`, or `1d` to `7d` |
| `--window HH:MM-HH:MM` | start each backup between these times (local time, at most 12 hours, may pass midnight) |
| `--at HH:MM` and `--jitter D` | the window's start and its length (0 to 12 h). **Not together with `--window`** |
| `--pause` / `--resume` | stop or restart **scheduled** runs (`backup now` still works) |
| `--json` | print the new state |

Default schedule: once a day, starting within an hour of a random time
between 10:00 and 15:59. A client that was off during its window backs up
once when it is on again. A backup that cannot reach the server waits for it.
Only the flags you give change; saving does not start a backup (except
`--suggested` on a client with no folders).

Read it back, always:

```
bwf backup --json
```

Check `sources`, `excludes`, `schedule`, `paused`, and that `run.state` is
not `unavailable` and `run.missing_sources` is empty (a listed folder that
does not exist is skipped with a warning). On macOS, the first backup of
Desktop, Documents and Pictures makes the system ask the human to allow
each (Desktop, Documents, the Photos library), and the run stays
`running` until they answer; a system install's `bwfd` needs Full Disk
Access instead (`bwf doctor` names the fix). Only the human can click
that.

Other views: `bwf backup history --json` (last 50 runs: `kind`, `result`,
`snapshot`, `files_new`, `bytes_added`, `error`, `warning`),
`bwf snapshots --json`, `bwf ls SNAPSHOT [PATH] --json`.

## Success criteria

- `backup --json` shows the folders and schedule the human asked for.
- `paused` is false (unless the human wanted it paused).
- `run.missing_sources` is empty; `warnings[]` has no new problem.
- For the first set of folders: a run follows (task 08) and
  `run.last_success_at` appears.

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `use either --suggested or --source` (and `--no-excludes`, `--exclude`) (exit 2) | conflicting flags | one of them |
| `give --window, or --at and --jitter, not both` (2) | conflicting | one form |
| `--window: use HH:MM-HH:MM, for example 18:00-22:00` (2) | bad window | fix |
| `--window: the window is longer than 12 hours` (2) | window over 12 hours | shorten it |
| `--every: use for example 6h, 24h, 1d or 7d` (2) | bad value | fix |
| `--jitter: use for example 30m, 1h or 0` (2) | bad value | fix |
| `give --pause or --resume, not both` (2) | | one |
| `There is no folder to suggest on this computer; choose them with --source FOLDER` (1) | nothing to suggest | ask the human |
| `schedule: interval must be 1, 2, 3, 4, 6, 8, 12 or 24 hours, or 2 to 7 whole days` (1) | | fix |
| `schedule: the backup window must be from 0 to 12 hours` (1) | | shorten it |
| `Connect this computer to a server first: bwf connect CODE (ask your server for a connection code)` (printed) | not connected | task 05 |
| `This is a server. Run this on the client.` (wrong role) | this is a server | task 06 instead |

## Idempotent or not

`backup edit` with the values the client already has is safe. Reading
(`backup`, `status`, `backup history`) is safe. `--suggested` on a client
with no folders starts a backup each time it is the first save, so run it once.

## Human-in-the-loop

Which folders (and what to leave out); accepting the suggestion; the
schedule; OS permission prompts (macOS: local network on the first
connection, Desktop, Documents and Photos on the first backup, Full Disk
Access for a system install); pausing. Never add a folder with
secrets the human did not name (for example `~/.ssh`): back up what they
chose.
