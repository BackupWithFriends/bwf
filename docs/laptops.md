# Backing up laptops

A box can back up the laptops of its household, at home and from
anywhere. Each laptop runs `bwfd` in **device mode**: it backs up the
folders you choose to its home box, which keeps the backups and copies
them to your friends' boxes like any other backup set.

This page uses neutral names: the box is "Box A", the laptop "Laptop A".

## What it does, and what it does not

- Laptop A backs up to Box A only. It has no friends of its own, and its
  backups reach friends only as Box A's copies.
- It works at home (directly over the LAN, even without internet) and
  away (through the rendezvous, as boxes find each other).
- Laptop A can add backups and read them back. **It can never delete or
  change a backup on the box**, not even a stolen laptop. Old backups
  are thinned out by Box A itself (by the time each backup *arrived*,
  which the laptop cannot fake).
- The laptop does not store the backup password. It gets it from the
  box, inside the encrypted tunnel, for each run.
- Laptops are managed with the `bwf` command or the web UI. On the box,
  the web UI has a Devices page; on the laptop, `bwfd` serves its own
  pages at `http://127.0.0.1:8420/`, for this computer only (see "The
  laptop's web page" below).
- There are no battery or Wi-Fi rules: backups run on a schedule (daily
  by default) whenever the laptop is on and can reach the box. Open
  files on Windows may be skipped (the run then ends with a warning).
- `bwf-tray` shows the backup status in the system tray (see "The tray
  icon" below).

## Installing on the laptop

Install the package for the laptop's system (docs/user-guide.md says
where the files are and how to check them). Each package holds `bwfd`,
`bwf`, the tray `bwf-tray` and restic, which `bwfd` finds next to itself:
you need not install restic.

- **Linux (`.deb` or `.rpm`):** the same package serves a box and a
  laptop, and installing it starts nothing. On a laptop, start `bwfd` as
  yourself, now and at every login:

  ```sh
  systemctl --user enable --now bwfd
  ```

  It runs `bwfd --mode device` with your data directory
  (`~/.local/share/bwf`); `journalctl --user -u bwfd` shows its log. Do
  not also enable the box service (`sudo systemctl enable bwfd`) on a
  laptop. Start the tray from the menu ("bwf"); its "Start at login"
  starts the tray only, the user service starts `bwfd`.
- **Windows (`.msi`):** installs for your account only, without
  administrator rights, into `%LocalAppData%\Programs\bwf`, adds that
  folder to your `PATH` and starts the tray at login. The tray starts
  `bwfd` when none is running (its output goes to
  `%LocalAppData%\bwf\bwfd.log`). The installer is not signed:
  Windows SmartScreen warns; choose "More info", then "Run anyway".
- **macOS (`.pkg`):** installs `bwf.app` in Applications and the
  commands `bwf` and `bwfd` in `/usr/local/bin`, and starts the tray now
  and at your login. The tray starts `bwfd` when none is running (its
  output goes to `~/Library/Application Support/bwf/bwfd.log`). Give
  `bwf.app` Full Disk Access (System Settings, Privacy & Security) so
  that it can read Documents, Desktop and the other protected folders;
  if backups report "operation not permitted", add `bwfd` there too (in
  `/Applications/bwf.app/Contents/MacOS`).

On Windows and macOS, `bwfd` runs while the tray started it: with "Start
at login" off in the tray, backups run only after you open bwf. Quitting
the tray leaves `bwfd` running. "Stop bwf" in the tray's menu stops it
(it is asked to stop, and ended if it has not within 30 seconds); the
tray then shows "bwf is stopped" and starts it again only when you choose
"Start bwf", or at your next login. On Linux the same items stop and
start the user unit (`systemctl --user stop bwfd`); the tray shows them
only when that unit is installed. A tray that watches a `bwfd` it did not
start and no unit runs (one you started by hand, or a box) has no "Stop
bwf".

**A computer shared by several people:** each person backs up their own
files with their own `bwfd`, enrolled as a separate device. There is
nothing to set up for this: when a laptop's `bwfd` makes its data
directory, it chooses its own ports and keeps them. The UDP port is a
random free one between 49152 and 65535, and the web page gets the first
free address from `127.0.0.1:8420` on (`127.0.0.1:8421` for the second
person, and so on). `bwf web`, `bwf web open` and the tray's "Open bwf"
ask `bwfd` for the address, so nobody needs to know it. `bwf settings`
shows both, and changes them (`--udp-port`, `--web-listen`; they take
effect when `bwfd` starts again).

Two cases need a hand:

- The web port is chosen when the data directory is made, as the first
  one free **at that moment**. If the other person's `bwfd` was not
  running then, both may have chosen `127.0.0.1:8420`, and the one that
  starts second has no web page (its log says the address is in use).
  Give it another one: `bwf settings --web-listen 127.0.0.1:8421`, then
  restart `bwfd` (on Windows and macOS: "Stop bwf", then "Start bwf" in
  the tray; on Linux: `systemctl --user restart bwfd`).
- A laptop set up with an older version of bwf keeps its ports, UDP
  41820 and `127.0.0.1:8420`. If the second person's `bwfd` was set up
  with an older version too, change theirs:
  `bwf settings --udp-port 0 --web-listen 127.0.0.1:8421` (0: a new
  random port at each start), then restart it as above.

### Without a package

You need `bwfd`, `bwf` and restic 0.18.0 or later (the static archives
hold no restic). Start `bwfd` by hand as the user whose files it backs
up (it must be able to read them):

- **Linux and macOS:** `bwfd --mode device` (or set `BWF_MODE=device`).
  The data directory is the usual per-user one (`~/.local/share/bwf` on
  Linux, `~/Library/Application Support/bwf` on macOS).
- **Windows:** `bwfd.exe --mode device` in a terminal of your account.
  The data directory is `%LocalAppData%\bwf`.

restic is found through `BWF_RESTIC` (a full path), next to `bwfd`, or on
`PATH`. `bwf-tray --start-bwfd` starts the `bwfd` next to it when none
answers, as the Windows and macOS packages do.

`--mode` matters only for a new data directory. If you already started
`bwfd` without it, `--mode device` converts the empty box it made into a
device. A box with friends, sets or devices is never converted, and a
device never becomes a box: use another `--data` directory instead.

## Adding Laptop A

1. **On Box A**: `bwf device add "Laptop A"`. Box A shows a device code
   such as
   `bwfdev1:ibaueq2eivdeoscjjjfuytkoj5ifcustkrkvmv2ylfnfwxc5lzpq@rv.backupwithfriends.com`
   and returns. The code works once, for 24 hours (`--expires 1h` for
   less, from 10 minutes). At a terminal it first asks to which friends
   the laptop's backups are copied (names, `all`, or Enter for none);
   nothing is chosen for you. With no friend chosen the backups stay on
   Box A only, and are lost with it, until you add friends with `bwf set
   edit "Laptop A" --to FRIEND`. In a script, pass `--to FRIEND`
   (repeatable), `--all-friends` or `--home-only`. `--quota 200G` gives
   the laptop a storage limit on Box A; without it the laptop gets the
   box's default for new laptops (`bwf settings --device-default-quota
   200G`; none unless you set one). `--wait` stays until the laptop has
   joined and connected.
2. **Send the code to Laptop A** in any way you like: copy and paste it
   in a message to yourself, for example. Keep it private: until it is
   used, whoever has it can use it.
3. **On Laptop A**: choose **Connect to a box…** in the tray and paste
   the code, or run `bwf enrol CODE`. Laptop A joins Box A at once and
   connects as soon as Box A is online, usually within a minute. There
   is nothing to confirm on either side.

Both machines show the same **six words** (on the laptop after `bwf
enrol`, on the box in `bwf device show "Laptop A"` and on the laptop's
page). They are for information: they are computed from the two
machines' keys, so they match when Box A and Laptop A are really talking
to each other.

**If someone else uses your code.** Box A tells you whenever a laptop
joins: `bwf status`, `bwf doctor` and the box's web pages show "Laptop A
(windows/amd64) connected on DATE. Not yours? Remove it: bwf device
revoke "Laptop A"" for seven days, or until you hide it (`bwf device
dismiss "Laptop A"`, or "It is mine: hide this" on the web page). Your
own laptop's attempt then fails (the code was used already). A stranger who used
your code gets only an empty backup space of their own on Box A, up to
the laptop's storage limit, and nothing of yours. Revoke it and make a
new code. A code that continues an earlier laptop's set (`--set`) is different:
that laptop gets nothing from the set until you confirm it on Box A (see
"A new laptop, a reinstalled laptop, a new box" below).

**With the web UI instead of the command line:** on Box A open Devices,
"Add a device" (tick the friends that get copies, none are ticked for
you; the storage limit is filled in with the box's default; choose how
long the code works, 24 hours or 1 hour). The page shows the code once;
the next page shows when the laptop has joined. On Laptop A choose
**Connect to a box…** in the tray (or open its own web page, next
section): it starts with "Connect this device to your box", where you
paste the code, then check the suggested folders (see "Choosing folders
and the schedule").

## The laptop's web page

`bwfd` in device mode serves its own pages at `http://127.0.0.1:8420/`,
or the next free port when another `bwfd` on the computer already has
that one (the address is in its log and in `bwf web`). It listens on this
computer only, so it uses plain HTTP: there is no certificate and no
browser warning. Its address can be another port on `127.0.0.1` or
`[::1]` (`bwf settings --web-listen 127.0.0.1:8421`, or `off`), never a
network address.

If you really need the laptop's pages from another computer, start
`bwfd --mode device --web 0.0.0.0:8420 --web-allow-remote`: it then
uses HTTPS with a certificate it made itself (the browser warns once;
`bwf web` shows the fingerprint to compare) and logs a warning at every
start. The flag is not stored, and it changes nothing with a
`127.0.0.1` or `[::1]` address: the pages then stay plain HTTP on this
computer, and `bwf web` does not warn.

A storage limit shown in a form field of the box's web pages (adding a
device, a device's page, Settings) is written exactly, for example
`1 GiB` or `1.25 TB`, so saving the form unchanged keeps the limit.

One thing to know about plain HTTP on this computer: browsers send the
laptop's sign-in cookie to every page served from `localhost` or
`127.0.0.1`, whatever the port. Sign out when you are done, and do not
use the same browser for local web servers you do not trust.

**The first time**, choose **Open bwf** in the tray (or run
`bwf web open`), then choose an admin password. No setup token is
needed: only your account can ask `bwfd` for that link. The password
keeps other accounts on a shared computer out: the restore page writes
files where it is told. If you open the page some other way (by typing
its address, say), it asks for the one-time setup token from the log (or
from `bwf web token`) and a password, as on a box. Then the pages are:

- **Home:** the box and its connection, the last backup, the next one,
  "Back up now", and what the box holds (size, copies on friends).
  While a backup runs it shows how far it is, for example "2.1 GB of
  8.4 GB (25%), 1,234 of 5,678 files, about 12 minutes left", with a
  bar. While the backup waits for the box it says so: "Waiting for Home:
  not reachable since today at 08:50. The backup starts as soon as it
  is." The page reloads by itself in both cases.
- **Backup:** folders, what to leave out, the schedule, pause.
- **History:** the last 50 runs.
- **Snapshots:** each backup on the box; open one to browse its folders,
  tick files or folders and restore them into a folder of this computer.
- **Settings:** "Forget this box", the UDP port, the web address and the
  admin password.

## The tray icon (bwf-tray)

`bwf-tray` puts an icon in the system tray (the notification area on
Windows, the menu bar on macOS) that says whether the laptop's backups
work. Start it as the same user as `bwfd`: `bwf-tray`, with `--data DIR`
or `--socket PATH` when you give them to `bwf` too (it reads
`BWF_DATA` and `BWF_SOCKET` the same way). `--log-file PATH` keeps its
log in a file. It talks only to the local `bwfd`, over the same socket
as `bwf`; it listens on nothing. Only one runs per `bwfd`: a second
start exits at once.

The icon has four states, which differ by shape as well as by colour:

- **green tick:** backups are up to date (or none has run yet);
- **blue arrow:** a backup is running;
- **yellow "!":** something needs a look: backups are paused, there are
  warnings, or the laptop is still being connected to its box;
- **red "×":** backups do not work: the last one failed, the laptop is
  not connected to a box (or was removed), or `bwfd` is not running.

The tooltip says the same in words. The menu shows the state, the last
backup ("today at 14:05"), the next one, the box's connection and the
warnings, then the next step you need. Each of these opens a page of
the laptop's web UI already signed in, as "Open bwf" does below (on
first run, the page first asks you to choose a password):

