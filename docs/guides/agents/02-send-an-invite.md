# 02. Send an invite

**Purpose.** Make a one-time invite string so that a friend's server can pair
with this server. This server offers the friend a quota (disk space on this server).

**Where it runs.** On the server.

- Docker: `docker exec bwf bwf ...`
- Package: `bwf ...`
- Archive: `bwf --data DIR ...`

## Preconditions: check first (read-only)

```
bwf status --json
bwf doctor --json
```

- `role` is `"box"`. `box.display_name` is a name the human is happy for the
  friend to see.
- `pending_invites[]` (`id`, `quota_bytes`, `expires_at`, `state`): at most
  10 may wait. Cancel an old, unused one first (below).
- `partners[]`: is the friend already there (`name`, `status`)? A second
  pairing with the same server fails.
- The friend has accepted nothing yet. The friend needs their own server
  running (task 01) and a way to receive the invite from the human.

Ask the human (do not guess):

1. **The quota**: how much disk space this server offers the friend (`10G`,
   `500G`, `1.5T`; decimal units; `200GiB` is binary). It is space on the
   server's disk. Check `doctor` `disk` first. To propose a number, read
   the suggestion (read-only): the local API's `GET /v1/space` gives
   `free_bytes`, `backups_bytes` (this server's sets) and `suggest_bytes`
   (backups × 1.5 rounded up to a friendly size, 0 with no backups); a
   person at a terminal gets the same from `bwf invite` without `--quota`.
   Tell the human the suggestion; the choice stays theirs. `bwf invite`
   without `--quota` and without a terminal is still a usage error.
2. **How the invite reaches the friend**: a channel the human trusts (a
   chat, a message). Not you, unless the human tells you to.

## Steps

```
bwf invite --quota 10G --json
```

`--json` prints one JSON object and nothing else on standard output:
`invite` (**secret**, `bwf1:...`), `id`, `expires_at` (RFC 3339),
`quota_bytes`, `kind`, `state` (`waiting`), `link` and `message` (both
**contain the secret**: `link` is `https://backupwithfriends.com/i#` and
the invite; `message` is one paragraph for the friend with the space, the
expiry, the link and the invite). It cannot be combined with `--wait`.
`--message` prints only the message (one line) and cannot be combined with
`--json`, `--wait` or `--cancel`. Without either the text is (the invite is
the first line that starts with `bwf1:`, on its own line):

```
Send this invite to your friend (it works once, until TIME):

bwf1:...

You offer 10 GB. Invite ID: ID (cancel with: bwf invite --cancel ID)

Or send this link; its page tells your friend what the invite is and what to do:

https://backupwithfriends.com/i#bwf1:...

A message ready to send (bwf invite --message prints only this):

Would you back up with me? ... bwf1:... ...
```

- **What to hand the human:** the `message` is the easiest thing to send
  a friend who is new to bwf; the bare `invite` suits a friend who runs
  bwf already. Show one of them, once. The link's page reads the invite
  in the friend's browser (the part after `#` is never sent to the
  website) and explains the six words.

- **Prefer `--json` without `--wait`**, then poll. `--wait` prints the
  invite first and flushes it, then polls every 2 s until the friend accepts;
  it has no deadline unless you give `--timeout DURATION` (for example
  `--timeout 10m`): then it ends with exit status **124** and `timed out
  after ... waiting for your friend`; the invite stays valid. A tool that
  returns only when the command ends still never shows you the invite while
  it is valid, so do not use `--wait` unless you read the output as it comes.
- The invite string is a **secret**. It lasts **24 hours** and works
  **once**. The same holds for `link` and `message`. Show it to the
  human, once, in your reply, and say where to send it. Do not write it to a file, a log or a commit. Do not repeat it
  later. When the human prefers, they run the command in their own terminal
  and you never see it.
- Read the invite's ID from `bwf status --json`: `pending_invites[].id`
  (the status never contains the invite string).

Then wait for the friend to accept. Poll, do not loop:

```
bwf status --json
```

every 10 to 15 seconds, for at most a time you agree with the human (the
invite lives 24 hours). Done when `pending_invites[]` no longer has the ID
and `partners[]` has a new entry (its `status` is `active`). Then read:

```
bwf friend FRIEND --json
```

Fields: `verification_phrase` (six words), `connection` (`connecting`,
`connected`, `disconnected`), `quota_offered_bytes` (what you give),
`quota_received_bytes` (what the friend gives you), `last_error`.

### Compare the verification phrase (human step)

Show the six words to the human and ask them to **call the friend and read
them to each other**. Wait for the human to say they match. Do not say the
pairing is verified yourself. If they differ, someone interfered with the
invite on its way: tell the human to stop. Unpairing (`bwf unpair`) is the
human's decision (see README).

### Rename the friend (only when the human asks)

```
bwf friend rename FRIEND NEW --json
```

It changes the name only on this server and prints the `Partner`; the `id`
stays. Exit 1 when NEW is another friend's name or is invalid. Do not do it
unprompted: the friend's own name for itself is `display_name`.

### Cancel an unused invite

```
bwf invite --cancel ID
```

Prints `Invite cancelled.` Only for an invite nobody has used, and only when
the human wants it or it is stale. A used invite cannot be cancelled.

## Success criteria

- `partners[]` has the friend, `status: "active"`.
- `connection` becomes `connected` (see task 03 for the time it takes and
  for `bwf diagnose --json` when it does not).
- The human confirmed the six words with the friend.

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `invite needs --quota ...` (exit 2) | no `--quota` | give it |
| `--quota: invalid size "abc": expected a number such as 500 or 1.5, then a unit` (exit 2) | bad size, like `abc` or a minus | use `10G`, `500GB`, `1.5T`, `200GiB` |
| `--quota: size "..." is too large (at most N bytes)` (2) | over the maximum | a smaller size |
| `N invites are already waiting; cancel one first (bwf invite --cancel ID)` (1) | 10 pending | cancel stale ones |
| `this server's display name is not valid; set one with: bwf settings --display-name NAME` (1) | no good name | ask the human, task 01 |
| meeting point error (1) | the meeting point cannot be reached | `bwf diagnose --json`; retry later |
| `pairing failed: ...` (only with `--wait`) | the friend's attempt failed | make a new invite |
| `the invite expired` / `cancelled` (only with `--wait`) | ended | make a new invite |

The friend's side reports these when the invite is bad: `invite not found:
it may have expired (invites last 24 hours), been cancelled, or the
meeting point may have restarted; ask for a new invite`, `this invite has
already been used or cancelled, or it has expired`, `this invite has
already been used by another server`. All mean: make a new invite.

## Idempotent or not

Not idempotent: each call makes a new invite (up to 10 waiting). An invite
is **single use** and lasts 24 hours; a used or expired one is dead. Reads
(`status`, `friend`) are safe to repeat.

## Human-in-the-loop

The quota; the channel; the verification phrase comparison by phone;
what to do when the words differ; seeing the invite string at all.
