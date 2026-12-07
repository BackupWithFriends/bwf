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
  pages at `https://127.0.0.1:8420/`, for this computer only (see "The
  laptop's web page" below).
- There is no tray icon yet, and no battery or Wi-Fi rules: backups run
  on a schedule (daily by default) whenever the laptop is on and can
  reach the box. Open files on Windows may be skipped (the run then
  ends with a warning).

## Installing on the laptop

You need `bwfd`, `bwf` and restic 0.18.0 or later on the laptop. Until
installers exist, start `bwfd` by hand as the user whose files it backs
up (it must be able to read them):

- **Linux and macOS:** `bwfd --mode device` (or set `BWF_MODE=device`).
  The data directory is the usual per-user one (`~/.local/share/bwf` on
  Linux, `~/Library/Application Support/bwf` on macOS).
- **Windows:** `bwfd.exe --mode device` in a terminal of your account.
  The data directory is `%LocalAppData%\bwf`.

restic is found through `BWF_RESTIC` (a full path) or on `PATH`.

`--mode` matters only for a new data directory. If you already started
`bwfd` without it, `--mode device` converts the empty box it made into a
device. A box with friends, sets or devices is never converted, and a
device never becomes a box: use another `--data` directory instead.

## Adding Laptop A

1. **On Box A**: `bwf device add "Laptop A"`. Box A shows a device code such as `k7qpm-x2rta`. It is
   valid for 15 minutes and only once. By default the laptop's backups
   are copied to every friend; `--home-only` keeps them on Box A only
   (they are then lost with the box), `--to FRIEND` chooses friends.
2. **On Laptop A**: `bwf enrol k7qpm-x2rta`. Laptop A shows the box's
   name, its own name and **six words**.
3. **Compare the six words on both screens.** Box A shows six words too,
   as soon as the laptop answered. Confirm on the laptop only if they
   are exactly the same, then confirm on the box (`y` at the prompt of
   `bwf device add`, or `bwf device confirm "Laptop A"`).

**Why compare the words?** Anyone who sees the code within its 15
minutes (over your shoulder, in a chat, or a dishonest rendezvous after
a very expensive search) could answer it first with their own computer.
They would then see different words. The words are computed from the
two machines' keys, so they match only when Box A and Laptop A are
really talking to each other. If they differ, decline on the box and
make a new code.

After both confirmations Laptop A connects to Box A and stays connected
while it can.

**With the web UI instead of the command line:** on Box A open Devices,
"Add a device"; the page shows the code once, and the next page shows
the six words when the laptop has answered, with the box to tick and
your admin password to confirm. On Laptop A open its own web page (next
section): it starts with "Connect this device to your box", where you
type the code, compare the words ("They match"), then choose the
folders.

## The laptop's web page

`bwfd` in device mode serves its own pages at `https://127.0.0.1:8420/`
(the address is in its log and in `bwf web`). It listens on this
computer only. The browser warns once about the certificate, which bwf
made itself; `bwf web` shows its fingerprint to compare.

The first visit asks for the one-time setup token from the log (or from
`bwf web token`) and an admin password, as on a box. This keeps other
accounts on a shared computer out: the restore page writes files where
it is told. Then the pages are:

- **Home:** the box and its connection, the last backup, the next one,
  "Back up now", and what the box holds (size, copies on friends).
- **Backup:** folders, what to leave out, the schedule, pause.
- **History:** the last 50 runs.
- **Snapshots:** each backup on the box; open one to browse its folders,
  tick files or folders and restore them into a folder of this computer.
- **Settings:** "Forget this box", the UDP port, the web address and the
  admin password.

## Choosing folders and the schedule

On Laptop A:

```
bwf backup edit --source ~/Documents --source ~/Pictures
bwf backup edit --exclude '*.tmp' --every 24h --at 12:30 --jitter 1h
bwf backup            # what is backed up, when, the last run, the box's view
bwf backup now --wait # back up now
bwf backup history    # the last 50 runs
```

Folders and the schedule are set **only on the laptop**: Box A cannot
choose which files a laptop sends. The default schedule is once a day at
a random time between 10:00 and 15:59, within an hour. A laptop that was
off or asleep at its time backs up once when it is on again. A backup
that cannot reach the box waits for it.

## Backing up from away

Away from home, Laptop A and Box A find each other through the
rendezvous. When both are behind ordinary home or hotel routers this
takes up to about a minute after the laptop wakes up or changes network,
because Box A checks for its laptops' new addresses every 30 to 60
seconds. A port forward on the home router (UDP port 41820, or the one in
`bwf settings`, to Box A) makes it a matter of seconds.

If Box A runs in Docker with bridge networking, tell it its LAN address
for laptops: `bwf settings --local-endpoint 192.168.1.20:41820`.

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

To limit how much a laptop can add, give it a quota on the box
(`bwf device edit "Laptop A" --quota 200G`) or cap all devices together
(`bwf settings --device-cap 1T`).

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

- **Reinstalled laptop or a laptop removed by mistake:** on the box,
  `bwf device add "Laptop A" --set "Laptop A"` continues the old set;
  on the laptop, `bwf enrol --forget` (if it was enrolled), then
  `bwf enrol CODE`.
- **Moving Box A to new hardware:** copy its data directory **with the
  files' times** (`cp -a` or `rsync -a`, not `cp -r`). Without them every
  laptop backup looks as if it arrived on the day of the copy; nothing is
  lost, but old backups are no longer thinned out until you delete them.
- **Box A lost:** recover it with the household sheet onto a new box,
  adopt the laptop's set from a friend's copy (it is recognised as a
  laptop's set), bring it home, then enrol the laptop again with `--set`.
