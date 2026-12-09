# 04. Connect a client: the server's part

**Purpose.** Make a one-time **connection code** on the server, for a client to use
(task 05 is the client's part). Since contracts section 29 the client joins
**as soon as it uses the code**: nothing is confirmed on either side. The
one exception is a code made with `--set` (it continues an earlier
client's backups), which the server's owner must confirm.

**Where it runs.** On the server.

- Docker: `docker exec bwf bwf ...`
- Package: `bwf ...`
- Archive: `bwf --data DIR ...`

## Preconditions: check first (read-only)

```
bwf status --json
bwf client list --json
bwf doctor --json
```

- `role` is `"box"`. `box.display_name` is valid.
- `client list --json`: `devices[]` (`name`, `connection`, `set_id`,
  `confirm_needed`) and `pending_enrolments[]` (`name`, `state`,
  `expires_at`). **The name must be new**: it must not equal any client,
  pending code or backup set label. At most **4** codes may wait at once.
- `partners[]` (`name`, `status`, `connection`): the friends the human may
  choose for copies.
- For a code with `--set`: the old set exists (`bwf set list --json`), has
  no live client (revoke the old one first, human), and its copy is home
  (`fetch_needed` false).

Ask the human (they decide; you do not):

1. **The client name** (what shows in the server's lists and names the set).
2. **Where the client's backups are copied**: `--to FRIEND` (repeatable),
   `--all-friends` (every friend, present and future) or `--home-only`
   (this server only; lost if the server is lost). Say that plainly.
3. **A storage limit** for the client on this server, if any: `--quota 200G` or
   `--quota none`. Without it the client gets the server's default for new
   clients (`bwf settings` shows "new client limit").
4. **How long the code lasts**: default 24 h, `--expires` from `10m` to
   `24h` (Go durations: `30m`, `1h`). Shorter is safer.
5. Whether it **continues an earlier client's set** (`--set REF`).

## Steps

```
bwf client add "Alex's laptop" --to FRIEND --quota 200G --expires 1h --json
```

Always give one of `--to`, `--all-friends`, `--home-only` (with none, and
no terminal, it is `--home-only`, and bwf says so in one line on standard
error), even when the server has exactly one friend: the pre-selected friend
is only for a person at a terminal or in the web page, never for a script.
`--set REF` takes the set's destinations
and cannot be combined with those three. Use `--json`: without `--wait` it
prints the pending connection and returns at once. Fields:

- `code`: `bwfdev1:...@host` (**secret**)
- `id`, `name`, `state` (`waiting`), `expires_at`, `created_at`
- `set_id` (only for `--set`), `all_friends`, `destinations[]`,
  `home_only`, `quota_bytes`

Without `--json` the text is `Connection code for NAME: CODE`, `It expires at
...`, `Copies: ...`, `Storage limit: ...` and the next steps. The code
appears **twice** in that text.

**The code is a secret.** Whoever uses it first becomes the client. Show it
to the human once, to carry to the client (task 05). Do not write it to a
file, a log or a chat that is not theirs. Do not repeat it. If the human
loses it, cancel it and make a new one: it cannot be shown again.

**Prefer polling over `--wait`** with an agent: `--wait` prints the code
first as text (also with `--json`, which then adds the final client at the
end), then waits. It has
no deadline unless you give `--timeout DURATION`; at the deadline it exits
with status **124** (`timed out after ...`) and the code stays valid. Poll
instead (every 10 to 15 s, until `expires_at`, or a deadline you agree):

```
bwf client list --json
```

- Still waiting: `pending_enrolments[]` has the name, `state: "waiting"`.
- Joined: the name is in `devices[]`, and `pending_enrolments[]` no longer
  has it. Then `bwf client show "Alex's laptop" --json` and read:
  `connection` (`connected`, `offline`, `never_connected`), `os`, `arch`,
  `software`, `words` (six words, **information only**), `join_notice`
  (set for 7 days), `set_id`, `copies` fields (`all_friends`,
  `destinations[]`, `home_only`), `quota_bytes`, `last_error`.
- Expired or cancelled: the name is in neither list. Make a new code.

Joining may take a minute or two after the client uses the code; a server
that was offline takes the client when it is back, until the code would have
expired.

### Was it the human's computer?

`join_notice` reads `NAME (OS/ARCH) connected on DATE. Not yours? Remove
it: bwf client revoke "NAME"`. Show the `os`/`arch` and the time to the
human and ask: **is that your computer?**

- Yes: `bwf client dismiss "Alex's laptop"` hides the notice (safe; it only
  hides it).
- No, or unsure: tell the human. **Revoking is theirs**: `bwf client revoke
  "Alex's laptop"` asks them to type the name; never add `--confirm-name`.
  A stranger who used a code gets an empty space of their own on the server,
  none of the human's data, but they can fill it to the limit until revoked.

### A code that continues an earlier set (`--set`)

```
bwf client add "Alex's laptop" --set "Alex's laptop" --expires 1h --json
```

The client joins but gets **nothing** from the set until the owner
confirms. `devices[].confirm_needed` is `true`; read `continues_set`,
`confirm_by` (7 days), `words`. **The human confirms, not you:**

1. Ask the human to look at the six words on the client (`bwf connect status`,
   or the tray) and compare with `words`.
2. They run `bwf client confirm "Alex's laptop"` themselves in a terminal and
   answer `y`. (The command asks `Is this your client, and does it show
   exactly these six words? [y/N]` on stdin. If you run it with no
   terminal it answers "no" and exits 1. Never pipe `y`.)

Unconfirmed after 7 days the server removes the client; the set is untouched.

### Cancel a code nobody used

```
bwf client cancel "Alex's laptop"
```

`The connection of NAME was cancelled.` Safe, but make sure the human wants
it. It does not touch a client that already joined.

## Success criteria

- `devices[]` has the name; `connection: "connected"` (it can be `offline`
  for a moment after joining; wait a minute).
- `join_notice` was shown to the human and either dismissed or revoked.
- `confirm_needed` is false (for `--set`, after the human confirmed).
- The client then chooses folders (task 07). **Nothing is backed up until
  it does.**

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `usage: bwf client add NAME ...` (exit 2) | no or several names | one NAME in quotes |
| `--expires: give a time from 10m to 24h, like 30m, 1h or 24h` (2) | bad duration | `10m` to `24h` |
| `give --to, --all-friends or --home-only, not several` (2) | conflicting flags | choose one |
| `--quota: ...` (2) | bad size | `200G`, `none` |
| `the name NAME is already used by a client, a connection or a backup set` (1) | name taken | ask for another |
| `N connection codes are already waiting; cancel one first: bwf client cancel NAME (see bwf client list), or Clients in the web UI` (1) | 4 waiting | cancel stale ones |
| `name: 1 to 64 printable characters, no control characters` (1) | bad name | change it |
| `set: ... is not a client's set` / `the set ... already has a client` / `bring this set's copy home first: bwf set fetch ...` (1) | `--set` precondition | fix, or ask the human |
| `This server already keeps 1024 clients' backup sets, the most it handles. Delete the set of a client you removed first.` (1) | the technical ceiling of client sets | report; the human deletes old client sets |
| `NAME needs no confirmation: a client joins this server as soon as it uses its code.` (0) | `client confirm` on an ordinary client | nothing to do |
| `Not confirmed. If it is not yours, remove it: bwf client revoke "NAME"` (1) | the answer was not `y` | tell the human |

## Idempotent or not

`client add` is **not** repeatable: every call makes a new code, and codes
are **single use** and last 24 hours at most. `client list`, `client show`,
`client dismiss` (once), `client edit` with the same values: safe.

## Human-in-the-loop

Client name, copies (friends), storage limit, code lifetime; carrying the
code to the client; "is this your computer?"; comparing six words and
`client confirm` for a `--set` code; `client revoke`.
