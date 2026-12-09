# 6. Change backups on a server

Your clients back up to your server; your server keeps a copy at a
friend's server.

On a server, backups are organised in **backup sets**. A backup set is
"these folders, to these friends, on this schedule, kept this long". Each
client has a set too, named after the client. This guide makes a new set
and changes one.

## What you need first

- Your server is set up ([1. Set up a server](01-set-up-a-server.md)).
- The folders you want to back up, **as the server sees them**. In Docker
  that means a folder you gave with `-v` when you started the container
  (adding one means starting the container again with one more `-v`).
  With a package, a folder the account `bwf` may read.
- Your friends, if you want copies on their servers
  ([2](02-send-an-invite.md) or [3](03-accept-an-invite.md)). **A set that
  goes to no friend stays on your server only and is lost with it.**

In Docker, type `docker exec bwf bwf` where the examples say `bwf`.

## Steps

### 1. Make a new backup set

On your server's web page, open **Backup sets**, then **New backup set**.

![The Backup sets page: the link New backup set, and the sets Photos, Alex's laptop, Sam's laptop and Documents, each with its folders, friends and schedule](../img/27-server-sets.png)

Fill in:

- **Name**: your own name for the set. Your friends never see it.
- **Folders to back up**: choose **Browse the folders…**, open the likely
  places and folders, and tick the folders to back up; each shows its
  size ("about 84 GB in 31,000 files", "counting…" while it is counted).
  Or choose **Photos**, **Documents**, **Home folder** or **Docker
  volumes**: bwf fills the folders of that kind it finds on this server,
  and what to leave out. You can also type one full path per line. Under
  the list: the size of what you chose, and how long the first backup may
  take when this server has made a large backup before.
- **Leave out**: patterns of files to skip, one per line, such as
  `*.tmp` (optional).
- **Copy to**: tick "Every friend, including friends you add later", or
  some friends. Nothing ticked means this server only. If you have exactly one
  friend, that friend is already ticked on a new set; untick it to keep the set
  on this server only.
