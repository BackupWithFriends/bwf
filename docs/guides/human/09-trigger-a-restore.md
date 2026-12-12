# 9. Restore files

Your clients back up to your server; your server keeps a copy at a
friend's server.

A restore brings files back from a backup (a **snapshot**) into a **new
or empty folder**. It never overwrites anything. On a server you can read
your own copy or a friend's copy. On a client you read from your server.

## What you need first

- A backup that worked ([8. Back up now](08-trigger-a-backup.md)).
- A new folder to restore into, with enough free space.
  - **Docker:** a folder under `/restore`. That is the folder of your
    computer you gave with `-v /srv/bwf-restore:/restore` (guide 1), so
    `/restore/photos-1` is `/srv/bwf-restore/photos-1` on your computer.
  - **Package:** a folder the account `bwf` may write, not under `/home`
    or `/tmp`. Make one once:
    `sudo install -d -o bwf -g bwf -m 0750 /srv/restore`.
  - **Client:** any new folder of yours, for example `~/restored`.
- To read a friend's copy: the friend's server is connected.

In Docker, type `docker exec bwf bwf` where the server examples say `bwf`.

## On a server

### 1. Choose the snapshot

Open **Backup sets**, open the set, then **Snapshots on this server**.
"Show:" switches between this server's copy and a friend's copy.

![Snapshots of Photos on this server: Show this server or Server B, and three snapshots, each with Restore this](../img/33-server-snapshots.png)

Or in a terminal (from
[examples/14-server-restore.txt](../examples/14-server-restore.txt)):

```
$ bwf snapshots Photos --from "Server B"
Snapshots (Server B):
  ID        TIME                  LABEL   PATHS
  255bdc14  2026-12-09 13:31 CST  Photos  /srv/photos
  d006f9f1  2026-12-09 13:31 CST  Photos  /srv/photos
  688d4f23  2026-12-09 13:31 CST  Photos  /srv/photos
```

Without `--from`, it lists this server's copy.

### 2. Restore it

