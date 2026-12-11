# 1. Set up a server

Your clients back up to your server; your server keeps a copy at a
friend's server.

Your **server** is the computer at home that is always on: a NAS, a
Raspberry Pi or a small PC. This guide puts bwf on it, opens its web page
for the first time and gives it a name.

## What you need first

- An always-on computer with 64-bit Linux (amd64 or arm64). It needs
  Docker, or a Debian, Ubuntu or Fedora-like system for the packages.
- The bwf file for it. No release is published yet: build the files with
  `scripts/release.sh` (see [docs/building.md](../../building.md)).
- Enough disk space for your own backups, plus the space you will offer a
  friend.
- About 15 minutes.

**The examples.** The terminal examples in these guides say `bwf`. With
Docker, type `docker exec bwf bwf` instead (and `docker exec -i bwf bwf`
when you paste something into it). With a package, type `bwf`. The examples
come from a test computer: your names, times and addresses differ.

## Steps

### 1. Install bwf

Choose one of the three ways.

**Docker.** Load the image, make the folder for restored files, and start
the server. Replace `IMAGE` with the name `docker load` prints, and
`/srv/photos` with a folder you want to back up (add one `-v` per folder):

```sh
docker load -i bwf-VERSION-linux-ARCH.docker.tar
sudo install -d -o 65532 -g 65532 -m 0755 /srv/bwf-restore
docker run -d --name bwf --network host -e TZ=Europe/Berlin -v bwf-data:/data -v /srv/photos:/srv/photos:ro -v /srv/bwf-restore:/restore --restart unless-stopped IMAGE
```

Change `Europe/Berlin` to your time zone. The server can only see the
folders you give it with `-v`. On Docker Desktop (Mac or Windows) use the
form with `-p` ports in [the user guide, section
2.2](../../user-guide.md#22-start-the-server). On a NAS (Unraid, TrueNAS
SCALE, Synology) see [the NAS page](../../nas.md), which also has a Compose
file.

**A `.deb` or `.rpm` package.** Install it, start the service, and let
your own account manage the server:

```sh
sudo apt install ./bwf_VERSION_ARCH.deb      # or: sudo dnf install ./bwf-VERSION-1.ARCH.rpm
sudo systemctl enable --now bwfd
sudo usermod -aG bwf YOUR-LOGIN
```