- **Schedule**: how often ("Back up every"), at what time ("Starting at",
  this server's time), and a random delay of up to 60 minutes. Leave the
  time empty and bwf chooses one.
- **Snapshots to keep**: **How long to keep** is Standard (7 daily, 4
  weekly, 12 monthly and 3 yearly, the default), Lean (7 daily, 4 weekly
  and 3 monthly: less space) or Custom (the numbers below it).

Then choose **Save**.

![The New backup set form with the folder list open on /srv: documents ticked, about 300 KB in 4 files; photos, about 2 MB in 6 files](../img/45-server-set-picker.png)

![The New backup set form: the name Documents, the folder /srv/documents, Server B ticked under Copy to, the schedule, and Snapshots to keep 7, 4, 12 and 3](../img/24-server-set-new.png)

Or in a terminal (from
[examples/09-server-set-config.txt](../examples/09-server-set-config.txt),
shortened):

```
$ bwf set create --label Documents --source /srv/documents --to "Server B" --every 24h
Backup set "Documents" created (ID ce959509f38cb8dc13170701df3da0ec).
  id                 ce959509f38cb8dc13170701df3da0ec
  label              Documents
  sources            /srv/documents
  goes to            Server B
    Server B         since 2026-12-09 13:31 CST; copy: waiting
  schedule           daily at 04:08 (+30m0s)
  keeps              7 daily, 4 weekly, 12 monthly, 3 yearly
  paused             no
  ...
```

The options of `bwf set create`:

| Option | What it does |
|---|---|
| `--label NAME` | the set's name (required) |
| `--source PATH` | a folder; give it once per folder (required) |
| `--exclude PATTERN` | files to leave out; once per pattern |
| `--preset photos\|documents\|home\|docker` | the folders of that kind on this server, and what to leave out (instead of `--source`, or with it) |
| `--keep standard\|lean` | how long to keep, as on the web page |
| `--to FRIEND`, `--all-friends`, `--home-only` | which friends keep a copy |
| `--every 1d`, `--at 02:30`, `--jitter 30m` | how often, when, and the random delay |
| `--keep-daily N`, `--keep-weekly N`, `--keep-monthly N`, `--keep-yearly N` | how many backups to keep |
| `--paused` | make it stopped |

`--every` takes 1, 2, 3, 4, 6, 8 or 12 hours (`6h`), or 1 to 7 days
(`1d`).

A new set does not back up at once: see [8. Back up now](08-trigger-a-backup.md).

### 2. Change a set

Open the set from **Backup sets**, then choose **Edit**. The form is the
same as for a new set. Change what you want and choose **Save**.

![The edit form of the set Documents: the folder /srv/documents, *.tmp under Leave out, Server B ticked, every 24h with a start time and 30 minutes random delay, and 14 daily snapshots to keep](../img/25-server-set-edit.png)

Or in a terminal. Only the options you give change:

```
$ bwf set edit Documents --exclude "*.tmp" --keep-daily 14
Backup set "Documents" changed:
  excludes      -> *.tmp
  keeps        7/4/12/3 -> 14/4/12/3
```

Careful: `--source`, `--exclude` and `--to` **replace** the whole list.
To add a folder, give all the folders. `--pause` stops the schedule and
`--resume` starts it again.

What a change does:

- **A friend added:** copying there starts at once, with the snapshots
  already on this server.
- **A friend removed:** no more copies go there. The copy already there
  stays and counts against your space on that server.
- **Fewer snapshots to keep:** older backups are removed at the next
  cleanup. Your friend's server holds what is deleted for a while first.

### 3. A client's set

A client's set (for example "Alex's laptop") shows on **Backup sets** too.
Its folders and schedule are chosen **on the client**
([7. Change backups on a client](07-edit-backups-on-a-client.md)). On the
server you choose only its friends, how long it is kept, and whether it is
paused.

## What you should see

The set's page shows its state, its copies on friends' servers and its
definition:

![The page of the set Documents: Not backed up yet, Back up now, Copies on friends' servers with Server B, and the definition with folders, Left out *.tmp, schedule and Keeps 14 daily](../img/26-server-set-page.png)

Or in a terminal:

```
$ bwf set list
ID        LABEL          SOURCES         GOES TO      SCHEDULE                 PAUSED
819958eb  Photos         /srv/photos     all friends  daily at 03:33 (+30m0s)  no
1adac00e  Alex's laptop                  Server B     daily at 12:00 (+30m0s)  no
f5f705cb  Sam's laptop                   Server B     daily at 12:00 (+30m0s)  no
ce959509  Documents      /srv/documents  Server B     daily at 04:08 (+30m0s)  no
```

`bwf set show Documents` shows one set in full.

## If something goes wrong

- **"sources: /srv/x does not exist on this server".** The folder is not
  there. In Docker, the server sees only the folders you gave with `-v`.
- **"... is a symbolic link; restic would save only the link, not the
  files. Give the real path: ..."** Use the path the message gives.
- **"sources: /srv/x cannot be read: ..."**, or a backup that reports read
  errors. The server's
  account may not read the files. Docker: see [the user guide, section
  2.2](../../user-guide.md#22-start-the-server) (`--user`). Package:
  [section 3.6](../../user-guide.md#36-which-files-the-server-can-back-up).
- **`label: another backup set is already called "Documents"`.** Choose
  another name.
- **"set on the client: its folders and schedule are chosen there".**
  This is a client's set: change it on the client.
- **`set edit: nothing to change`.** Give at least one option to change.
- **"schedule: interval must be 1, 2, 3, 4, 6, 8, 12 or 24 hours, or 2 to
  7 whole days".** Choose one of those.

## Next

- [8. Back up now](08-trigger-a-backup.md)
- [9. Restore files](09-trigger-a-restore.md)
