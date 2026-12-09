# 05. Enrol a device (laptop): the laptop's part

**Purpose.** Connect a laptop to its home box with a **device code** the
box made (task 04). The laptop joins as soon as it uses the code. No
confirmation, except for a `--set` code (the box owner confirms).

**Where it runs.** On the laptop, as the user whose files it will back up,
with that user's `bwfd` running in device mode.

- Linux package: `bwf ...` (start the daemon once with `systemctl --user
  enable --now bwfd`)
- Windows / macOS: `bwf ...` (`bwf.exe` on Windows); the tray starts
  `bwfd`
- Archive: `bwf --data DIR ...` with `bwfd --mode device` running

A laptop is never a Docker box here; do not run this on a box (the answer
is a wrong-role error).

## Preconditions: check first (read-only)

```
bwf status --json
bwf doctor --json
bwf enrol status --json
```

- `status --json`: `role` is `"device"`. On a box it is `"box"`: wrong
  machine, stop.
- `doctor --json`: `bwfd` `ok`, `restic` `ok`. A new laptop shows
  `link` `todo` ("Not connected to a box yet"); that is fine and does not
  fail the exit code.
- `enrol status --json`: `state` is one of `none`, `confirm_needed` (the
  answer is not posted yet), `waiting_box` (connecting), `active`
  (enrolled), `revoked`.
  - `none` or `revoked`: go on.
  - `confirm_needed` or `waiting_box`: an enrolment is already in progress.
    Ask the human whether to cancel it (`bwf enrol --cancel`). Do not cancel
    on your own: it may be the right code, still connecting.
  - `active`: already enrolled with `box_name`. To use another box, the
    human must forget this one: `bwf enrol --forget` asks `[y/N]` and the
    laptop stops backing up until enrolled again. Human only.

You need a code from the human: `bwfdev1:...@HOST`. A string that starts
`bwf1:` is a box invite (task 03), not a device code.

## Steps

The best way is that **the human pastes the code into the tray** ("Connect
to a box..." in the bwf tray menu) or into the laptop's web page. Then you
only check the result.

If the human gave you the code to enrol with:

```
bwf enrol "$BWF_CODE"
```

`bwf enrol` takes the code only as an argument (no stdin form): it is
visible in this laptop's process list for a moment. Get the code from the
environment, not from a file, do not echo it, and do not repeat it in a
log. The code is a secret and single-use.

Expected output:

```
Box: BOX NAME
This device is called: NAME
Words: six words (the box shows the same on this device's page)
This device joined BOX NAME and connects by itself within a minute or two. Check with: bwf enrol status
Then choose the folders to back up: run bwf backup to see the suggested folders.
```

The six words are **for information**. Show them to the human, who can
compare them with the box's page (`bwf device show NAME`). Nothing waits
for that comparison, except for a `--set` code (see below).

Check the result. Poll, every 10 seconds, up to about 3 minutes:

```
bwf enrol status --json
bwf status --json
```

- `enrol status --json`: `state` becomes `active`; `box_name`,
  `device_name`, `words`, `awaiting_confirm` (true for a `--set` code).
- `status --json`: `device.link.state` `active`, `device.box.connection`
  `connected`, `device.box.name`, `device.box.last_error`,
  `device.warnings[]`.

`waiting_box` for longer than that means the box is offline or cannot be
reached: the laptop keeps trying until the code would have expired (up to
25 h 10 min). Report it. Do not make a new code on your own.

### A code made with `--set` (continues an earlier laptop's set)

The laptop joins, and `awaiting_confirm` is true. It shows "Waiting for
BOX to confirm this laptop" and runs **no backup** until the box's owner
confirms (`bwf device confirm NAME` on the box, task 04). It learns within
a minute. Tell the human; do not try to confirm from the laptop.

### Then choose folders

Nothing is backed up until folders are chosen: task 07.

## Success criteria

- `enrol status --json` `state: "active"`, `awaiting_confirm` false.
- `status --json` `device.box.connection: "connected"`.
- `doctor --json` has no `fail`.

## Errors and what to do

Messages as the daemon gives them (contracts 29.2). Secrets are never in them.

| Message | Meaning | Do |
|---|---|---|
| `usage: bwf enrol CODE ...` (exit 2) | no code, or two | give exactly one |
| `this is an invite for pairing two boxes, not a device code. Enter it on a box (bwf accept), or ask your box for a device code` (1) | a `bwf1:` string | the right code is `bwfdev1:...`, from task 04 |
| `this is not a device code; it should start with bwfdev1:` (1) | wrong string | ask again |
| `this device code is not valid; check that it was copied completely (...)` (1) | cut or damaged | ask for the code again |
| `this is a device code from an older version of bwf; update bwf on the box, then make a new code there` (1) | old box | report |
| `this device code uses format N, but this version of bwf understands format 1; update bwf on this device` (1) | old laptop | report |
| `device code not found: it may have been used already, cancelled or expired, or a character is wrong; make a new one on the box` (1) | dead code | a new code (task 04) |
| `this device code has already been used, cancelled or has expired` (1) | dead code. If the human did not use it, tell them: someone else may have (the box shows "Not yours?") | a new code |
| `this device is still connecting to BOX ...: to use a new code, cancel that first: bwf enrol --cancel` (1) | one in progress | ask the human |
| `this device is already connected to BOX; to connect it to another box, run bwf enrol --forget first` (1) | enrolled | human decides |
| `This data directory belongs to a box, not a laptop` (the daemon exits 3) | wrong data folder | see `docs/user-guide.md` section 9; report |
| `bwf: bwfd is not running ...` (1) | the laptop's daemon is off | start it (user service or tray); report |
| a wrong-role error | this is a box | stop |

Cancel an enrolment in progress, only when the human agrees: `bwf enrol
--cancel` (no question, ends the attempt). `bwf enrol --forget` asks
`[y/N]` and is human only.

## Idempotent or not

`enrol CODE` is **not** repeatable: the code is single use. After success,
running it again with the same code fails (`already used`). `enrol status`,
`status`, `doctor` are safe to repeat.

## Human-in-the-loop

Carrying the code; comparing the six words (information); `--cancel` of a
connecting attempt; `--forget`; confirming a `--set` laptop (done on the
box); folder choice (task 07).