- **Connect to a box…** shows while the laptop is not connected to a
  box. It opens the step where you paste the code from your box. It is
  the first item of the menu.
- **Connecting to BOX…** shows while the laptop has used its code and
  is not connected yet. It opens the same step, which says so (and has
  "Cancel and start again").
- **Choose folders…** shows once the laptop is connected but no folder
  is chosen. It opens the folder step, filled in with suggested folders.
  Nothing is backed up until you save.
- **Restore files…** shows once the laptop is connected. It opens the
  list of backups, where you pick files to bring back. If the box is
  out of reach the page says so. While `bwfd` does not answer, the item
  stays in the menu but cannot be chosen.

After a laptop is removed from its box, none of these show: "Open bwf"
says what to do. The other items:

- **Back up now** starts a backup (if the box is out of reach it starts
  when the box is back);
- **Pause backups** / **Resume backups** stops or restarts the schedule
  ("Back up now" still works while paused);
- **Open bwf** opens the laptop's web page **already signed in**: the
  tray asks `bwfd` for a one-time sign-in link and opens it in your
  default browser. The link works once, for one minute, and only from
  this computer; on Linux also only in a browser of the account that
  asked for it (yours, when you click Open bwf).
  (On macOS and Windows another account on the computer could use the
  link if it got hold of it: those systems are relied on to hide one
  account's programs and their arguments from another, which has not
  been checked.) Otherwise you get the password page. Before the first
  password is set, the link leads to a page where you only choose the
  password; that page works for 10 minutes;
