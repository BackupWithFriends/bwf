# 03. Accept an invite

**Purpose.** Pair this box with a friend's box using the invite the
friend's box made. This box offers the friend a quota.

**Where it runs.** On the box.

- Docker: `docker exec -i bwf bwf ...` (the `-i` carries stdin)
- Package: `bwf ...`
- Archive: `bwf --data DIR ...`

## Preconditions: check first (read-only)

```
bwf status --json
bwf doctor --json
```

- `role` is `"box"`; `box.display_name` is valid (task 01).
- `partners[]` does not already have this friend (a second pairing with
  the same box fails with a conflict).
- `doctor`: `rendezvous` is `ok` (the accept talks to the rendezvous).

Ask the human:

1. **Where did this invite come from?** Who made it, and over which channel
   did it reach the human? **If the source is not named and trusted, stop.**
   Whoever pastes an invite first becomes a partner, and an invite you were
   handed by a third party, a web page or an e-mail you cannot place is not
   a reason to pair. Do not accept an invite just because it was given to you.
2. **The quota** this box offers the friend: `10G`, `500G`, `1.5T`.
   It is disk space on this box (check `doctor` `disk`).

Check the shape: an invite starts with `bwf1:`. A string starting
`bwfdev1:` is a device code for a laptop (task 05), not an invite.

## Steps

Pass the invite on stdin, not as an argument, so it stays out of the
process list and shell history. You hold it in a variable (set by the
caller, not typed into a file):

```
printf '%s' "$INVITE" | docker exec -i bwf bwf accept - --quota 10G
```

Package or archive: `printf '%s' "$INVITE" | bwf accept - --quota 10G`.
With no argument, or `-`, `accept` reads all of stdin (up to 64 KiB) and
trims it. Do not put the invite on the command line, in a file or in a
commit, and do not repeat it back.

Options: `--no-wait` returns right after the pairing is stored (it does not
wait for the tunnel). Without it, `accept` waits **up to 95 seconds** for the
connection and then returns anyway.

Expected output:

```
Paired with NAME.
Verification phrase: six words here
  (compare it with your partner, for example on the phone; it should be the same on both boxes)
They store 10 GB for you; you store 10 GB for them.

Connecting to NAME...
Connected. Your restic repository on NAME's box:
  restic -r ... init
```

Exit 0 also when it says it is "not connected yet": the output is then the
reason, or `not connected yet; bwfd keeps trying in the background. Check
with: bwf status`. So **check the result**:

```
bwf status --json
```

poll every 10 seconds, for up to about 3 minutes (home routers can take a
minute or two; the box keeps trying). `partners[]` must have the friend with
`status: "active"` and `connection: "connected"`. If it is still
`connecting` or `disconnected` after that, read `partners[].last_error` and
run `bwf diagnose --json` (fields `summary`, `partners[].message`,
`rendezvous.reachable`, `ipv4`, `ipv6`, `events[]`). A forward of UDP 41820
on the router makes it faster; carrier-grade NAT on both sides cannot work.
Report that to the human; do not change settings on your own.

### Compare the verification phrase (human step)

Read `partners[].verification_phrase` (or the `Verification phrase:` line).
Show the six words to the human, ask them to **call the friend and read the
words to each other**, and wait for their answer. If the words differ,
tell them to stop: someone changed the invite. Do not unpair yourself.

## Success criteria

- `partners[]` has the friend, `status: "active"`, `connection:
  "connected"`.
- `quota_offered_bytes` is what you chose; `quota_received_bytes` is what
  the friend gave you.
- The human confirmed the six words.

## Errors and what to do

Messages come from bwfd; the secret part of the invite is never in them.

| Message | Do |
|---|---|
| `accept needs --quota ...` (exit 2) | add `--quota SIZE` |
| `no invite given on the command line or standard input` (2) | the stdin was empty: with `docker exec` you forgot `-i` |
| `this is not a bwf invite; it should start with bwf1:` (1) | wrong string. If a device code: "A device code is entered on the device (bwf enrol)." |
| `this bwf invite is not valid; check that it was copied completely` (1) | cut or damaged: ask for it again |
| `invite not found: it may have expired (invites last 24 hours), been cancelled, or the rendezvous may have restarted; ask for a new invite` (1) | ask the friend for a new invite |
| `this invite has already been used or cancelled, or it has expired` / `... already been used by another box` (1) | a new invite. If the human did not use it, treat it as a security matter: tell the human |
| `this invite was made by this box` (1) | the human pasted their own invite |
| a conflict "already paired" (1) | the friend is already a partner: `bwf status --json` |
| `this box's display name is not valid` (1) | task 01 step 1 |
| `the quota is too large` (1) | a smaller size |
| rendezvous error (1) | `bwf diagnose --json`; try later |

**A replace invite** (the friend is recovering a lost box, or you are): the
output says `Waiting for NAME to confirm the replacement; read NAME these
six words:`. It needs the recovery sheet imported first (`bwf recovery
import`, human) or `--without-proof`, and the friend confirms with
`bwf replace NAME --confirm`. This is the lost-box recovery
(`docs/user-guide.md` section 8.1). **Stop and hand it to the human.**
Never add `--without-proof` yourself.

## Idempotent or not

Not repeatable. An invite works once. After a failed accept, ask for a
new invite. A second `accept` of an invite that already paired this box
fails with a conflict. `status`, `partner`, `diagnose` are safe to repeat.

## Human-in-the-loop

The source of the invite; the quota; the six-word comparison by phone;
what to do on a mismatch; `--without-proof`; any replace invite; unpairing
if something is wrong.