Choose **Restore this** (or **Restore** on the set's page). Choose where
to read from ("this server" or a friend's server), the snapshot ("latest",
or an ID), and the folder to restore into. "Only these paths" restores
part of it: one full path per line, as it was in the backup. **Show where
the files go** lists each backed-up folder and where it will land (in
your folder, under its own name); change one to put that folder somewhere
else, or clear it to leave it out. Then choose **Restore**.

![The form Restore Photos after Show where the files go: Restore from this server, snapshot latest, Restore into /srv/restore/web, and /srv/photos goes to /srv/restore/web/photos](../img/34-server-restore-form.png)

Read a **friend's copy** after you lost your own disk, or once in a while
to check that their copy works.

Or in a terminal:

```
$ bwf restore Photos --target /srv/restore/photos --wait
Restoring from this server:
  /srv/photos  ->  /srv/restore/photos/photos
Restored 6 files (2 MB) from this server.
```

and from a friend's copy:

```
$ bwf restore Photos --from "Server B" --target /srv/restore/from-server-b --wait
Restoring from Server B:
  /srv/photos  ->  /srv/restore/from-server-b/photos
Restored 6 files (2 MB) from Server B.
```

Add `--snapshot ID` for an older backup, and `--include PATH` (once per
path) for part of it. `--plan` shows where each folder would go without
restoring; `--to /srv/photos=/srv/elsewhere` sends one folder elsewhere. Without `--wait`, `bwf restore status` shows the
restore later.

A client's backups can be restored on the server too, by the set's name:
`bwf restore "Alex's laptop" --target ...`.

### 3. Find the files

When it is done, the page says so:

![The finished restore: Done, from this server, snapshot latest, 6 files, 2 MB, and /srv/photos restored into /srv/restore/web/photos](../img/35-server-restore-done.png)

![The finished restore from a friend's copy: From Server B, /srv/photos restored into /srv/restore/web-from-server-b/photos](../img/36-server-restore-from-friend.png)

Each backed-up folder comes back **under its own name** in the folder you
chose. Restoring the set of `/srv/photos` into `/srv/restore/photos` puts
the photos in `/srv/restore/photos/photos`. Two backed-up folders with
the same name, such as two people's Documents, each come back in a folder
named after the one above them: `alex\Documents` and `sam\Documents`.

```
$ ls /srv/restore/photos/photos
IMG_0001.jpg
IMG_0002.jpg
IMG_0003.jpg
IMG_0004.jpg
IMG_0005.jpg
IMG_0006.jpg
```

In Docker, the restored files belong to the container's user. Take them
over on your computer before you use them:
`sudo chown -R "$USER" /srv/bwf-restore/photos-1`. With a package, they
belong to the account `bwf`.

## On a client

### 1. Choose "Restore files…" in the tray

The tray's **Restore files…** opens the list of this computer's backups
on your server, newest first. (Or **Open bwf**, then **Snapshots**.)

![The client's Snapshots page: three snapshots of /home/alex on Server A, each with Restore from this](../img/37-client-snapshots.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The list of backups by date on Windows](../img/win-15-snapshots.png)

### 2. Browse and tick what you want

Open a snapshot by its ID. Open folders by their names; **Up one folder**
goes back. Tick the files or folders you want, then choose **Restore the
ticked items**. **Restore this whole folder** takes everything in the
folder you are in.

![Snapshot browsing: the folder /home/alex/Documents, with letter-1.odt ticked, and the buttons Restore the ticked items and Restore this whole folder](../img/38-client-browse.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![A folder inside a snapshot on Windows, with a file ticked](../img/win-16-browse.png)

### 3. Choose where the files go

Type a folder of this computer, as a full path. Choose **Show where the
files go** to see where each backed-up folder will land (each goes into
your folder under its own name, which must be new or empty). Change a
destination there to put that folder somewhere else, or clear it to leave
the folder out. Then choose **Restore**.

![The client's form Restore files after Show where the files go: Restore into /home/alex/restored-web, and /home/alex goes to /home/alex/restored-web/alex](../img/39-client-restore-form.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The restore form on Windows after Show where the files go: Desktop, Documents and Pictures each go to C:\Users\Public\restored under their own names](../img/win-17-restore-form.png)

When it is done:

![The finished restore on the client: Done, from Server A, 6 files, and /home/alex restored into /home/alex/restored-web/alex](../img/40-client-restore-done.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The finished restore page on Windows: Done, each backed-up folder and where it was restored, and warnings for links Windows did not let the user recreate](../img/win-18-restore-done.png)

## What you should see

- The restore page says **Done**, with the number of files and their
  size, and where each folder went; in a terminal, a line per folder
  (`FOLDER  ->  WHERE`) and `Restored N files (...) from ...`.
- The files are in the folder you chose, each backed-up folder under its
  own name.
- On Windows, a restore of Documents also warns that 3 links were not
  restored: "My Music", "My Pictures" and "My Videos" are hidden links
  that only an administrator may create. Your files are all there.

Restoring into `/home/alex/restored` puts the backed-up folder
`/home/alex` at `/home/alex/restored/alex`; on Windows, restoring into
`C:\restore` puts `C:\Users\alex\Documents` at `C:\restore\Documents`.

Or in a terminal (from
[examples/15-client-restore.txt](../examples/15-client-restore.txt)):

```
$ bwf snapshots
ID        TIME                  PATHS
6cee78ec  2026-12-11 12:58 CST  /home/alex
ae20b119  2026-12-11 12:58 CST  /home/alex
4d12f3a8  2026-12-11 12:56 CST  /home/alex

$ bwf ls 6cee78ec /home/alex
Desktop/      2026-12-11 12:55 CST
Documents/    2026-12-11 12:58 CST
Pictures/     2026-12-11 12:56 CST

$ bwf restore --target /home/alex/restored --wait
Restoring from the server:
  /home/alex  ->  /home/alex/restored/alex
Restored 6 files (700.9 MB) from the server.

$ ls /home/alex/restored/alex
Desktop
Documents
Pictures
```

To restore one file: `bwf restore --target ~/restored --include
~/Documents/report.odt --wait`. A client reads only from its server; a
friend's copy of a client's backups is restored on the server.

## Restoring over existing files

bwf never writes over your files: the folder you restore into must be new
or empty. To put files back where they were, **you** copy them from the
restored folder, after you have looked at them. For example, to put one
letter back:

```sh
cp ~/restored/alex/Documents/letter-1.odt ~/Documents/
```

A folder that is gone from its place can also go straight back: give it
its old place as its destination (it must not exist, or be empty).

Copying a whole folder back replaces newer files with older ones. Compare
first (`diff -rq ~/restored/alex/Documents ~/Documents` lists what
differs), and keep the restored folder until you are sure.

## If something goes wrong

- **`destination of /srv/photos: the directory is not empty; restore into
  a new or empty directory`.** The folder would land where something
  already is. Choose another folder to restore into, such as `photos-2`,
  or give that folder a destination of its own.
- **`target: must be an absolute path`.** Give the full path, starting
  with `/` (or `C:\` on Windows).
- **`reading the copy on Server B: ...`.** Your friend's server is not
  connected, or its copy cannot be read. Try your own copy, and run
  `bwf diagnose`.
- **`the server is not connected; try again when it is`** (client). Your
  server is off or out of reach.
- **`a restore is already running (ID); one at a time`** (client). Wait
  for it to end.
- **`this client restores only from its server, not from ...`.** On a
  client, `--from` is not used. Restore a friend's copy on the server.
- **The restore fails with "read-only file system"** (package). The
  folder is under `/home`: use one like `/srv/restore`.
- **In Docker, the files are not in `/srv/bwf-restore`.** The container
  was started without `-v /srv/bwf-restore:/restore`. See [the user
  guide, section 7](../../user-guide.md#7-restoring).
- **Your server itself is lost.** That needs the recovery sheet: see [the
  user guide, section 8.1](../../user-guide.md#81-if-server-a-is-lost).

## Next

- [Back to the list of guides](../README.md)
