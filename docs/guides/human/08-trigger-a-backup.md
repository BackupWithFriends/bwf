# 8. Back up now

Your clients back up to your server; your server keeps a copy at a
friend's server.

Backups run on their schedule by themselves. This guide starts one now,
follows it, and checks that it worked: on the server, and on a client.

## What you need first

- On a server: a backup set ([6. Change backups on a
  server](06-edit-backups-on-a-server.md)).
- On a client: this computer is connected, and its folders are chosen
  ([7. Change backups on a client](07-edit-backups-on-a-client.md)).

In Docker, type `docker exec bwf bwf` where the server examples say `bwf`.

## On a server

### 1. Start the backup

Open **Backup sets**, open the set, and choose **Back up now**. The page
says "Backup started." and reloads by itself while the backup runs.

![The page of the set Photos after Back up now: Backup started, Backing up now, and the copy on Server B](../img/29-server-run-now.png)

Or in a terminal (from
[examples/11-server-backup.txt](../examples/11-server-backup.txt)):

```
$ bwf set run Photos
Backup of "Photos" started. Follow it with: bwf set show Photos
```

`bwf set run Photos --wait` stays until the backup has ended, and says
so if it failed.

A client's set cannot be started on the server: start it on the client
(below).

### 2. Follow it

While a large backup runs, the set's page shows how far it is, with a bar:

![The page of the set Videos while its first backup runs: 1.2 GB in total, about half done, 0 of 1 file, about a minute left, and a progress bar](../img/30-server-set-progress.png)

Or in a terminal, `bwf status` shows a `progress` line under the set (from
[examples/12-server-backup-progress.txt](../examples/12-server-backup-progress.txt)):

```
  Videos (Videos): running (backup), no successful backup yet, 0 snapshots
    progress: 566.1 MB of 1.2 GB (47%), 0 of 1 file, about a minute left
```

In the first seconds the total can still grow: restic is counting the
files.

### 3. Check that it worked

The backup worked when:

- "Last successful backup" (`last success`) shows the time of this
  backup, and the set says Idle with no error;
- each friend's copy says "Copy up to date" (`copy: idle, complete ...`).
  The copies follow the backup, often a few minutes later.

![The server's home page: Server B Connected; Photos and Alex's laptop Idle with their last successful backup and Server B: Copy up to date; Sam's laptop not backed up yet](../img/41-server-home.png)

Or in a terminal (shortened):

```
$ bwf set show Photos
Photos
  ...
  goes to            all friends
    Server B         since 2026-12-09 13:31 CST; copy: idle, complete 2026-12-09 13:31 CST
  ...
  backup             idle
  last run           2026-12-09 13:31 CST
  last success       2026-12-09 13:31 CST
  next run           2026-12-10 04:01 CST
  snapshots          2 (2 MB on disk)
```

## On a client

### 1. Start the backup on the client

Choose **Back up now** in the tray, or on the client's home page (**Open
bwf**, then **Back up now**). The page says "A backup started." and
reloads by itself.

![The client's home page after Back up now: A backup started, Backed up to Server A, Connected, and Backing up now](../img/31-client-backup-now.png)

Or in a terminal (from
[examples/13-client-backup.txt](../examples/13-client-backup.txt)):

```
$ bwf backup now --wait
Backing up: 196.1 MB of 700.9 MB (27%), 5 of 6 files, about a minute left
Backup ok: snapshot 8a28764a, 1 new files, 700 MB added.
```

Without `--wait`, `bwf backup now` returns at once. If the server is out
of reach, the backup waits and starts when the server is back.

### 2. Follow it

While it runs, the tray's headline says how far it is, for example
"Backing up: 2.1 GB of 8.4 GB", and the next line gives the files and the
time left.

<!-- screenshot from docs/dev/screenshots-windows.md; not yet taken -->
![The bwf tray menu on Windows during a backup: Backing up, with how much is done](../img/win-11-tray-backing-up.png)

The tray can also tell you with a notification, for example when the
first backup is done. The tick **Notifications** in its menu turns them on
or off.

<!-- screenshot from docs/dev/screenshots-windows.md; not yet taken -->
![The Windows notification that the first backup is done](../img/win-12-notification.png)

### 3. Check that it worked

The tray says **Backups are up to date**, with "Last backup:" and "Next
backup:" below:

<!-- screenshot from docs/dev/screenshots-windows.md; not yet taken -->
![The whole bwf tray menu on Windows: Backups are up to date, the last and next backup, and every item](../img/win-13-tray-up-to-date.png)

The **History** page lists each backup with its result:

![The client's History page: two backups, both ok, with the new and changed files, the size added and the snapshot](../img/32-client-history.png)

Or in a terminal:

```
$ bwf backup history
STARTED               KIND  RESULT  SNAPSHOT  NEW FILES  ADDED     ERROR
2026-12-09 13:32 CST  now   ok      8a28764a  1          700 MB
2026-12-09 13:31 CST  now   ok      bdf3607d  6          905.3 KB
```

`bwf backup` shows the last success and the server's view ("on the
server": the snapshots it holds; "copy": its copy on a friend's server).

## What you should see

- **On a server:** the set is Idle, "Last successful backup" is the time
  of your backup, and each friend's copy says "Copy up to date" (in a
  terminal: `last success` and `copy: idle, complete ...`).
- **On a client:** the tray says **Backups are up to date**, the History
  page shows the backup with the result "ok", and `bwf backup` shows the
  new `last success`.

## If something goes wrong

- **`a backup of "Photos" is already running or waiting to run`** (server)
  or **`a backup is already running`** (client). One runs already: follow
  it.
- **`this set is backed up by Alex's laptop; start a backup on that
  client`.** Start it on the client.
- **`not connected to a server yet; connect this computer first: bwf
  connect -  (the code on standard input)`.** Connect the client first:
  [guide 5](05-connect-a-client-from-the-client.md).
- **The tray says "Waiting for SERVER" and "SERVER not reachable since
  ...".** The server is off or out of reach. The backup starts by itself
  when it is back.
- **The tray says "Last backup failed"**, or `the backup failed: ...`.
  Run `bwf doctor`: it says what is wrong and what to do. A failed backup
  is tried again at the next scheduled time.
- **"Server A has no more space for this computer: its storage limit
  there is ... Ask Server A's owner to raise it."** The server's owner
  raises the client's limit (on the client's page, or
  `bwf client edit "Alex's laptop" --quota 300G`).
- **A friend's copy says "Waiting (friend not connected, or no backup
  yet)".** The friend's server is off or not connected yet. The copy is
  made when it is back. If your space on the friend's server is full, ask
  your friend to give you more.
- **The backup ran but skipped files** (a warning). Usually files the
  server or the client may not read. On macOS, see Full Disk Access in
  [guide 7](07-edit-backups-on-a-client.md#if-something-goes-wrong).

## Next

- [9. Restore files](09-trigger-a-restore.md): try it once, with one small
  file. A backup you never restored is a guess.
