# 05. Connect a client: the client's part

**Purpose.** Connect a client to its home server with a **connection code** the
server made (task 04). The client joins as soon as it uses the code. No
confirmation, except for a `--set` code (the server owner confirms).

**Where it runs.** On the client, as the user whose files it will back up,
with that user's `bwfd` running in client mode.

- Linux package: `bwf ...` (start the daemon once with `systemctl --user
  enable --now bwfd`)
- Windows / macOS: `bwf ...` (`bwf.exe` on Windows); the tray starts
  `bwfd`
- Archive: `bwf --data DIR ...` with `bwfd --mode client` running
- All-users install (Windows `-system.msi`, macOS `-system.pkg`): one
  client for the whole computer; `bwf ...` from an administrator's
  account (anyone else gets `admin_only`). A new one is an empty server
  until it is made a client: see the preconditions.

A client never runs in Docker; do not run this on a server (the answer
is a wrong-role error).

## Preconditions: check first (read-only)

```
bwf status --json
bwf doctor --json
bwf connect status --json
```

- `status --json`: `role` is `"device"`. On a server it is `"box"`: wrong
  machine, stop. Except `"box"` with `role_choice` `true`: a new
  all-users install that may still become a client. Ask the human
  whether this computer is a client (one-way: a client never becomes a
  server). If yes: `bwf service role client`, then repeat `bwf status
  --json` until it answers with `role` `"device"` (bwfd restarts, a few
  seconds; errors meanwhile are expected), and go on.
- `doctor --json`: `bwfd` `ok`, `restic` `ok`. A new client shows
  `link` `todo` ("Not connected to a server yet"); that is fine and does not
  fail the exit code.
- `connect status --json`: on a client that was never connected it exits 1
  with `bwf: this computer is not connected with a server (bwf connect
  CODE)`: go on. Otherwise `state` is one of `confirm_needed` (the answer
  is not posted yet), `waiting_box` (connecting), `active` (connected),
  `revoked` (the server removed this client).
  - Not connected, or `revoked`: go on.
  - `confirm_needed` or `waiting_box`: a connection is already in progress.
    Ask the human whether to cancel it (`bwf connect --cancel`). Do not cancel
    on your own: it may be the right code, still connecting.
  - `active`: already connected with `box_name`. To use another server, the
    human must forget this one: `bwf connect --forget` asks `[y/N]` and the
    client stops backing up until connected again. Human only.

You need a code from the human: `bwfdev1:...@HOST`. A string that starts
`bwf1:` is an invite for pairing two servers (task 03), not a connection code.

## Steps

The best way is that **the human pastes the code into the tray** ("Connect
to a server..." in the bwf tray menu) or into the client's web page. Then you
only check the result.

If the human gave you the code to connect with:

```
printf '%s' "$BWF_CODE" | bwf connect -
```

`bwf connect -` reads the code from standard input (as does `bwf connect`
with no argument when stdin is not a terminal), so it is not in the process
list. Get the code from the environment, not from a file, do not echo it,
and do not repeat it in a log. The code is a secret and single-use.

Expected output:

```
Server: SERVER NAME
This computer is called: NAME
Words: six words (the server shows the same on this computer's page)
This computer joined SERVER NAME and connects by itself within a minute or two. Check with: bwf connect status
Then choose the folders to back up: run bwf backup to see the suggested folders.
```

The six words are **for information**. Show them to the human, who can
compare them with the server's page (`bwf client show NAME`). Nothing waits
for that comparison, except for a `--set` code (see below).

Check the result. Poll, every 10 seconds, up to about 3 minutes:

```
bwf connect status --json
bwf status --json
```

- `connect status --json`: `state` becomes `active`; `box_name`,
  `device_name`, `words`, `awaiting_confirm` (true for a `--set` code).
- `status --json`: `device.link.state` `active`, `device.box.connection`
  `connected`, `device.box.name`, `device.box.last_error`,
  `device.warnings[]`.

`waiting_box` for longer than that means the server is offline or cannot be
reached: the client keeps trying until the code would have expired (up to
25 h 10 min). Report it. Do not make a new code on your own.

### A code made with `--set` (continues an earlier client's set)

The client joins, and `awaiting_confirm` is true. It shows "Waiting for
SERVER to confirm this computer" and runs **no backup** until the server's owner
confirms (`bwf client confirm NAME` on the server, task 04). It learns within
a few minutes (it asks every minute; 2 to 4 minutes were seen). Tell the human; do not try to confirm from the client.

### Then choose folders

Nothing is backed up until folders are chosen: task 07.

## Success criteria

- `connect status --json` `state: "active"`, `awaiting_confirm` false.
- `status --json` `device.box.connection: "connected"`.
- `doctor --json` has no `fail`.

## Errors and what to do

Messages as the daemon gives them (contracts 29.2). Secrets are never in them.

| Message | Meaning | Do |
|---|---|---|
| `usage: bwf connect CODE\|- ...` (exit 2) | no code at a terminal, or two | give exactly one, or `-` and the code on stdin |
| `this is an invite for pairing two servers, not a connection code. Enter it on a server (bwf accept), or ask your server for a connection code (Clients, Add a client)` (1) | a `bwf1:` string | the right code is `bwfdev1:...`, from task 04 |
| `this is not a connection code; it should start with bwfdev1:` (1) | wrong string | ask again |
| `this connection code is not valid; check that it was copied completely` (1) | cut or damaged | ask for the code again |
| `this is a connection code from an older version of bwf; update bwf on the server, then make a new code there` (1) | old server | report |
| `this connection code uses format N, but this version of bwf understands format 1; update bwf on this computer` (1) | old client | report |
| `connection code not found: it may have been used already, cancelled or expired, or a character is wrong; make a new one on the server` (1) | dead code | a new code (task 04) |
| `this connection code has already been used, cancelled or has expired` (1) | dead code. If the human did not use it, tell them: someone else may have (the server shows "Not yours?") | a new code |
| `this computer is still connecting to SERVER (since ...): to use a new code, cancel that first: bwf connect --cancel, or Cancel and start again in bwf` (1) | one in progress | ask the human |
| `this computer is already connected to SERVER; to connect it to another server, run bwf connect --forget first` (1) | connected | human decides |
| `this data directory belongs to a server, not a client` (the daemon exits 3) | wrong data folder | see `docs/user-guide.md` section 9; report |
| `bwf: bwfd is not running ...` (1) | the client's daemon is off | start it (user service or tray); report |
| `This is a server. Run this on the client.` (wrong role) | this is a server | stop |

Cancel a connection in progress, only when the human agrees: `bwf connect
--cancel` (no question, ends the attempt). `bwf connect --forget` asks
`[y/N]` and is human only.

## Idempotent or not

`connect CODE` is **not** repeatable: the code is single use. After success,
running it again with the same code fails (`already used`). `connect status`,
`status`, `doctor` are safe to repeat.

## Human-in-the-loop

Carrying the code; comparing the six words (information); `--cancel` of a
connecting attempt; `--forget`; confirming a `--set` client (done on the
server); folder choice (task 07).
