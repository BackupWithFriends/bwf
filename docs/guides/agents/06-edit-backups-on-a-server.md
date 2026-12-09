# 06. Edit backups on a server

**Purpose.** Create, inspect and change **backup sets** on a server: what is
backed up, to which friends, when, and how long it is kept.

**Where it runs.** On the server.

- Docker: `docker exec bwf bwf ...`
- Package: `bwf ...`
- Archive: `bwf --data DIR ...`

A client's backup set (it has `source: "device"` in `set list --json`; the
JSON keeps that value)
cannot have its folders, excludes, schedule or label changed here: they are
chosen on the client (task 07). The server may change its friends, pause it and
its retention.

## Preconditions: check first (read-only)

```
bwf status --json
bwf set list --json
bwf set show REF --json
bwf doctor --json
```

- `role` is `"box"`; `restic.available` true.
- `set list --json` gives `sets[]`: `id`, `label`, `sources[]`,
  `excludes[]`, `all_friends`, `destinations[]` (`partner_id`, `partner`,
  `mirror`), `schedule` (`interval_s`, `at`, `jitter_s`), `retention`
  (`keep_daily`, `keep_weekly`, `keep_monthly`, `keep_yearly`), `paused`,
  `local_repo`, `run`, `fetch_needed`, `warnings[]`, `source`. `REF` is a
  label, an ID or an ID prefix; use the ID when a label has spaces or is
  ambiguous.
- Friends: `status --json` `partners[]` (`name`, `status: "active"`,
  `connection`). `--to` takes a friend's `name` as `bwf status` shows it.
- **Sources must exist on the server.** In Docker the paths are inside the
  container: only folders mounted with `-v` exist. Adding a mount means
  recreating the container: human only. Check the folder is readable by
  the server's user (user guide 2.2, 3.6).
- A set that needs its copy brought home (`fetch_needed: true`) must be
  fetched first (`bwf set fetch SET --from FRIEND --wait`) before it is
  resumed.

Ask the human: the label, the folders, the friends (or home only), how
often and when, and what to leave out. **A set that goes to no friend is
lost with the server**: say so.

## Create a set

```
bwf set create --label Photos --source /srv/photos --exclude '*.tmp' \
  --to FRIEND --every 1d --at 02:30 --jitter 30m \
  --keep-daily 7 --keep-weekly 4 --keep-monthly 12 --keep-yearly 3 --json
```

- `--label` (required, 1 to 64 characters; your friends never see it) and at
  least one `--source` (required, repeatable). Give **absolute** paths: a
  relative one is made absolute from the current directory of the `bwf`
  process, which in Docker is inside the container.
- **Friends: always one of** `--to FRIEND` (repeatable), `--all-friends`
  (every friend, present and future) or `--home-only`. With none, and no
  terminal, the set is home only (one line on standard error says so), even
  with exactly one friend: the one-friend default is only for a person at a
  terminal.
- Schedule: `--every` (`1h` to `12h`: 1, 2, 3, 4, 6, 8 or 12 hours; or `1d`
  to `7d`), `--at HH:MM` (local time of the server; Docker uses `TZ`),
  `--jitter` (0 to 1h). Default: once a day.
- Retention: `--keep standard` (7, 4, 12, 3: the default) or `--keep lean`
  (7, 4, 3, 0), and `--keep-daily N` and the other three for single
  numbers (they win over `--keep`).
- `--preset photos|documents|home|docker` instead of (or with) `--source`:
  bwfd fills the folders of that kind that exist on this server and their
  exclusions (`--source`/`--exclude` add to them) and prints `NAME: FOLDERS
  (leaving out PATTERNS).` (not with `--json`). With nothing found it exits
  1: `no photos folder was found on this computer; choose the folders with
  --source FOLDER`. Show the human the folders before you create the set:
  `GET /v1/presets` on the local API lists them without changing anything.
  At a terminal, `set create` also prints `Folders: about SIZE in N
  files.`; scripts get nothing extra.
- `--paused` creates it stopped.
- `--json` prints the new `Set` (with `id`). The first set also creates the
  **household key**. Then `recovery status --json` has `initialized: true`
  and `confirmed: false`: tell the human to show and confirm the recovery
  sheet themselves (task 01 step 4). Never run `recovery show` yourself.

Sources are refused when they do not exist, cannot be read, are a symbolic
link (give the real path, the error says it), are bwf's own data directory,
or are listed twice.

Creating a set does not start a backup. Task 08 does.

## Change a set

```
bwf set edit Photos --source /srv/photos --source /srv/docs --json
```

