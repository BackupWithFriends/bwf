# User guide

This guide takes a machine with nothing on it to a finished backup on a
friend's computer, and back. It covers a **box** (the always-on computer
that keeps your backups) with Docker or with a `.deb`/`.rpm` package, and
a **laptop**. For the details of laptops, see `laptops.md`; for what bwf
does and does not protect against, see `threat-model.md`.

Names used here are neutral: "Box A" is yours, "Box B" is your friend's,
"Laptop A" is a laptop of yours.

## Placeholders

The commands below are written to be copied. These words in them are
placeholders; replace them with your own value:

| Placeholder | Replace it with |
|---|---|
| `IMAGE` | the image name that `docker load` printed, for example `localhost/bwf:1.2.3` |
| `INVITE` | the invite string your friend's box made (the guide shows how to pass it) |
| `FRIEND` | the display name your friend's box has, as `bwf status` shows it |
| `/srv/photos` | the folder you want to back up (the path is the same inside and outside the container) |
| `YOUR-LOGIN` | your own account name on the box |
| `BOX-ADDRESS` | the name or address of the box on your network |
| `VERSION`, `ARCH` | in a file name: the release version and `amd64` or `arm64` |

Everywhere `docker` appears you can type `podman`: the options are the
same.

## 1. Before you start

You need:

- **A friend** who runs bwf too. Backups go to their box, and theirs to
  yours. Each box offers the other some disk space (a quota).
- **An always-on computer** for your box: a NAS, a Raspberry Pi, a home
  server, a small PC. It needs a 64-bit Linux system (amd64 or arm64) and
  Docker, or a Debian, Ubuntu or Fedora-like system for the packages.
  Disk space: whatever you offer your friend, plus room for your own
  backups.
- **Ports.** UDP 41820 for the tunnel to your friend's box (the port can be
  changed). TCP 8420 for the web UI, on your home network only. Behind a
  home router you normally forward nothing: bwf uses the public
  rendezvous service to find your friend's box and to punch through both
  routers. A forward of UDP 41820 to your box makes connecting faster and
  more reliable. If both homes are behind carrier-grade NAT with no IPv6,
  bwf cannot connect them and says so (`bwf diagnose`).
- **The rendezvous.** By default boxes use the public service
  `rv.backupwithfriends.com`. It only helps boxes find each other; it
  cannot read your backups or your pairing messages (`threat-model.md`).
  You can run your own: `self-hosting.md`.
- **restic 0.18.0 or newer.** The image and the packages bring their own
  (0.18.1). If you install from a plain archive, you provide restic.

No release is published yet. Build the files you need with
`scripts/release.sh` (see `building.md`); they land in `dist/VERSION/`.
Every file there is listed with its SHA-256 in `dist/VERSION/SHA256SUMS`;
check them with `sha256sum -c SHA256SUMS` before you use them.

## 2. A box with Docker

### 2.1 Get the image

The release makes one image file per architecture. Load the one for your
machine:

```sh
docker load -i bwf-VERSION-linux-ARCH.docker.tar
```

`docker load` prints the image name (`localhost/bwf:VERSION`, with any `+`
in the version written as `-`). That is `IMAGE` in the rest of this guide.
The image is small: a minimal Debian-based base without a shell, `bwfd`,
`bwf`, and restic. It runs as user 65532, not as root.

### 2.2 Start the box

The box keeps everything in one volume, mounted at `/data`. Docker
creates the named volume `bwf-data` the first time you use it. Restores
go to a folder of your computer mounted at `/restore`; make it first,
owned by the container's user 65532 (on Docker Desktop for Mac or
Windows a folder of yours is enough, without `sudo`):

```sh
sudo install -d -o 65532 -g 65532 -m 0755 /srv/bwf-restore
```

**On Linux, use host networking.** The box then sees your real network
addresses, so your own laptops at home connect to it directly:

```sh
docker run -d --name bwf --network host -e TZ=Europe/Berlin -v bwf-data:/data -v /srv/photos:/srv/photos:ro -v /srv/bwf-restore:/restore --restart unless-stopped IMAGE
```

**Anywhere else (Docker Desktop, or if you prefer), use bridge
networking** and publish the two ports:

```sh
docker run -d --name bwf -e TZ=Europe/Berlin -p 41820:41820/udp -p 8420:8420 -v bwf-data:/data -v /srv/photos:/srv/photos:ro -v /srv/bwf-restore:/restore --restart unless-stopped IMAGE
```

