# 09. Trigger a restore

**Purpose.** Bring files back from a snapshot into a **new or empty
folder**. A restore never overwrites anything: the daemon refuses a target
that is not empty. Putting the restored files back over existing ones is
a separate step, and the human's.

**Where it runs.**

- **Server**: restores any set, from the server's own copy (`--from local`, the
  default) or from a **friend's copy** (`--from FRIEND`, read-only). A
  client's set is restored on the server by its label, for example
  `bwf restore "Alex's laptop" ...`.
  Docker: `docker exec bwf bwf ...`; package: `bwf ...`;
  archive: `bwf --data DIR ...`.
- **Client**: restores only from its home server, as the client's user.
  A client cannot read a friend's copy: `bwf restore --from FRIEND` on a
  client is refused with `this client restores only from its server`.

## Preconditions: check first (read-only)

Server:

```
bwf status --json
bwf set show SET --json
bwf snapshots SET --json
bwf snapshots SET --from FRIEND --json
bwf doctor --json
```

- `snapshots --json`: `from`, `snapshots[]` (`id`, `time`, `paths[]`,
  `tags_label`, and for a client's set `arrived_at`, `consistent`),
  `warnings[]`. The default is `local`. A **friend's copy** needs
  `partners[].connection: "connected"`; if the friend is not connected
  the read fails (`reading the copy on NAME: ...`).
  Read `warnings[]`: for example the newest snapshot this server copied is
  missing from the friend's copy.
- Choose the snapshot with the human (`latest` is the default). An older
  one: `--snapshot ID`.
- **The target** must be an absolute path, new or an empty directory, and
  **not inside bwf's data directory**.
  - Docker: use a folder under the container's `/restore`, which is the
    host folder mounted with `-v /srv/bwf-restore:/restore`. Choose a new
    name each time (`/restore/photos-2026-12-09`). Without that mount
    the files stay inside Docker, in a volume of the container.
  - Package: a folder the account `bwf` may write, outside `/home` and
    `/tmp` (for example `/srv/restore/...`, made by the human with
    `sudo install -d -o bwf -g bwf -m 0750 /srv/restore`).
  - Free disk space for the restored size: `doctor` `disk`.
- **Never restore into the original folders.** Restore into the new folder
  and let the human compare.

Client:

```
bwf status --json
bwf snapshots --json
bwf ls latest PATH --json
```

- `role` `"device"`, `link.state` `active`, `box.connection` `connected`,
  and the client is not waiting for confirmation. If the server is out of
  reach: `the server is not connected; try again when it is` (1).
- `ls SNAPSHOT [PATH] --json`: `path`, `entries[]` (`name`, `type`
  `file` or `dir`, `size`, `mtime`), `truncated`. One folder level at a
  time; `SNAPSHOT` may be `latest` or an ID.

## Steps: restore on a server

Ask the human: which set, which snapshot, from the server or from a friend,
which files (all, or `--include`), and where to put them.

```
bwf restore Photos --from FRIEND --snapshot latest --timeout 2h \
  --target /restore/photos-2026-12-09 --include /srv/photos/2024 --wait --json
```

- `--from local|FRIEND`: where to read. After a lost disk, or to check a
  friend's copy, use the friend.
- `--include PATH` (repeatable) restores only that path. Use the path as
  it is in the snapshot (`paths[]`, the original absolute path).
- `--wait` follows the job to its end. With no `--timeout DURATION` it has
  **no deadline**; at the deadline it exits with status **124** and the
  restore goes on. Without `--wait`, `restore` prints `Restore ID started
  from X (stop it with: bwf restore --cancel ID):` and a line per folder,
  `FOLDER  ->  DEST`, and `--json`
  prints the job. See the job later with `bwf restore status [ID] [--json]`
  (the last 20 jobs, newest first; bwfd forgets them when it restarts).
- The job (`RestoreJob`): `id`, `set_id`, `from`, `snapshot`, `target`,
  `folders[]` (`from`, `to`), `state` (`running`, `done`, `failed`),
  `started_at`, `ended_at`, `error`, `files`, `bytes`, `warnings[]`.
- Success text: the folder lines, then `Restored N files (SIZE) from
  FROM.` FROM (and X
  above) is in words: `this server`, `FRIEND`, or on a client `the
  server`; `--json` keeps the API's `from` (`local`, the friend's name, `box`).