- **Notifications** (a tick, on by default) lets the tray tell you about
  a few changes outside its menu (see "Notifications" below);
- **Start at login** (a tick) starts `bwf-tray` when you log in. It is
  off until you tick it. The entry names the socket the tray uses now
  (found from `--socket`, `--data`, `BWF_SOCKET` or `BWF_DATA`) when it
  is not the usual one, since a login has none of your shell's
  variables. It is kept in
  `~/.config/autostart/bwf-tray.desktop` on Linux (a desktop's own
  "disable" switch is respected), in
  `~/Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist` on
  macOS, and as the `bwf-tray` value of
  `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` on Windows.
  macOS's Login Items list and Task Manager's Startup tab are not read
  back by the tick;
- **Stop bwf** / **Start bwf**, where the tray manages `bwfd`: the
  `bwfd` it starts (Windows and macOS) or the systemd user unit (Linux).
  "Stop bwf" stops `bwfd` (asked to stop, ended after 30 seconds if it
  has not; ended at once if it does not answer at all); the tray then says "bwf is stopped: no backups run" and does
  not start it again until you choose "Start bwf";
- **Quit tray** closes the icon only. **`bwfd` keeps running** and keeps
  backing up.

**While a backup runs**, the menu's first line says how much is done,
for example "Backing up: 2.1 GB of 8.4 GB", and the line below it the
files and the time left: "1,234 of 5,678 files, about 12 minutes left".
In the first seconds restic is still counting the files, so the total
can grow ("Backing up: 2.1 GB so far"). A backup that ends within a
second or two only shows "Backing up now". **While the box is out of
reach**, the menu says "Waiting for BOX" and below it "BOX not
reachable since today at 08:50" (or "BOX has not been reachable yet").
The backup starts by itself when the box is back.