Log out and in again, so that the group `bwf` counts. The server reads
only the files its account `bwf` may read: see [the user guide, section
3.6](../../user-guide.md#36-which-files-the-server-can-back-up).

**The archive.** Unpack `bwfd` and `bwf`, install restic 0.18.0 or newer,
and start `bwfd --mode server`. `bwfd --help` lists the settings. Give
`bwf` the same `--data` folder as `bwfd`.

Check that it runs:

```sh
bwf status
```

### 2. Open the web page and choose a password

The web page is at `https://SERVER-ADDRESS:8420/`. Your browser warns
that the certificate is not trusted: the server made its own. That is
expected at home. To be sure it is your server, compare the browser's
SHA-256 fingerprint with the one `bwf web` prints.

**With a package, on the server itself**, the quickest way is:

```sh
bwf web open
```

It opens the page in your browser, already signed in. You only choose a
password (at least 12 characters):

![The first page of a new server opened with bwf web open: two fields for the new admin password and the button Set the password](../img/02-server-first-run-password.png)

Or in a terminal, this is what `bwf web open` says (from
[examples/01-server-first-start.txt](../examples/01-server-first-start.txt)):

```
$ bwf web open
Opened bwf in your browser: choose a password there (the link works once, for 60 seconds).
```

**With Docker, or from another computer**, the page asks for a one-time
**setup token** first, then the password:

![The page Set up this server: a field for the setup token, then the new admin password twice](../img/01-server-first-run-token.png)

Get the token in a terminal on the server:

```sh
docker exec bwf bwf web token
```

(With a package: `bwf web token`.) The token is a secret: do not send it
to anyone. It stops working once the password is set.

### 3. Name your server

The next page asks for a name. **Your friends see this name**, so choose
one they will recognise, such as "Anna's Pi":

![Step 1 of 4, Name this server: the name Server A typed in, and the button Next](../img/03-server-wizard-name.png)

Or in a terminal:

```sh
bwf settings --display-name "Server A"
```

### 4. Choose the first folders, then save the recovery sheet

Step 2 asks which folders of the server to back up. Choose **Browse the
folders…**: the page lists the likely places on this server (Synology
volumes, Unraid shares, TrueNAS pools, `/srv`, `/home`, `/data`, and in
Docker the folders you gave with `-v`). Open folders and tick the ones to
back up; each shows its size. Or choose a button such as **Photos** or
**Home folder**, which fills the folders of that kind it finds, with what
to leave out. You can also type one full path per line. Under the list,
the page says how big your choice is ("About 84 GB in 31,000 files").
**How long to keep** is Standard (7 daily, 4 weekly, 12 monthly and 3
yearly snapshots) or Lean (7 daily, 4 weekly and 3 monthly). Tick "Copy to every
friend, including friends you add later" if you want every friend to keep
a copy. If you only want to keep a friend's backups, choose "I only want
to store a friend's backups".

![Step 2 of 4, Choose folders: the name Photos, the folder /srv/photos, and the box Copy to every friend ticked](../img/04-server-wizard-folders.png)

Step 3 is the **recovery sheet**. Your backups are encrypted with a
household key, and the sheet holds that key as 42 words. **Without it,
nobody can read your backups if this server is lost.** Choose "Show the
recovery sheet", print it or write it down, and keep it outside your home,
and not with the friend who stores your data. Then type the four words it
asks for.

![Step 3 of 4, Save your recovery sheet, with the button Show the recovery sheet](../img/05-server-wizard-sheet.png)

Or in a terminal: `bwf recovery show` prints the sheet, and
`bwf recovery confirm` asks for the four words. Then:

```
$ bwf recovery status
Household key created 2026-12-09 13:31 CST.
Recovery sheet last shown 2026-12-09 13:31 CST.
Confirmed 2026-12-09 13:31 CST.
```

Step 4 offers to invite a friend or to accept a friend's invite. You can
do that now, or later from the Friends page: see the next two guides.

![Step 4 of 4, Invite a friend: the space you offer, an invite from your friend, and Finish setup without a friend for now](../img/06-server-wizard-friend.png)

### Or over SSH: `bwf setup`

With no browser at hand, the same four steps run in the terminal:

```sh
bwf setup
```

(Docker: `docker exec -it bwf bwf setup`; `-it` gives it a terminal.) It
asks for the name, the folders (Photos, Documents, Home folder, Docker
volumes, or folders you type, each with its size), the recovery sheet and
its four words, and a friend: invite one or accept an invite. Press Enter
to skip any step; run `bwf setup` again later to see what is done and
carry on. It needs a terminal. You still choose the web password in a
browser (or with `bwf web password`).

## What you should see

The home page shows your friends (none yet), your backup sets and the
alerts. The first backup starts at once.

![The server's home page after setup: No friends yet, the set Photos making its first backup, and No active alerts](../img/07-server-home-new.png)

Or in a terminal:

```
$ bwf status
This server: Server A
  public key      xSN48q5OreRs2ebwMDAbvbmqE7KZbI5LSGTovLoi0Hg=
  tunnel address  fd5f:cd1d:cef6:3099:c0ed:790d:4853:e6db
  UDP port        41820
  meeting point   https://rendezvous.example.org (flag)
  software        bwf/0.0.0-dev

Backup sets: 1 (1 with friends)
  Photos (Photos): running (backup), no successful backup yet, 0 snapshots

No friends yet. Make an invite with: bwf invite --quota 500G
```

`bwf doctor` checks everything at once. Each line starts with OK, TODO,
WARN, FAIL or SKIP; TODO means "not set up yet" and is not a problem.
Here is Server B, a server that keeps a friend's backups and has no
backup set of its own yet (from
[examples/17-server-b-status-doctor.txt](../examples/17-server-b-status-doctor.txt)):

```
$ bwf doctor
bwf doctor: this server (data folder /var/lib/bwf)
  OK    bwfd is running (data folder /var/lib/bwf)
  OK    restic 0.18.0 (--restic) at /usr/libexec/bwf/restic
  OK    Server A is reachable over your local network at 192.168.1.10:41820
  OK    The meeting point rendezvous.example.org is reachable
  TODO  No backup sets
        Next: bwf set create
  SKIP  Not checked: nothing to back up yet
  OK    bwf's pages answer at https://192.168.1.11:8420/
  OK    24 GB free on the disk of /var/lib/bwf
No problem found.
```

The web page **Diagnostics** shows the same list:

![The Diagnostics page of Server A: its checklist, each line OK or WARN, with what to do about a WARN](../img/42-server-diagnostics.png)

## If something goes wrong

- **`bwf: bwfd is not running (no socket at ...)`.** The server is not
  started. Docker: `docker ps -a` and `docker logs bwf`. Package:
  `systemctl status bwfd`. In Docker, `bwf` must be typed as
  `docker exec bwf bwf`.
- **`permission denied on ...: your account may not use this bwfd.`**
  Your account is not in the group `bwf`:
  `sudo usermod -aG bwf YOUR-LOGIN`, then log out and in.
- **"The setup token is not right. Copy it from the bwfd log, or run: bwf
  web token".** Run `bwf web token` (Docker: `docker exec bwf bwf web
  token`) and copy it again.
- **"the password must be at least 12 characters long"** or **"the two
  passwords are not the same".** Type a longer password, the same in both
  fields.
- **`bwf web open` shows the password page instead of signing you in.** In
  Docker this always happens: use the setup token or your password. On a
  package, the link works only in your own browser on the server, once,
  within 60 seconds.
- **Forgot the password?** Set a new one on the server:
  `bwf web password` (it reads the password from what you type).
- **The browser warns about the certificate.** Expected in a browser on
  another computer. Compare the fingerprint with `bwf web`, and accept it
  once. (`bwf web open` on the server itself uses plain HTTP on
  `127.0.0.1` and shows no warning.)

More in [the user guide, section 9](../../user-guide.md#9-troubleshooting).

## Next

- [2. Send an invite](02-send-an-invite.md) to a friend, or
  [3. Accept an invite](03-accept-an-invite.md) your friend sent you.
- [4. Connect a client](04-connect-a-client-from-the-server.md) to back up
  a laptop.