- Stop a restore: `bwf restore --cancel JOB` (the files restored so far stay
  in the target). Only if the human asks.

Each backed-up folder lands in the target **under its own name**
(contracts §19.12.1): restoring the set of `/srv/photos` into
`/restore/photos-1` gives `/restore/photos-1/photos/...`. Two folders with
the same name each keep as much of their path as tells them apart:
`/home/alex/docs` and `/home/sam/docs` go to `TARGET/alex/docs` and
`TARGET/sam/docs`. `--to FOLDER=DEST` sends one
folder elsewhere (a new or empty folder; `FOLDER=` leaves it out), and
`--plan` prints where each would go without restoring. In Docker they
belong to user 65532 and the new folder can be opened only by that user;
the human takes them over with `sudo chown -R "$USER"
/srv/bwf-restore/photos-1`. A package restore is owned by the account
`bwf`.

## Steps: restore on a client

```
bwf restore --target ~/restored --include ~/Documents/report.odt --wait --timeout 2h --json
```

`--snapshot ID` for an older one (default latest); `--include PATH`
repeatable; the target is absolute, new or empty. Same job fields and
exit codes. (Give no `SET` on a client: with one, `bwf` sends a server command, which a
client refuses. `--from FRIEND` is refused too.)

## Verify

- `state: "done"`, `files` greater than 0, `bytes` plausible, `warnings`
  empty. `failed` has `error`.
- Count and list the target with the shell (`find DIR -type f | wc -l`,
  `ls`). Do **not** open or print the human's files unless they asked.
- The drill: a small `--include` of one file from a friend's copy proves
  that copy works.

## Moving files into place (human)

The folder you restored into is a **copy**. Copying it over the originals
overwrites live files. Say what would be replaced, show a dry-run listing
(`diff -rq`, `rsync -an`), and let the human decide. Never `rsync --delete`.

## Success criteria

- The job ended `done`, with the expected number of files.
- The human has the restored folder and knows where it is.

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `usage: bwf restore SET ... --target DIR ...` (exit 2) | no SET or no `--target` | add them |
| `target: must be an absolute path` (1) | relative path | absolute |
| `target: the directory is not empty; restore into a new or empty directory` (1) | used before | a new name; **never empty or delete it yourself** |
| `target: must not be inside bwf's data directory` (1) | forbidden | another folder |
| `target: exists and is not a directory` (1) | a file | another name |
| `from: ... (use "local" or a friend)` (1) | unknown friend | `partners[].name` |
| `reading the copy on NAME: ...` (1) | friend unreachable or the copy unreadable | `bwf diagnose --json`; try the local copy; report |
| `restic is not available: ...` (1) | restic | `doctor` |
| `the set is busy (a backup, retention or check is running); try again when it has ended` (1) | listing snapshots while busy | wait 30 s, retry a few times |
| `a restore is already running (ID); one at a time` (client, 1) | | wait or `--cancel` with the human's OK |
| `the restore failed: ...` (1) | failed job | show `error`; read-only errors: Docker needs the `/restore` mount; package: not under `/home` or `/tmp` |
| `this server has no household key: ...` (1) | key missing | not a restore task: lost-server recovery is human work |

If the server itself is lost, this is not an agent task: it needs the recovery
sheet (`docs/user-guide.md` section 8.1). Tell the human.

## Idempotent or not

Not repeatable into the same folder (it must be new or empty). Each
restore is a new job. Listing snapshots and `ls` are safe. A restore only
writes inside the target and never changes the backups.

## Human-in-the-loop

Which snapshot and files; the target folder (and making it with `sudo`);
`chown` of restored files; **moving restored files over existing ones**;
`--cancel`; the lost-server recovery with the sheet.