**Notifications.** On a laptop the tray tells you only about the
changes that matter, each once:

- **First backup done:** the first backup reached the box;
- **Backup failed:** a backup failed, or bwf cannot back up at all. You
  are told once when it starts failing, not at every try; after a good
  backup the next failure is told again;
- **No backup for 3 days:** nothing reached the box for 3 days while
  backups are on (not while paused, and not before you chose folders).
  You are told once; the next time needs a new backup first;
- **Removed from BOX:** the box no longer takes this laptop's backups.

Untick **Notifications** in the menu to turn them off. To change it, or
the number of days, from a terminal (no tray is shown; a running tray
picks it up within half a minute):

```sh
bwf-tray --notifications off
bwf-tray --notify-after-days 7      # 1 to 365, default 3
```

Give the same `--data` or `--socket` as to the tray when it uses
another `bwfd`. The setting is kept in a small file of the tray's own,
`bwf/tray-….json` under your configuration folder (`~/.config` on
Linux, `~/Library/Application Support` on macOS, `%AppData%` on
Windows). It also remembers what you were already told, so a restart
does not tell you again. A tray started for the first time does not
tell you old news either.

Where they appear: on **Windows** as a notification from the tray icon.
On **macOS** they show as
coming from "Script Editor", because bwf is not yet a signed app that
can post its own. On **Linux** they need the desktop's notification
service, which GNOME, KDE Plasma, Xfce and most others have; without
one the tray logs "cannot show a notification" and goes on.

