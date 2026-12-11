# Screenshots and transcripts for the guides

These files are made by `scripts/docs-screenshots.sh`; do not edit them by
hand. The script builds bwf, starts a private world on one computer (a
meeting point, Server A, Server B and two clients, "Alex's laptop" and
"Sam's laptop") and walks
through the tasks of the guides. Run it again after the web UI or the
commands change (see "Making them again" below).

* `img/NN-NAME.png`: the web UI as Firefox draws it. The pages are the
  real pages of the real `bwfd`; forms are shown filled in where a person
  would have filled them in. Names starting `server-` are a server's web
  UI, `client-` a client's.
* `examples/NN-NAME.txt`: commands, each after a `$ ` prompt, with their
  real output.

What is replaced in every file: invite strings (`bwf1:EXAMPLE-INVITE@...`),
connection codes (`bwfdev1:EXAMPLE-CONNECTION-CODE@...`), setup tokens, sign-in
links and passwords are placeholders; addresses of the machine the script
ran on are documentation addresses (203.0.113.x, 192.168.1.x, 2001:db8::)
and the default ports (8420, 41820, 8431); folders are under `/srv` and
Alex's and Sam's home folders; the computer's name (the default name of
a new server or client) is `my-computer`. Times are the real times of
the run. The tunnel and public keys are real keys of the throwaway
world. Long pages (a friend's page, Diagnostics) are cut to their top.

The world is a test world: the two servers reach each other through the
computer's own address because `bwfd` does not install a loopback address
for a friend, and the meeting point is a plain-HTTP one on loopback (shown
as `rendezvous.example.org`). So a friend's "address" and "meeting point"
lines are not what a real pair shows.

## The files


### 1. Set up a server

* `img/01-server-first-run-token.png`: The first-run page of a server opened in a browser without a sign-in link (as with Docker): the setup token from the log, then the admin password
* `examples/01-server-first-start.txt`: Server A: the one-time link that opens the first-run password page (bwf web open), then bwf recovery status and bwf status
* `img/02-server-first-run-password.png`: The first-run page of a server: choose the admin password (reached through the one-time link, so no setup token)
* `img/03-server-wizard-name.png`: First-run step 1 of 4: name the server
* `img/04-server-wizard-folders.png`: First-run step 2 of 4: the folders to back up (the first backup set)
* `img/05-server-wizard-sheet.png`: First-run step 3 of 4: the recovery sheet (before it is shown)
* `img/06-server-wizard-friend.png`: First-run step 4 of 4: invite a friend, accept an invite, or finish later
* `img/07-server-home-new.png`: The server's home page right after first-run setup

### 2. Send an invite

* `img/08-server-invite-form.png`: The Invite a friend page, with the space to offer filled in
* `img/09-server-invite-created.png`: The page an invite is shown on (the invite string is a placeholder here; the real page shows the real string)
* `examples/02-server-invite.txt`: Server A: bwf invite --quota 10G

### 3. Accept an invite

* `img/10-server-accept-form.png`: The Accept an invite page of Server B, filled in (the invite string is a placeholder)
* `examples/03-server-accept.txt`: Server B: bwf accept, then bwf status and bwf friend (the six words)
* `examples/04-server-accept-other-side.txt`: Server A: status and the friend's page after the invite was accepted (the same six words)
* `img/11-server-friend-phrase-a.png`: Server A's page for Server B: the six-word verification phrase, to compare with the friend (the top of the page)
* `img/12-server-friend-phrase-b.png`: Server B's page for Server A: the same six words (the top of the page)
* `img/13-server-friends-b.png`: Server B's Friends page: Server A, connected

### 4. Connect a client from the server

* `img/14-server-clients-empty.png`: The Clients page before any client (Add a client)
* `img/15-server-client-new.png`: The Add a client page, filled in
* `img/16-server-connection-code.png`: The page that shows the connection code once (the code is a placeholder here)
* `examples/05-server-client-add.txt`: Server A: bwf client add for a second client (the code is a placeholder here), and the client list

### 5. Connect a client from the client

* `examples/06-client-first-start.txt`: Alex's laptop: the one-time link (bwf web open) and the state while it connects
* `img/17-client-first-run-password.png`: A client's first-run page: choose a password (reached through the one-time sign-in link)
* `img/18-client-enter-code.png`: The client's page for the connection code (the code is a placeholder here)
* `img/19-client-connecting.png`: The client connecting: the six words, for information
* `img/20-client-folders-suggested.png`: The folders step: the suggested folders of this computer
* `examples/07-client-connect-cli.txt`: Sam's laptop: bwf connect CODE in the terminal (the code is a placeholder here)
* `examples/08-server-client-joined.txt`: Server A: the notice that a client joined (status, doctor, client list)
* `img/21-server-clients-joined.png`: The server's Clients page with both clients and the join notice (It is mine: hide this)
* `img/22-server-client-page.png`: One client's page on the server: its words, its set, the join notice
* `img/23-server-home-notice.png`: The server's home page with the join notice

### 6. Edit backup configuration on a server

* `img/24-server-set-new.png`: The new backup set form, filled in
* `examples/09-server-set-config.txt`: Server A: bwf set create, bwf set edit, bwf set list, bwf set show
* `img/25-server-set-edit.png`: The edit form of a backup set (folders, exclude patterns, friends, schedule, how long to keep)
* `img/26-server-set-page.png`: A backup set's page
* `img/27-server-sets.png`: The Backup sets page

### 7. Edit backup configuration on a client

* `examples/10-client-config.txt`: Alex's laptop: bwf backup, bwf backup edit --suggested, bwf backup edit
* `img/28-client-backup-page.png`: The client's Backup page: folders, excludes, schedule

### 8. Trigger a backup

* `examples/11-server-backup.txt`: Server A: bwf set run, then bwf set show and bwf status
* `img/29-server-run-now.png`: A set's page after Run now was pressed
* `examples/12-server-backup-progress.txt`: Server A: a large backup while it runs: the progress line in bwf status
* `img/30-server-set-progress.png`: A set's page while a large backup runs
* `examples/13-client-backup.txt`: Alex's laptop: bwf backup now --wait (with its progress line), then bwf backup show
* `img/31-client-backup-now.png`: The client's home page after Back up now was pressed
* `img/32-client-history.png`: The client's History page

### 9. Trigger a restore

* `examples/14-server-restore.txt`: Server A: bwf restore SET --target DIR, and from a friend's copy with --from
* `img/33-server-snapshots.png`: The snapshots page of a set
* `img/34-server-restore-form.png`: The restore form after Show where the files go: each backed-up folder and where it lands
* `img/35-server-restore-done.png`: The page of a finished restore
* `img/36-server-restore-from-friend.png`: The page of a finished restore from a friend's copy
* `examples/15-client-restore.txt`: Alex's laptop: bwf snapshots, bwf ls, bwf restore
* `img/37-client-snapshots.png`: The client's Snapshots page
* `img/38-client-browse.png`: Browsing one snapshot: the Documents folder, with one file ticked
* `img/39-client-restore-form.png`: The restore form after Show where the files go
* `img/40-client-restore-done.png`: The page of a finished restore on the client

### 10. Status and doctor

* `examples/16-server-a-status-doctor.txt`: Server A: bwf status and bwf doctor
* `examples/17-server-b-status-doctor.txt`: Server B: bwf status and bwf doctor
* `examples/18-client-status-doctor.txt`: Alex's laptop: bwf status and bwf doctor
* `img/41-server-home.png`: The server's home page: friends, sets and clients
* `img/42-server-diagnostics.png`: The Diagnostics page: its checklist, the same as bwf doctor (the top of the page)
* `img/43-client-home-final.png`: The client's home page after backups and a restore
* `img/44-client-diagnostics.png`: The client's Diagnostics page: its checklist (the top of the page)

### 6. Edit backup configuration on a server

* `img/45-server-set-picker.png`: The new backup set form with the folder list open on /srv: each folder with its size, Documents ticked

### 7. Edit backup configuration on a client

* `img/46-client-backup-picker.png`: The client's Backup page with the folder list open on the home folder: each folder with its size, Documents ticked

## What could not be captured

* The system tray (menu, notifications): there is no desktop here. The
  Windows screenshots are in `docs/dev/screenshots-windows.md`.
* A form is shown filled in, but not "being typed into": what a person
  sees while typing, a browser's own password prompts or save dialogs, and
  the browser's address bar and padlock are not in the pictures.
* The recovery sheet page with its 42 words: it holds the household key, so
  the first-run step is shown before the sheet is displayed.
* The real page of an invite or a connection code shows the real secret. The
  pictures show a placeholder where the secret is (the real page shows it
  in the same place and the same way). Blur or retake them if a guide needs
  the exact pixels of a real code.
* Windows, macOS and the Docker image: only this Linux computer's output.
* The progress line of a backup appears only while a backup runs for
  longer than a few seconds; if the run was too quick the transcript says
  so.

## Making them again

```
scripts/docs-screenshots.sh          # about 3 to 10 minutes
scripts/docs-screenshots.sh --keep   # keep the work directory for a look
```

It needs `go`, `python3`, `firefox` (headless), `ip` and restic (the
repository's `.cache/restic/restic`, or `DOCS_RESTIC`). PIL, if installed,
trims the pictures to the page. It uses no port 8420 or 41820, no
container and not the public meeting point; its processes are stopped when it
ends. It stops with an error, and writes nothing into `docs/guides`, if a
file would hold a secret, the computer's name or its addresses.
