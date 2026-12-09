# 04. Enrol a device (laptop): the box's part

**Purpose.** Make a one-time **device code** on the box, for a laptop to use
(task 05 is the laptop's part). Since contracts section 29 the laptop joins
**as soon as it uses the code**: nothing is confirmed on either side. The
one exception is a code made with `--set` (it continues an earlier
laptop's backups), which the box's owner must confirm.

**Where it runs.** On the box.

- Docker: `docker exec bwf bwf ...`
- Package: `bwf ...`
- Archive: `bwf --data DIR ...`

## Preconditions: check first (read-only)

```
bwf status --json
bwf device list --json
bwf doctor --json
```

- `role` is `"box"`. `box.display_name` is valid.
- `device list --json`: `devices[]` (`name`, `connection`, `set_id`,
  `confirm_needed`) and `pending_enrolments[]` (`name`, `state`,
  `expires_at`). **The name must be new**: it must not equal any device,
  pending code or backup set label. At most **4** codes may wait at once.
- `partners[]` (`name`, `status`, `connection`): the friends the human may
  choose for copies.
- For a code with `--set`: the old set exists (`bwf set list --json`), has
  no live device (revoke the old one first, human), and its copy is home
  (`fetch_needed` false).

Ask the human (they decide; you do not):

1. **The device name** (what shows in the box's lists and names the set).
2. **Where the laptop's backups are copied**: `--to FRIEND` (repeatable),
   `--all-friends` (every friend, present and future) or `--home-only`
   (this box only; lost if the box is lost). Say that plainly.
3. **A storage limit** for the laptop on this box, if any: `--quota 200G` or
   `--quota none`. Without it the laptop gets the box's default for new
   devices (`bwf settings` shows "new device limit").
4. **How long the code lasts**: default 24 h, `--expires` from `10m` to
   `24h` (Go durations: `30m`, `1h`). Shorter is safer.
5. Whether it **continues an earlier laptop's set** (`--set REF`).

## Steps

```
bwf device add "Laptop A" --to FRIEND --quota 200G --expires 1h --json
```

Always give one of `--to`, `--all-friends`, `--home-only` (with none, and
no terminal, it is `--home-only`). `--set REF` takes the set's destinations
and cannot be combined with those three. Use `--json`: without `--wait` it
prints the pending enrolment and returns at once. Fields:

- `code`: `bwfdev1:...@host` (**secret**)
- `id`, `name`, `state` (`waiting`), `expires_at`, `created_at`
- `set_id` (only for `--set`), `all_friends`, `destinations[]`,
  `home_only`, `quota_bytes`

Without `--json` the text is `Device code for NAME: CODE`, `It expires at
...`, `Copies: ...`, `Storage limit: ...` and the next steps. The code
appears **twice** in that text.

**The code is a secret.** Whoever uses it first becomes the laptop. Show it
to the human once, to carry to the laptop (task 05). Do not write it to a
file, a log or a chat that is not theirs. Do not repeat it. If the human
loses it, cancel it and make a new one: it cannot be shown again.

**Do not use `--wait`** with an agent: it never times out before the code
expires and prints nothing until the laptop joins. Poll instead (every 10 to
15 s, until `expires_at`, or a deadline you agree):

```
bwf device list --json
```

- Still waiting: `pending_enrolments[]` has the name, `state: "waiting"`.
- Joined: the name is in `devices[]`, and `pending_enrolments[]` no longer
  has it. Then `bwf device show "Laptop A" --json` and read:
  `connection` (`connected`, `offline`, `never_connected`), `os`, `arch`,
  `software`, `words` (six words, **information only**), `join_notice`
  (set for 7 days), `set_id`, `copies` fields (`all_friends`,
  `destinations[]`, `home_only`), `quota_bytes`, `last_error`.
- Expired or cancelled: the name is in neither list. Make a new code.

Joining may take a minute or two after the laptop uses the code; a box
that was offline takes the laptop when it is back, until the code would have
expired.

### Was it the human's laptop?

`join_notice` reads `NAME (OS/ARCH) connected on DATE. Not yours? Remove
it: bwf device revoke "NAME"`. Show the `os`/`arch` and the time to the
human and ask: **is that your laptop?**

- Yes: `bwf device dismiss "Laptop A"` hides the notice (safe; it only
  hides it).
- No, or unsure: tell the human. **Revoking is theirs**: `bwf device revoke
  "Laptop A"` asks them to type the name; never add `--confirm-name`.
  A stranger who used a code gets an empty space of their own on the box,
  none of the human's data, but they can fill it to the limit until revoked.

### A code that continues an earlier set (`--set`)

```
bwf device add "Laptop A" --set "Laptop A" --expires 1h --json
```

The laptop joins but gets **nothing** from the set until the owner
confirms. `devices[].confirm_needed` is `true`; read `continues_set`,
`confirm_by` (7 days), `words`. **The human confirms, not you:**

1. Ask the human to look at the six words on the laptop (`bwf enrol status`,
   or the tray) and compare with `words`.
2. They run `bwf device confirm "Laptop A"` themselves in a terminal and
   answer `y`. (The command asks `Is this your laptop, and does it show
   exactly these six words? [y/N]` on stdin. If you run it with no
   terminal it answers "no" and exits 1. Never pipe `y`.)

Unconfirmed after 7 days the box removes the device; the set is untouched.

### Cancel a code nobody used

```
bwf device cancel "Laptop A"
```

`The enrolment of NAME was cancelled.` Safe, but make sure the human wants
it. It does not touch a device that already joined.

## Success criteria

- `devices[]` has the name; `connection: "connected"` (it can be `offline`
  for a moment after joining; wait a minute).
- `join_notice` was shown to the human and either dismissed or revoked.
- `confirm_needed` is false (for `--set`, after the human confirmed).
- The laptop then chooses folders (task 07). **Nothing is backed up until
  it does.**

## Errors and what to do

| Message | Meaning | Do |
|---|---|---|
| `usage: bwf device add NAME ...` (exit 2) | no or several names | one NAME in quotes |
| `--expires: give a time from 10m to 24h, like 30m, 1h or 24h` (2) | bad duration | `10m` to `24h` |
| `give --to, --all-friends or --home-only, not several` (2) | conflicting flags | choose one |
| `--quota: ...` (2) | bad size | `200G`, `none` |
| `the name NAME is already used by a device, an enrolment or a backup set` (1) | name taken | ask for another |
| `N device codes are already waiting; cancel one first: bwf device cancel NAME` (1) | 4 waiting | cancel stale ones |
| `name: 1 to 64 printable characters, no control characters` (1) | bad name | change it |
| `set: ... is not a device's set` / `the set ... already has a device` / `bring this set's copy home first: bwf set fetch ...` (1) | `--set` precondition | fix, or ask the human |
| the device ceiling message (1) | too many devices for the box's cap | the human raises `--device-cap` |
| `NAME needs no confirmation: a laptop joins this box as soon as it uses its code.` (0) | `device confirm` on an ordinary device | nothing to do |
| `Not confirmed. If it is not yours, remove it: bwf device revoke "NAME"` (1) | the answer was not `y` | tell the human |

## Idempotent or not

`device add` is **not** repeatable: every call makes a new code, and codes
are **single use** and last 24 hours at most. `device list`, `device show`,
`device dismiss` (once), `device edit` with the same values: safe.

## Human-in-the-loop

Device name, copies (friends), storage limit, code lifetime; carrying the
code to the laptop; "is this your laptop?"; comparing six words and
`device confirm` for a `--set` code; `device revoke`.