On a box, `bwf-tray` shows the box's status (its sets, friends, warnings
and alerts) and "Open bwf", without "Back up now" or "Pause": a box has
several sets, which its web pages manage.

`bwf web open` does what "Open bwf" does from a terminal: it opens the
web page signed in, without printing the link. Give it a page to open
that page: `bwf web open /snapshots`.

**Linux:** the icon needs a tray that speaks StatusNotifierItem: KDE
Plasma, Xfce and most others have one; on GNOME install the
"AppIndicator and KStatusNotifierItem Support" extension (Ubuntu has it
on). Without one, `bwf-tray` runs but shows nothing. It also needs the
desktop's D-Bus session bus: started where there is none (a text
console, or an SSH login on a system without a per-user bus) it prints "bwf-tray needs a desktop session (no D-Bus session
bus)" and exits 1, so that a start from the desktop later is not turned
away as already running.

**Building it:** on Linux and Windows `bwf-tray` builds like `bwf`
(`CGO_ENABLED=0 go build ./cmd/bwf-tray`); on Windows add
`-ldflags=-H=windowsgui` so that it opens no console window. On macOS it
needs cgo and must be built on a Mac with the Xcode command line tools
(`xcode-select --install`, then `CGO_ENABLED=1 go build ./cmd/bwf-tray`);
a copy built elsewhere for macOS only prints how to build it.

## If something goes wrong

**First, run `bwf doctor`.** It checks, in order, whether `bwfd` runs
(and which folder and socket it uses), whether restic is found and runs,
whether the laptop is connected to its box and how the box is reached
(your local network, or the internet; bwf connects directly, there is no
relay server in between), whether the rendezvous answered, whether the
chosen folders exist, how old the last backup is, whether the web page
answers, and how much disk space is free. Each line starts with a word:

| Word | Meaning |
|---|---|
| OK | It works. |
| TODO | Not set up yet (a new laptop, no folders). The next line says what to do next. |
| WARN | It works, but look at it. |
| FAIL | It is broken. The next line says what to do. |
| SKIP | Not checked, because `bwfd` is not running. |

```
bwf doctor: this laptop (data folder C:\Users\you\AppData\Local\bwf)
  OK    bwfd is running (data folder C:\Users\you\AppData\Local\bwf)
  OK    restic 0.18.1 (bundled) at C:\Program Files\bwf\restic.exe
  TODO  Not connected to a box yet
        Next: ask your box for a device code, then run: bwf enrol CODE
```

`bwf doctor` exits with status 1 when a line says FAIL, and 0 otherwise
(TODO and WARN are not failures; a new laptop gives 0). `bwf doctor --json`
prints the same for a program to read. If `bwfd` does not run, `bwf
doctor` says why where it can (the last lines `bwfd` wrote when it
stopped) and how to start it. The same list, without the two lines about
`bwfd` and the web page, is at the top of the web page **Diagnostics**.

**Check a Windows install.** After you install the MSI, a short script
checks that everything is in place: the install folder, `restic.exe`, the
tray, `bwfd` answering, and `bwf doctor`. It changes nothing. From a copy
of the repository, in PowerShell:

```
powershell -ExecutionPolicy Bypass -File scripts\windows-smoke.ps1
```

It prints OK, FAIL or INFO for each check, and what to do after a FAIL.

**The tray says what is wrong, not only that something is.** Under the
red headline it gives a reason and where to look:

- "**bwfd is not running**": nothing listens on `bwfd`'s socket. Where the
  tray manages `bwfd` (Windows, macOS, and the Linux user service) it
  starts it again by itself, or choose **Start bwf**. Otherwise start
  `bwfd`.
- "**bwfd stopped**": the tray started `bwfd` and it ended. The line under
  the headline is the reason `bwfd` gave, for example that a port is in
  use. The tray tries again after a while.
- "**bwf cannot start**": `bwfd` cannot run here and starting it again
  will not help (see "belongs to a box" below), or `bwfd` is not
  installed next to `bwf-tray`: install bwf again. After you fix the
  cause, choose **Start bwf**.