`set edit REF` takes the flags of `create`, and only the flags you give
change:

| Flag | Effect |
|---|---|
| `--label NEW` | rename (unique) |
| `--source P` (repeat) | **replaces** the whole list |
| `--exclude PAT` (repeat) | **replaces** the list; `--no-excludes` empties it |
| `--to FRIEND` (repeat) | **replaces** the friends |
| `--all-friends` / `--all-friends=false` | every friend / not |
| `--home-only` | no friend |
| `--every`, `--at`, `--jitter` | schedule |
| `--keep-daily/weekly/monthly/yearly N` | retention |
| `--keep standard\|lean` | the four numbers at once |
| `--preset NAME` | **replaces** the folders and excludes with the preset's (plus `--source`/`--exclude` given) |
| `--pause` / `--resume` | stop or restart scheduled runs |

You cannot combine `--home-only` with `--to` or `--all-friends`, `--to` with
`--all-friends`, `--exclude` with `--no-excludes`, `--pause` with `--resume`.
No flag at all: `set edit: nothing to change` (exit 2).

Output (not `--json`): `Backup set "Photos" changed:` and lines `field  old
-> new`, or `nothing changed`. With `--json` it prints the new `Set`.
**Always read the set back** (`set show REF --json`) and compare with what
the human asked for.

What a change does:

- **Adding a friend** starts copying the set there (within their quota).
- **Removing a friend** stops copying to that friend. Their existing copy
  **stays** there and counts against the quota
  (`partners[].my_data.repositories[].orphan` in `status --json`). Deleting it is a human
  action (`set purge`, below).
- **Changing sources** or excludes does not delete old snapshots.
- **Lowering `--keep-*`** makes the next retention run remove older
  snapshots (friends hold deleted files for the hold period first).
  Human decision.
- A set that is `fetch_needed` cannot be resumed (`bring the copy home
  first: bwf set fetch NAME --from FRIEND`).

### Not for an agent alone

- `bwf set delete REF`: stops backing the set up; no data is deleted. Ask the
  human first. With `--purge-friends`, the copies on friends are **deleted**
  (after their hold). Human only.
- `bwf set purge SET_ID [--from FRIEND]...`: deletes an old set's copies on
  friends. Human only. (`--cancel` stops one; `set purges --json` lists.)
- `hold FRIEND approve`, `--override-freeze`: delete held data now. Human.

## Success criteria

- `set show REF --json` has the fields you meant to change.
- `warnings[]` has no `source_missing`, `restic_unavailable`,
  `check_failed`. `doctor` has no `fail`.
- For a new friend: after a run (task 08), `destinations[].mirror.state` is
  `idle` with a `last_complete_at`.

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `set create needs --label` / `needs at least one --source` (exit 2) | missing flags | add them (or `--preset`) |
| `--preset: use one of photos, documents, home, docker` (2) | unknown preset | one of those |
| `--keep: use standard or lean ...` (2) | unknown keep preset | `standard`, `lean` or the numbers |
| `set edit: nothing to change` (2) | no flags | give one |
| `--every: use for example 6h, 24h, 1d or 7d` (2) | bad duration | use a listed value |
| `schedule: interval must be 1, 2, 3, 4, 6, 8, 12 or 24 hours, or 2 to 7 whole days` (1) | bad interval | fix |
| `schedule: jitter must be whole seconds from 0 to 1 hour` (1) | | fix |
| `sources: /x does not exist on this server` / `cannot be read` / `is a symbolic link ... Give the real path: P` / `is bwf's data directory` (1) | path problems | the real path; in Docker a mounted one |
| `label: another backup set is already called "X"` (1) | name taken | another label |
| `this server already has N backup sets, the most it allows` (1) | limit | report |
| `destinations: ...` (1) | unknown friend or listed twice | check `partners[].name` |
| `set on the client: its folders and schedule are chosen there` (1) | client set | task 07 on the client |
| `rename the client instead: bwf client rename` (1) | label of a client set | `client rename` |
| `"X" matches more than one backup set: ...; use the ID` (1) | ambiguous | use the ID |
| `bring the copy home first: bwf set fetch NAME --from FRIEND` (1) | adopted set | human decides |

## Idempotent or not

`set edit` with the values the set already has: safe (`nothing changed`,
exit 0). `set create` is **not** repeatable (a second one fails on the
label, or makes a different set). `set list`, `set show`, `status`: safe.

## Human-in-the-loop

Label, folders, friends, schedule, retention (especially lowering it);
mounting folders; the recovery sheet after the first set; `set delete`,
`set purge`, `--purge-friends`, any held-data deletion.