In bridge networking the box only knows the container's own addresses.
Friends elsewhere still find it through the rendezvous, but your own
laptops on your network need to be told your box's address on that
network. Tell it once your box is running (use your box's LAN address):

```sh
docker exec bwf bwf settings --local-endpoint 192.168.1.20:41820
```

That address is given to your own laptops, and to a friend's box only
when it is on the same network as yours (below), never to friends
elsewhere.

**A friend's box on the same network as yours** (the same home, behind
the same router) connects over that network by itself. When the
rendezvous sees both boxes at the same public address, each box also
tells the other its LAN addresses, and they are tried first. Friends
elsewhere get only the address the rendezvous sees (your router's public
address) and a manual endpoint if you set one. With bridge networking,
set `--local-endpoint` as above, or the box can only offer the
container's own address. If the two boxes still do not connect (for
example one of them reaches the internet through a VPN, so the
rendezvous sees two different addresses), one of the two boxes sets its
LAN address as its manual endpoint, for example
`docker exec bwf bwf settings --manual-endpoint 192.168.1.20:41820`
(with the package: `bwf settings --manual-endpoint ...`). A box has one
manual endpoint and gives it to every friend; friends elsewhere cannot use
a LAN address, but they still find the box through the rendezvous.

What the options do:

- `-e TZ=Europe/Berlin` sets the time zone for the schedule times. Change
  it to yours (a name from the tz database).
- `-v bwf-data:/data` is the box's state: its keys, the list of friends
  and sets, and the backups your friends send you. **Losing it loses the
  box.** Back up the volume's folder if you can; the recovery sheet
  (section 8) is what lets you rebuild after losing it.
- `-v /srv/photos:/srv/photos:ro` shows a folder of your computer to the
  box, read-only, so that it can back it up. Add one `-v` per folder.
  Mounting it read-only means the box cannot change your files.
- `-v /srv/bwf-restore:/restore` is where restored files appear on your
  computer (section 7). It is the only folder of yours the box may write.
- `--restart unless-stopped` starts the box again after a reboot.

