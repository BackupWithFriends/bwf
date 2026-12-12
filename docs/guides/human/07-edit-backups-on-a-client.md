# 7. Change backups on a client

Your clients back up to your server; your server keeps a copy at a
friend's server.

On a client, **you** choose which folders of this computer are backed up,
what to leave out, and when. Your server cannot choose them, and cannot
see these settings.

## What you need first

- This computer is connected to your server
  ([5. Connect a client: on the client](05-connect-a-client-from-the-client.md)).
- The password you chose for bwf's pages on this computer.

## Steps

### 1. Open the Backup page

Choose **Open bwf** in the tray, then **Backup**. (The first time, the
tray shows **Choose folders…** instead, which opens the folder step with
suggested folders: see [guide 5, step
5](05-connect-a-client-from-the-client.md#5-check-the-suggested-folders).)

![The client's Backup settings page: the folder /home/alex, *.tmp under Leave out, back up every 12h, the start window, and the box Paused](../img/28-client-backup-page.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The top of the Backup page on Windows: folders and exclusions](../img/win-14-backup-settings.png)

![The rest of the Backup page on Windows: the schedule and Paused](../img/win-14b-backup-schedule.png)

### 2. Choose the folders

Choose **Browse the folders…**, open your home folder, Documents,
Pictures or a disk, open folders and tick the ones to back up; each shows
its size. Or choose **Photos**, **Documents** or **Home folder**: bwf adds
those folders (Home folder also leaves out caches, the trash and browser
caches). You can also type one full path per line under **Folders to back
up**. Under **Leave out**, add patterns of files to skip, one per line,
such as `*.tmp` (optional). Then choose **Save**.

![The Backup page with the folder list open on /home/alex: Desktop, Documents (ticked, about 700.6 MB in 6 files), Pictures and other folders, each with its size](../img/46-client-backup-picker.png)

Or in a terminal. `bwf backup` shows what is backed up now, and the
suggested folders while none are chosen. To accept the suggestion:

```
$ bwf backup edit --suggested
Backing up: /home/alex (leaving out caches and the trash).
Backup started.
```

The first time, this also starts a backup. To choose your own folders:

```sh
bwf backup edit --source ~/Documents --source ~/Pictures
```

`--source` replaces the whole list: give every folder you want.
`--exclude '*.tmp'` replaces the list of patterns, and `--no-excludes`
empties it.

### 3. Choose when

Under **Schedule**, choose how often ("Back up every") and the window a
backup starts in ("Start between ... and ...", this computer's time, at
most 12 hours, and it may run past midnight). The default is once a day,
at a time bwf chose for you. A computer that was off or asleep backs up
when it is on again. A backup that cannot reach the server waits for it.

Or in a terminal (from
[examples/10-client-config.txt](../examples/10-client-config.txt)):

```
$ bwf backup edit --exclude "*.tmp" --every 12h
Server: Server A (connected at 192.168.1.10:41820)
  link             connected
  folders          /home/alex
  excludes         *.tmp
  schedule         every 12h, starting between 13:27 and 14:27
  state            running
  next run         2026-12-09 14:18 CST
  last success     never
  on the server    0 snapshots, 0 B (as of 2026-12-09 13:31 CST)
  copy             Server B: waiting
```

`--every` takes 1, 2, 3, 4, 6, 8 or 12 hours (`6h`), or 1 to 7 days
(`1d`). `--window 22:00-01:30` sets the start window.

### 4. Pause and resume

To stop the scheduled backups for a while, choose **Pause backups** in the
tray, or tick **Paused** on the Backup page. **Back up now** still works
while paused. Choose **Resume backups** (or untick Paused) to start the
schedule again.

Or in a terminal:

```sh
bwf backup edit --pause
bwf backup edit --resume
```

## What you should see

`bwf backup` (or `bwf backup show`) lists the folders, what is left out,
the schedule, the next backup and the server's view:

```
$ bwf backup show
Server: Server A (connected at 192.168.1.10:41820)
  link             connected
  folders          /home/alex
  excludes         *.tmp
  schedule         every 12h, starting between 13:27 and 14:27
  state            idle
  next run         2026-12-09 14:18 CST
  last success     2026-12-09 13:32 CST
  on the server    2 snapshots, 701.1 MB (as of 2026-12-09 13:32 CST)
  copy             Server B: idle
```

(from [examples/13-client-backup.txt](../examples/13-client-backup.txt).)
While paused, the tray says **Backups paused** and "Next backup: paused
(Back up now still works)".

## If something goes wrong

- **A folder is missing.** A listed folder that does not exist is skipped,
  with a warning. Check the path.
- **On macOS, "operation not permitted".** macOS kept the folder from bwf.
  Installed just for you: allow bwf in System Settings, Privacy &
  Security, Files & Folders (or Photos). Installed for all users: switch
  on `bwfd` under Full Disk Access there (`bwf doctor` says how).
- **"There is no folder to suggest on this computer; choose them with
  --source FOLDER".** Choose the folders yourself.
- **`give --window, or --at and --jitter, not both`.** Use one way of
  setting the time.
- **`--window: use HH:MM-HH:MM, for example 18:00-22:00`.** Write the
  window like that.
- **"Connect this computer to a server first: bwf connect CODE (ask your
  server for a connection code)".** This computer is not connected yet:
  [guide 5](05-connect-a-client-from-the-client.md).
- **The tray says "Waiting for SERVER to confirm this computer".** This
  client continues an earlier client's backups, and the server's owner
  must confirm it first. Folder changes are saved, but nothing is backed
  up until then.

## Next

- [8. Back up now](08-trigger-a-backup.md)
- [9. Restore files](09-trigger-a-restore.md)