- "**bwfd runs but does not answer**": it may be busy or stuck. Choose
  **Stop bwf**, then **Start bwf**. "Stop bwf" ends a stuck `bwfd` that
  the tray started (or, on Linux, the unit's). If the menu offers only
  "Start bwf", that `bwfd` was started some other way: end `bwfd` in
  Task Manager (Windows) or Activity Monitor (macOS), and the tray
  starts it again.
- "**bwf may not use this bwfd**": this account may not open its socket.

The last line of the menu says where the log is:

| Where | The log |
|---|---|
| Linux (user service) | `journalctl --user -u bwfd` |
| Windows | `%LocalAppData%\bwf\bwfd.log` |
| macOS | `~/Library/Application Support/bwf/bwfd.log` |

**"This data directory belongs to a box, not a laptop".** `bwfd` was
started as a laptop (`--mode device`), but its folder holds a box. The
message says what the folder holds, for example "2 friends and 3 backup
sets". Nothing was changed. Choose one:

- If this computer *is* that box, start `bwfd` without `--mode device`
  (on a box installed from a package: `sudo systemctl start bwfd`).
- If this computer is a laptop and you do not need that box, stop bwf,
  rename the folder the message names (for example add `-box-old` to its
  name), then start bwf again. bwf makes a new, empty folder for the
  laptop. The old folder stays until you delete it.

The other way round ("belongs to a laptop, not a box") means a box
service was pointed at a laptop's folder: start `bwfd` with `--mode
device` (the tray and the user service do), or rename the folder.
`bwfd` exits with status 3 for both, and the tray then stops starting it
until you choose **Start bwf**.

**Connecting is stuck.** The laptop stays at "Connecting to BOX" until
the box is online and reads its answer; a box that was off when you
entered the code still takes the laptop when it starts again, until the
code would have expired. If the box's owner cancelled the code, or the
box could not add the laptop, it never connects. There is one way out.
On the laptop's web page, at "Connect this device to your box", choose
**Cancel and start again**, then enter a new code from the box (also
under Settings, "Cancel connecting to BOX"). At a terminal: `bwf enrol
--forget` asks "This device is still connecting to BOX. Cancel it?" and
ends the attempt (`bwf enrol --cancel` does the same). Typing a new code
with `bwf enrol CODE` while an attempt is in progress offers to cancel
the old one first.

**A time that never happened** is shown as "never" (for example "last run:
never" for a set that has not run), not as a date.

## Choosing folders and the schedule

**Suggested folders.** A new laptop has no folders yet, and nothing is
backed up until you say so. The web page's folder step (and `bwf backup`
in a terminal) suggests what most people want:

- **Windows:** Documents, Desktop and Pictures. bwf asks Windows where
  they are, so it finds them when OneDrive's "folder backup" moved them.
  A folder that does not exist is left out.
- **macOS:** `~/Documents`, `~/Desktop` and `~/Pictures`.
- **Linux:** your home folder, without caches and the trash.

On every system the suggestion leaves out caches and the trash (for
example `~/.cache`, and the Flatpak and Snap caches on Linux). Change the
list as you like, then choose "Save and back up now". In a terminal:

```
bwf backup                  # shows the suggested folders
bwf backup edit --suggested # back them up now (your confirmation)
```

On macOS, the first backup of Desktop, Documents and Pictures makes the
system ask for permission for bwf: allow it. If you do not, those folders
are skipped, with a warning.

To choose other folders, on Laptop A:

```
bwf backup edit --source ~/Documents --source ~/Pictures
bwf backup edit --exclude '*.tmp' --every 24h --window 22:00-01:30
bwf backup            # what is backed up, when, the last run, the box's view
bwf backup now --wait # back up now
bwf backup history    # the last 50 runs
```

Folders and the schedule are set **only on the laptop**: Box A cannot
choose which files a laptop sends. The default schedule is once a day,
starting within an hour of a random time between 10:00 and 15:59. You
can choose the window the backup starts in, up to 12 hours long and
past midnight if you like (`--window 22:00-01:30`, or "Start between
... and ..." on the Backup page); `--at` and `--jitter` still work. A
laptop that was off or asleep during its window backs up once when it
is on again. A backup that cannot reach the box waits for it.

`bwf backup` and `bwf status` show a running backup's `progress` line,
and while it waits for the box a `waiting` line: "for Home since
2026-12-08 09:00 CET (Home not reachable since 2026-12-08 08:50 CET)".
`bwf backup now --wait` prints the progress about every 10 seconds while
it follows the backup in a terminal.

## Backing up from away

Away from home, Laptop A and Box A find each other through the
rendezvous. When both are behind ordinary home or hotel routers this
takes up to about a minute after the laptop wakes up or changes network,
because Box A checks for its laptops' new addresses every 30 to 60
seconds. A port forward on the home router (UDP port 41820, or the one in
Box A's `bwf settings`, to Box A) makes it a matter of seconds.

If Box A runs in Docker with bridge networking, tell it its LAN address
for laptops (and for friends' boxes on the same network): `bwf settings --local-endpoint 192.168.1.20:41820`.

## Restoring files

On Laptop A, while it is connected to Box A:

```
bwf snapshots                                   # the laptop's backups on the box
bwf ls latest ~/Documents                       # one folder of a backup
bwf restore --target ~/restored --include ~/Documents/report.odt --wait
```

The target must be a new or empty folder. Box A's owner can also restore
the laptop's backups on the box (`bwf restore "Laptop A" --target ...`),
from the box or from a friend's copy.

## When a laptop is lost or stolen

**Remove it from the box at once:** `bwf device revoke "Laptop A"`. From then on the laptop cannot connect,
read or add anything; its backups stay on Box A as the set "Laptop A",
which you can restore from, keep or delete. While you keep it, Box A
goes on thinning out its old backups and checking it, and goes on
copying it to friends.

Until you remove it, whoever has the laptop and can read its disk can
read the laptop's backup history on the box, **including files you had
deleted from the laptop**, and can add junk backups. They can never
delete or change your existing backups. Use full-disk encryption on
laptops (FileVault, BitLocker, LUKS): then a thief cannot read the
laptop's disk at all.

To limit how much a laptop can add, give it a storage limit on the box
(`bwf device edit "Laptop A" --quota 200G`, or a default for new laptops
with `bwf settings --device-default-quota 200G`) or cap all laptops
together (`bwf settings --device-cap 1T`). There is no practical limit
on the number of laptops per box (up to 1024 laptops' backup sets).

When a laptop reaches its limit, its backup fails and the laptop says
so in plain words, for example "Box A has no more space for this laptop:
its storage limit there is 200 GB and 199.8 GB is used. Ask Box A's
owner to raise it." (`bwf backup` and the laptop's Home page show it as
a warning). It goes away when the owner raises the limit and a backup
succeeds.

## Alerts

Box A raises the alert `device_backup_old` when a laptop has not backed
up for 7 days (`bwf settings --alert-device-backup-old 14`, or per
laptop with `bwf device edit "Laptop A" --backup-old-days 3|off`). It is
sent like the box's other alerts (webhook, e-mail). The laptop itself
shows warnings in `bwf status` and `bwf backup`.

If Box A reports snapshots whose time "does not match when they reached
the box", the laptop's clock is probably wrong. Such backups are kept
and never thinned out. If the laptop was stolen, revoke it.

## A new laptop, a reinstalled laptop, a new box

- **A lost or stolen laptop replaced, a reinstalled laptop, or a laptop
  removed by mistake:** revoke the old one if it is still listed
  (`bwf device revoke "Laptop A"`). On the box,
  `bwf device add "Laptop A" --set "Laptop A"` makes a code that
  continues the old set. On the new laptop, `bwf enrol --forget` (if it
  was enrolled), then `bwf enrol CODE`. The laptop joins but shows
  "Waiting for Box A to confirm this laptop" and backs up nothing yet.
  Then confirm it on Box A: `bwf device confirm "Laptop A"` (it shows the
  six words; check the laptop shows the same and answer `y`), or Confirm
  on the laptop's page in Box A's web page, with the admin password.
  Once confirmed it can restore the old backups and its backups continue
  the set. Not yours? `bwf device revoke "Laptop A"`. Unconfirmed, it is
  removed after seven days; the set stays and you can make a new code.
- **Moving Box A to new hardware:** copy its data directory **with the
  files' times** (`cp -a` or `rsync -a`, not `cp -r`). Without them every
  laptop backup looks as if it arrived on the day of the copy; nothing is
  lost, but old backups are no longer thinned out until you delete them.
- **Box A lost:** recover it with the household sheet onto a new box,
  adopt the laptop's set from a friend's copy (it is recognised as a
  laptop's set), bring it home, then enrol the laptop again with `--set`.