Who reads your folders: the container runs as user 65532. If the files in
`/srv/photos` can be read by anyone (modes like 0644 and 0755), that is
enough. If only their owner may read them, start the container as that
owner, with `--user UID:GID` (the owner's numbers, see `id`), and make
sure the volume is writable by that user, for example with a folder you
own instead of a named volume: `-v /srv/bwf-data:/data` with `/srv/bwf-data`
owned by that user. Make `/srv/bwf-restore` that user's too. On a
system with SELinux (Fedora and relatives) add `,z` to a folder mount
(`-v /srv/photos:/srv/photos:ro,z`, `-v /srv/bwf-restore:/restore:z`) if
the box reports that it cannot read or write the folder.

The ports: UDP 41820 (the tunnel) and TCP 8420 (the web UI, HTTPS). With
bridge networking, `-p 41820:41820/udp -p 8420:8420` publishes them; with
host networking they are open on the host already.

Check that it runs:

```sh
docker exec bwf bwf status
```

### 2.3 Settings through environment variables

Pass these with `-e NAME=value`. A flag given to `bwfd` (the image's
entry point) beats a variable; a variable beats what is stored. They never
change what is stored, so removing the variable restores the stored
setting.

| Variable | Meaning | Default |
|---|---|---|
| `BWF_DATA` | the data directory | `/data` (preset by the image) |
| `TZ` | time zone for schedules and log times | UTC |
| `BWF_UDP_PORT` | UDP port of the tunnel; `0` = random | 41820 |
| `BWF_WEB` | web UI listen address, `host:port`, or `off` | `:8420` |
| `BWF_RENDEZVOUS` | rendezvous: `host`, `host:port`, or an `http(s)://` URL | `rv.backupwithfriends.com` |
| `BWF_LOG_LEVEL` | `debug`, `info`, `warn` or `error` | `info` |
| `BWF_RESTIC` | full path of a restic you provide | the bundled restic |
| `BWF_FORWARDER_PORT` | first port for the local connections to friends' boxes, 1024 to 65535 | 8431 |
| `BWF_ALERT_UNREACHABLE` | alert when a friend is unreachable this long (`3d`, `36h`; `0` = off) | 3d |
| `BWF_ALERT_SNAPSHOT_AGE` | alert when your last backup at a friend is this old | 7d |
| `BWF_ALERT_GRACE_LEAD` | days before an ended pairing's data is deleted that alerts start | 7 |
| `BWF_WEB_ACME`, `BWF_WEB_ACME_EMAIL`, `BWF_WEB_ACME_CHALLENGE` | a Let's Encrypt certificate for the web UI (a public DNS name for the box; see `bwf help`) | off |

`BWF_MODE`, `BWF_SOCKET` and `BWF_SOCKET_GROUP` exist but are for the
packages and laptops; leave them alone in Docker. Alert addresses
(webhook, e-mail) are set with the alert flags of `bwf settings` (see
`bwf help`) or in the web UI, not with variables.

### 2.4 Open the web UI

The web UI is at `https://BOX-ADDRESS:8420/`, where `BOX-ADDRESS` is the
address of the computer that runs Docker (with host networking, or with
the published port). It uses HTTPS with a certificate the box made
itself, so your browser warns that it is not trusted. That is expected on
a home network. To be sure you are talking to your own box, compare the
browser's SHA-256 fingerprint for the certificate with the one the box
prints:

```sh
docker exec bwf bwf web
```

The first visit asks for a one-time **setup token** and then for an admin
password (at least 12 characters). The token is printed once in the log:

```sh
docker logs bwf
```

Look for the line "no admin password yet", which carries the token. If
you cannot find it, print the token again:

```sh
docker exec bwf bwf web token
```

The token stops working when the password is set. **A box in Docker never
offers the one-click sign-in link** (`bwf web open`, the tray's "Open
bwf"): the browser's connection does not come from inside the container.
Use the password.

You can do everything below in the web UI (it also has a setup wizard) or
with the commands. This guide uses commands because they are exact.

### 2.5 Name the box

Your friend sees this name. Choose a name your friend will recognise:

```sh
docker exec bwf bwf settings --display-name "Box A"
```

### 2.6 Using `bwf` in the container

Every `bwf` command in this guide is run as `docker exec bwf bwf ...`. To
type less, make an alias in your shell: `alias bwf='docker exec -i bwf bwf'`.
To keep the guide exact, the commands below are written out in full.

### 2.7 Upgrading

Stop the container, load the new image, and start a container with the
same name and the **same volume**:

```sh
docker stop bwf
docker rm bwf
```

Then run the `docker run` command from section 2.2 with the new `IMAGE`.
The volume keeps the box's state. A new version may change the format of
the state file once; it first keeps a copy of the old file next to it
(`state.json.v9.bak` for a change from format 9), so going back is
possible by hand.

## 3. A box with a `.deb` or `.rpm` package

One package, `bwf`, serves both a box and a laptop. It holds `bwfd`,
`bwf`, `bwf-tray`, restic 0.18.1, the systemd units and the menu entry.
**Nothing is started or enabled when you install it.** It has no
dependency on your distribution's restic (which is older than 0.18.0 on
Debian 12 and Ubuntu 22.04 and 24.04).

### 3.1 Install

Debian, Ubuntu and relatives:

```sh
sudo apt install ./bwf_VERSION_ARCH.deb
```

Fedora, RHEL and relatives (`ARCH` is `x86_64` or `aarch64` here):

```sh
sudo dnf install ./bwf-VERSION-1.ARCH.rpm
```

The package is tested on Debian 13 and Fedora 45. Other releases should
work and have not been tried. The package creates a system account `bwf`
and a group `bwf`.

### 3.2 Start the box service

```sh
sudo systemctl enable --now bwfd
```

`bwfd` now runs as the account `bwf` under the unit
`/usr/lib/systemd/system/bwfd.service`. It keeps its data in
`/var/lib/bwf` (mode 0700, readable only by `bwf`) and listens for local
commands on the socket `/run/bwf/bwfd.sock`.

### 3.3 Who may manage the box: the group `bwf`

The socket has mode 0660 and group `bwf`. **Members of the group `bwf`
are the box's administrators.** They can run `bwf` and `bwf-tray` without
`sudo`; they can read and change every setting, set the web password,
create backup sets and restore files. This is the same trust as the group
`docker` on a Docker host. Add only people you would give the box's
admin password to:

```sh
sudo usermod -aG bwf YOUR-LOGIN
```

Replace `YOUR-LOGIN` with your account name. Log out and in again
(group changes apply at login). Then, as yourself:

```sh
bwf status
```

`bwf` finds the box's socket on its own when you have no per-user `bwfd`
of your own. An account that is not in the group gets "permission denied
... ask its administrator to add you to the group bwf".

Do not run a per-user `bwfd` (section 4) on the same machine as the box
service: that setup is not supported, and the per-user one would win.

### 3.4 Open the web UI

The web UI listens on every address, TCP 8420, HTTPS with a certificate
the box made itself. On the box's own machine you can open it signed in,
without the password, as yourself (a member of `bwf`):

```sh
bwf web open
```

The link works once, for a minute, and only in a browser of the account
that asked for it. Add a page to open it there, for example
`bwf web open /settings`.

**The first time**, before the box has an admin password, `bwf web open`
(or "Open bwf" in the tray) on the box itself leads to a page where you
only choose the password. Or, from any computer, open
`https://BOX-ADDRESS:8420/` and set the password with the setup token:

```sh
bwf web token
```

After that, from another computer, sign in with the admin password.

Compare the certificate fingerprint your browser shows with `bwf web`.

### 3.5 Firewall

Open UDP 41820 if you forward it from the router (optional), and TCP 8420
for your home network only. With `firewalld`:
`sudo firewall-cmd --permanent --add-port=41820/udp --add-port=8420/tcp`
and `sudo firewall-cmd --reload`. With `ufw`: `sudo ufw allow 41820/udp`
and `sudo ufw allow from 192.168.1.0/24 to any port 8420 proto tcp`
(your own network). Do not forward TCP 8420 from the internet.

A trusted browser certificate on port 443 (Let's Encrypt) needs your
router to forward public TCP 443 to the box's TCP 8420 and a public DNS
name for your box; see `bwf web acme` in the command help.

### 3.6 Which files the box can back up

The account `bwf` reads only what its permissions allow, like any other
user. **The package does not give it any extra power.** Choose one:

1. **Make the folders readable by `bwf`.** For example, with ACLs:

   ```sh
   sudo setfacl -R -m u:bwf:rX -m d:u:bwf:rX /srv/photos
   ```

   or give a group the folders already use to `bwf`:
   `sudo usermod -aG photos bwf`.

2. **A whole-system backup.** The package ships a systemd drop-in that
   lets `bwfd` and the restic it starts read every file on the machine,
   whatever its permissions:

   ```sh
   sudo systemctl edit bwfd
   ```

   and paste the contents of
   `/usr/share/doc/bwf/examples/bwfd-read-all.conf`
   (`AmbientCapabilities=CAP_DAC_READ_SEARCH` and
   `CapabilityBoundingSet=CAP_DAC_READ_SEARCH`), or copy that file to
   `/etc/systemd/system/bwfd.service.d/`, then
   `sudo systemctl restart bwfd`. **Read the warning:** after this, every
   member of the group `bwf` controls a program that can read every file
   on the machine (through a backup set over `/etc`, and a restore
   somewhere readable). Give the group only to people who may read
   everything.

The service cannot write to `/home`, `/root` or the system directories
(it has read-only access to `/home`), and has a private `/tmp`.

### 3.7 Restoring on a box

A restore writes files as the account `bwf`, so the target must be a
folder `bwf` may write, outside `/home` and outside `/tmp`. Make one for
the purpose, then move the files where you want them:

```sh
sudo install -d -o bwf -g bwf -m 0750 /srv/restore
bwf restore Photos --target /srv/restore/photos --wait
```

A restore target under `/home` fails with a read-only file system error;
one under `/tmp` would be invisible to you (the service has a private
`/tmp`).

### 3.8 Logs, upgrade, removal

- Logs: `sudo journalctl -u bwfd` (add `-f` to follow, `-b` for this boot).
  The log never contains your backup contents, passwords, invites or
  keys. The one exception is the one-time setup token, printed once while
  no admin password exists.
- Upgrade: install the new package the same way. A running `bwfd` service
  is restarted; a per-user `bwfd` keeps running the old program until its
  next start (`systemctl --user restart bwfd` as that user).
- Remove: `sudo apt remove bwf` or `sudo dnf remove bwf` stops and
  disables the service. **It never removes `/var/lib/bwf`** (your
  friends' backups are there), nor the account or the group. Delete the
  directory yourself when you are sure.

## 4. A laptop

A laptop backs up its owner's folders to the home box, and does not have
friends of its own. The full story, with the enrolment steps, the laptop's
own web page, lost laptops and restores, is in `laptops.md`. Here is how
to install it and how `bwfd` starts on each system.

On a laptop `bwfd` runs **as you, only for your files**, in "device
mode", with a socket only you can open. If two people share a computer,
each installs and enrols separately, as two devices (see "A shared
computer" below).

### 4.1 Linux

Install the package as in section 3.1. Then, as yourself (not with
`sudo`):

```sh
systemctl --user enable --now bwfd
```

This starts a per-user `bwfd` in device mode now and at every login. It
works with or without a tray. It writes its log to your user journal
(`journalctl --user -u bwfd`). Do not enable the system service
(`systemctl enable bwfd`) on a laptop.

Start the tray from the menu ("bwf") or with `bwf-tray`. In the tray, tick
"Start at login" if you want the icon at login. The tray needs a desktop
that shows StatusNotifierItem icons (see `laptops.md`). It also tells you
when the first backup is done, when backups fail or stop, and when the
box removes the laptop; untick "Notifications" to turn that off. Its "Stop bwf"
runs `systemctl --user stop bwfd` for you, and "Start bwf" starts it
again; `bwfd` also starts again at your next login.

If `bwfd` does not start, `journalctl --user -u bwfd` says why; the usual
reason is that the data directory already belongs to a box ("this data
directory belongs to a box, not a laptop"). A laptop never turns a box's
data into a device. The message says what the folder holds and what to do:
start `bwfd` without `--mode device` if this computer is that box, or stop
bwf, rename the folder (add `-box-old`) and start again for a new, empty
laptop folder (see Troubleshooting).

### 4.2 Windows

Run `bwf-VERSION-windows-amd64.msi`. It installs for your account only,
without administrator rights, into `%LocalAppData%\Programs\bwf\`
(`bwf.exe`, `bwfd.exe`, `bwf-tray.exe` and restic). The installer is
unsigned, so Windows SmartScreen says it is from an unknown publisher:
choose "More info", then "Run anyway", after you have checked the file's
checksum against `SHA256SUMS`.

The installer ticks "Start at login" for you. At each login the tray
starts, and **the tray starts `bwfd`** (hidden, no window) if none is
running, and starts it again if it stops. Quitting the tray leaves `bwfd`
running until you log out. To stop `bwfd`, choose "Stop bwf" in the
tray's menu: it asks `bwfd` to stop, and ends it if it has not stopped
within 30 seconds. The tray then shows "bwf is stopped" and does not start
it again until you choose "Start bwf" (or log in again). `bwfd`'s log is
`%LocalAppData%\bwf\bwfd.log`. The installer adds its folder to your
`PATH`, so `bwf` works in a terminal opened after the install (in one
opened before, run it by its full path in
`%LocalAppData%\Programs\bwf\`). If you untick "Start at login" in the
tray's menu, `bwfd` runs only after you open the tray yourself ("bwf" in
the Start menu).

The package for Windows on Arm is not built; the amd64 program runs there
under Windows' own emulation.

**Upgrading.** Run the new `.msi`, best at a moment when the tray shows
no backup or restore running. The installer first closes the tray and
stops `bwfd` (as "Stop bwf" does; an older `bwfd` is ended at once), so
that Windows can replace the programs. It replaces the old version and
keeps your data and settings. `bwfd`'s state is always written safely, and
the next backup clears what an interrupted one left. The installer starts
nothing afterwards: open "bwf" from the Start menu, or log out and in,
and the tray starts the new `bwfd`. (This stopping has not yet been
tried on a real Windows. If the installer says files are in use, choose
"Stop bwf" and then "Quit tray" in the tray's menu, and run it again.)
An installer of the same version replaces the installed one too; an
older version is refused ("A newer version of bwf is already
installed"): remove the newer one first.

**Removing.** Remove "bwf" in Settings, Apps, Installed apps. As when
upgrading, it first closes the tray and stops `bwfd`. It removes the
programs, the Start menu entry and the start-at-login entry. Your data
stays in
`%LocalAppData%\bwf`; delete that folder yourself if you want it gone,
after removing the laptop on your box (`bwf device revoke "Laptop A"`,
see `laptops.md`).

### 4.3 macOS

The release provides the pieces and scripts to build the installer on a
Mac (`packaging/macos/`, see `building.md`); the installer is unsigned, so
macOS asks you to confirm opening it (System Settings, Privacy & Security,
"Open Anyway"). It installs `bwf.app` in `/Applications` and the commands
`bwf` and `bwfd` in `/usr/local/bin`, and starts the tray for the user who
installed it at each login. Other accounts on the Mac tick "Start at
login" in the tray's menu. As on Windows, **the tray starts `bwfd`**, and
`bwfd`'s log is `~/Library/Application Support/bwf/bwfd.log`. "Stop bwf"
in the tray's menu stops `bwfd` until you choose "Start bwf" (or log in
again), as on Windows.

**Upgrading.** Run the new installer. For the user logged in at the
screen it stops the running tray and `bwfd` and starts the new ones.
Another account that runs bwf at the same time keeps its old `bwfd` until
it logs out and in (or chooses "Stop bwf", then "Start bwf", in its
tray).

**Removing.** In a Terminal, as the user who used bwf:

```
sudo sh /Applications/bwf.app/Contents/Resources/uninstall.sh
```

It stops your tray and `bwfd`, removes `bwf.app`, the commands in
`/usr/local/bin` and the start-at-login entry. Your data stays in
`~/Library/Application Support/bwf`; delete that folder yourself if you
want it gone, after removing the laptop on your box. The macOS installer
and this script have not yet been tried on a real Mac.

**Full Disk Access.** macOS blocks reading Documents, Desktop, Downloads,
Mail and Photos unless you allow it. Open System Settings, Privacy &
Security, Full Disk Access, and add `bwf.app`. An unsigned app may have to
be allowed again after an update. If backups report "operation not
permitted", also add `bwfd`
(`/Applications/bwf.app/Contents/MacOS/bwfd`). Whether the grant to the
app covers the programs it starts has not been tried on a real Mac.

### 4.4 Enrolling

On Box A: `bwf device add "Laptop A"` shows a device code (`bwfdev1:…`)
and returns. The code works once, for 24 hours (`--expires 1h` for
less). On the laptop: choose "Connect to a box…" in the tray and paste
the code, or run `bwf enrol CODE`. The laptop joins at once; there is
nothing to confirm. Keep the code private until it is used: whoever has
it can use it. Box A tells you when a laptop joins (in `bwf status`,
`bwf doctor` and its web pages, for seven days), with "Not yours? Remove
it: bwf device revoke NAME"; a stranger with your code gets only an
empty space of their own on the box, never your data. (A code that
continues an earlier laptop's backups, `--set`, is the one case to
confirm: see `docs/laptops.md`, "A new laptop, a reinstalled laptop, a
new box".) Then choose the
laptop's folders: run `bwf backup` to see the suggested ones and
`bwf backup edit --suggested` to accept them (or choose your own with
`bwf backup edit --source ~/Documents`). Nothing is backed up until you
do. See
`laptops.md` for the details.

### 4.5 A shared computer

Each person gets their own `bwfd`, their own data and their own
enrolment: two devices. A laptop's `bwfd` chooses its own ports when it
makes its data directory, and keeps them: a random free UDP port, and
the first free web address from `127.0.0.1:8420` on. So two people's
`bwfd`s run side by side with nothing to set up, on every system; `bwf
web` and the tray find each one's address. `laptops.md` ("A computer
shared by several people") covers the two cases that need a hand: a web
port that was free when it was chosen but is not now, and laptops set up
with an older version, which keep UDP 41820 and `127.0.0.1:8420`.

## 5. Pairing with a friend

Pairing connects Box A and Box B. One of you makes an **invite**, the
other **accepts** it. The invite is a bearer secret: whoever pastes it
first becomes the partner. Send it over a chat you trust, and then
compare the verification phrase (below).

### 5.1 Box A makes an invite

`--quota` is the space you offer your friend on your box:

```sh
docker exec bwf bwf invite --quota 10G
```

On a package install, use `bwf invite --quota 10G`. The command prints
the invite string (it works once, for 24 hours). Send it to your friend.
Sizes are decimal: `500G` is 500 gigabytes, `1.5T` is allowed, `200GiB`
is binary.

### 5.2 Box B accepts

Your friend runs, on their box, with their own quota (the space they
offer you):

```sh
docker exec -i bwf bwf accept --quota 10G
```

and pastes the invite, presses Enter, then Ctrl-D. (Reading it from
standard input keeps it out of the process list. With a package, `bwf
accept --quota 10G`, same way.) Box B prints "Paired with ..." and
connects. Box A shows the new partner in `bwf status`.

You can do both steps in the web UI too (Friends, then invite or accept).

### 5.3 Compare the verification phrase

Both boxes show the same **six words** ("Verification phrase"). **Call
your friend and read them to each other.** If they differ, someone
interfered with the invite on its way: unpair, and start again over a
different channel. The invite is the root secret of the pairing
(`threat-model.md`).

### 5.4 Wait until connected

```sh
docker exec bwf bwf status
```

shows the partner as connected when the tunnel is up. This usually takes
seconds, and up to a minute or two when both sides sit behind home
routers. If it does not connect, section 9.

### 5.5 What each of you can see

- **Your friend** sees your display name, your box's public key and
  addresses, and the size and timestamps of the repository you keep with
  them, and how many backup sets you keep there (not their names). They
  cannot read your files, your sets' names or your source paths; what they
  store is encrypted before it leaves your box. They can reach only their
  area on your box, nothing else.
- **You** see the same about them.
- **The rendezvous** sees that both boxes exist and when they check in,
  not any content.

Everything is detailed in `threat-model.md`.

## 6. Backup sets

A **backup set** is "these folders, to these friends, on this schedule".
It is kept as a restic repository on your box, and copied to your chosen
friends' boxes. **You always choose the friends**: a set with no friend
stays on your box only and is lost with it.

Create the set (the label is yours; your friends never see it):

```sh
docker exec bwf bwf set create --label Photos --source /srv/photos --to FRIEND
```

Useful options of `bwf set create` (`bwf help` lists all):

- `--source PATH` (repeatable) the folders; in Docker, the paths inside
  the container.
- `--exclude PATTERN` (repeatable) restic exclude patterns.
- `--to FRIEND` (repeatable), `--all-friends` (every friend, present and
  future), or `--home-only`.
- `--every 1d`, `--at 02:30`, `--jitter 30m`: how often, when, with what
  random delay. The default is once a day.
- `--keep-daily N`, `--keep-weekly N`, `--keep-monthly N`,
  `--keep-yearly N`: what is kept. The defaults are 7, 4, 12 and 3.
- `--paused` creates the set stopped.

Change a set later with `bwf set edit Photos ...` (the same options).
`bwf set list` and `bwf set show Photos` show sets.

Start the first backup now:

```sh
docker exec bwf bwf set run Photos
```

Then follow it:

```sh
docker exec bwf bwf status
```

The set's line shows the last run, and a "copy on FRIEND" line shows when
the friend's copy is up to date. While the backup runs, a `progress`
line below it says how far it is: "2.1 GB of 8.4 GB (25%), 1,234 of
5,678 files, about 12 minutes left". `bwf set show Photos` and the set's
page in the web UI show the same line (the page with a bar), and the
tray says "Backing up Photos: 2.1 GB of 8.4 GB". In the first seconds
restic is still counting the files, so the total can grow. Your friend's box now holds your backup,
encrypted, and keeps it for the delete-protection period you and they
chose (the default is 30 days, minimum 7): files you delete from the
backup are held on their box before they are removed for good. See
`bwf hold`.

**The box creates the household key the first time you make a set** and
prints the recovery sheet then (section 8). Do that step at once.

Alerts (a friend unreachable, a backup too old, a quota nearly full, a
mass deletion) reach you by webhook or e-mail when you set them up (`bwf
settings --alert-webhook URL`, or the Settings page), and show in `bwf
alerts`.

## 7. Restoring

A restore writes a snapshot into a **new or empty folder**. You choose
whether to read your own copy or a friend's. After a lost disk, or to
check that a friend's copy is good, restore from the friend:

```sh
docker exec bwf bwf restore Photos --from FRIEND --target /restore/photos --wait
```

`--wait` waits until the files are written. `--snapshot ID` restores an
older backup (see `bwf snapshots Photos --from FRIEND`), `--include PATH`
only part of one. Without `--from`, or with `--from local`, it reads the
copy on your own box. The files land under the target with their full
path: `/restore` in the container is the folder `/srv/bwf-restore` of your
computer (the `-v /srv/bwf-restore:/restore` of section 2.2), so here they
are in `/srv/bwf-restore/photos/srv/photos/...`.

The restored files belong to the container's user 65532, and the folder
`photos` that the restore made can be opened by that user only. On Linux,
take them over with `sudo chown -R "$USER" /srv/bwf-restore/photos`
before you use them (Docker Desktop on a Mac or Windows shows them as
yours already). Each restore needs a new or empty folder: the next one
goes to `/restore/photos-2`, for example. Delete restored folders you no
longer need.

The target may not be inside the data directory `/data` (bwf refuses
that, so that a restore can never overwrite the box's own state). If you
started the box without the `/restore` mount, a restore into `/restore`
still works but stays inside Docker, in an unnamed volume of the
container; copy it out with `docker cp bwf:/restore/photos ./restored`,
then start the box again with the mount (section 2.7 shows how to replace
the container; the volume `bwf-data` keeps the box).

On a package install, write straight to a folder the account `bwf` may
write (section 3.7).

**The drill.** Once in a while restore one small file from a friend into a
temporary folder (`--include`), and open it. A backup you have never
restored is a guess.

For a laptop, the laptop restores from the box: `bwf restore --target
~/restored --wait` (see `laptops.md`).

## 8. The recovery sheet

The household key protects every backup set: it is what lets a new box
read your backups if the old one is gone. It exists only on your box
and on **the recovery sheet**: 42 words. **Anyone who has the sheet can
read all your backups; without it and without your box, you cannot.**

Print it, and keep it away from your home and away from the friend who
holds your data:

```sh
docker exec bwf bwf recovery show
```

(The web UI has a printable page too.) Then confirm that you saved it by
typing four words from it when asked (`bwf recovery confirm` reads them
from standard input, the web UI asks on a page). The box warns until you
do. It never stores or sends the sheet anywhere.

### 8.1 If Box A is lost

1. Set up a new box (section 2 or 3) with the same display name. Do not
   pair it with anybody. (The commands below are written as `bwf ...`;
   in Docker run them as `docker exec -i bwf bwf ...`, or use the alias
   of section 2.6: `recovery import` and `accept` read what you type.)
2. Import the sheet: `bwf recovery import`, then type the 42 words.
3. Call your friend. On their box they run `bwf replace "Box A"`, which
   makes a "replace" invite. Their box can check that you hold the sheet.
4. On the new box: `bwf accept --quota 10G` and paste the invite. Both
   boxes show six words; **compare them by phone**. Your friend confirms
   with `bwf replace "Box A" --confirm`.
5. Your new box takes over the hold settings your old box had asked for,
   brings each backup set's copy home from the friend, and then resumes
   backups. Your friend's own copies, which were on your lost box, are
   uploaded to it again. If a set is missing, `bwf recovery remote-sets`
   lists the sets your friends hold for you and `bwf recovery adopt SET_ID`
   brings one back.

If you cannot import the sheet, your friend can only replace you
"without proof": possible, and then their confirmation and the six words
are the only protection (`threat-model.md`). A stolen box is different:
your friend blocks it at once (`bwf block "Box A"`), then replaces it.

## 9. Troubleshooting

**First, run `bwf doctor`.** It prints a checklist, one line each, OK or
the problem with what to do about it: is `bwfd` running (and which data
folder and socket it uses), is restic found and does it run, are your
friends (on a laptop: the box) reachable and how (your local network, or
the internet over a direct connection; bwf has no relay), did the
rendezvous answer, do the backup folders exist, how old is the last
backup, do the web pages answer, and is there enough free disk space
(a warning below 5 GB or 5 % of the disk, a failure below 1 GB). The
words are OK, TODO (not set up yet; the next line says the next step),
WARN (works, look at it), FAIL (broken) and SKIP (not checked because
`bwfd` is not running). `bwf doctor` exits with status 1 when a line says
FAIL, otherwise 0; `bwf doctor --json` prints it for a program. The same
list is at the top of the web page **Diagnostics**. In Docker: `docker
exec bwf bwf doctor`.

On Windows, after installing the MSI, `scripts\windows-smoke.ps1` runs the
checks of the install itself (the programs, `restic.exe`, the tray, `bwfd`
answering, `bwf doctor`). Run it with `powershell -ExecutionPolicy Bypass
-File scripts\windows-smoke.ps1`. It changes nothing and prints what to do
after a failure.

Then `bwf status` shows each friend's state and a plain
sentence about what is wrong. `bwf diagnose` checks the rendezvous and
your network, explains each friend that is not connected, and lists
recent connection events. In Docker: `docker exec bwf bwf diagnose`.

- **A friend does not connect.** Usually NAT. With both boxes behind
  ordinary home routers it works by itself. Forward UDP 41820 (or the port
  in `bwf status`) from the router to your box. If both homes are behind
  carrier-grade NAT with no IPv6 it cannot work (a deliberate limit: there
  is no relay). A friend's box on your own network connects over that
  network by itself: when the rendezvous sees both boxes at the same
  public address, they tell each other their LAN addresses (in Docker
  with bridge networking, set `--local-endpoint`, section 2.2). If it
  still does not connect, set a manual endpoint with your box's LAN
  address (section 2.2).
- **"permission denied on ... your account may not use this bwfd".** You
  are not in the group `bwf` on a package box: `sudo usermod -aG bwf
  YOUR-LOGIN`, then log out and in. Also check that `ls -l
  /run/bwf/bwfd.sock` shows `srw-rw---- bwf bwf`.
- **"bwfd does not answer", `bwf` finds no socket.** `bwfd` is not
  running: `systemctl status bwfd` (box), `systemctl --user status bwfd`
  (Linux laptop), or open the tray (Windows, macOS). In Docker the
  commands must be `docker exec bwf bwf ...`. If you run `bwfd` with
  `--data` or `--socket`, give `bwf` the same ones.
- **"This data directory belongs to a box, not a laptop" (or the other
  way round).** `bwfd` found a folder of the other kind and changed
  nothing; it exits with status 3. The message names the folder, says what
  it holds ("2 friends and 3 backup sets") and gives both ways out: if
  this computer is that box, start `bwfd` without `--mode device` (on a
  package box: `sudo systemctl start bwfd`); if it is a laptop and you do
  not need that box, stop bwf, rename the folder (for example add
  `-box-old`) and start bwf again. The old folder stays until you delete
  it. A laptop's folder started as a box is the mirror case: start with
  `--mode device`, or rename it.
- **A laptop is stuck at "Connecting to BOX".** `bwf enrol --forget`
  cancels an enrolment in progress (it asks first); on the laptop's web
  page choose "Cancel and start again". Then enter a new device code.
  `bwf enrol --cancel` does the same.
- **A time shows "never" or "not planned".** Nothing is wrong: the thing
  has not happened yet (a set that has not run), or nothing is scheduled.
- **"restic not found" or "restic is too old".** `bwf status` shows which
  restic is used and where it came from. The packages and the image
  bring 0.18.1. With a plain archive, install restic 0.18.0 or newer and
  put it on `PATH`, or set `BWF_RESTIC` to its full path. A restic newer
  than the one bundled (0.19 and up) has not been tried with bwf.
- **Sign-in link refused ("Open bwf" shows the password page).** In
  Docker this always happens: use the password. On a box, the link works
  only in a browser of the same account that asked for it, on the box's
  own machine, within 60 seconds, once. With HTTPS the browser's
  certificate warning may take longer than a minute to click through; try
  again after the browser has remembered the exception.
- **The browser warns about the certificate.** Expected: the box's
  certificate is its own. Compare the fingerprint with `bwf web`, and
  accept it once. Or get a trusted certificate (`bwf web acme`).
- **No admin password yet / lost the setup token.** On the box itself,
  run `bwf web open` (or choose "Open bwf" in the tray): you only choose
  the password. Or `bwf web token` prints the token while no password
  exists. Once a password exists, set a new
  one with `bwf web password` (reads it from standard input), which needs
  the socket, so only an administrator can do it.
- **A backup reports a read error.** The box could not read a file:
  permissions. In Docker, see section 2.2 (`--user`). With the package,
  section 3.6.
- **A restore fails with "read-only file system".** The target is under
  `/home` on a package box. Use a folder like `/srv/restore`
  (section 3.7).
- **A friend's data is full.** The friend's box refuses more data when
  your quota there is used up; ask them to raise it, or delete old
  backups.

**Where the logs are**

| Where | Log |
|---|---|
| Docker | `docker logs bwf` |
| Box package (Linux) | `sudo journalctl -u bwfd` |
| Laptop, Linux | `journalctl --user -u bwfd` |
| Laptop, Windows | `%LocalAppData%\bwf\bwfd.log` |
| Laptop, macOS | `~/Library/Application Support/bwf/bwfd.log` |
| `bwf-tray` | standard error, or the file given with `--log-file` |

Logs never carry invite strings, passwords or keys. Raise detail with
`BWF_LOG_LEVEL=debug` (do not post debug logs publicly without reading
them first: they carry your friends' names and addresses).
