# Guides for AI agents and scripts that operate bwf

These guides tell an AI agent, or a script, how to run Backup With Friends
(`bwf`) on a person's behalf. Each task has its own file. They are written
from the source (usage text, flag definitions, `internal/localapi` types)
and from `docs/user-guide.md`, `docs/clients.md`, `docs/threat-model.md` and
`docs/dev/contracts.md` section 29. Read the task file in full before you
start the task.

Words: a **server** (a home server) is the always-on computer (Docker,
package or archive). A **client** is a computer, often a laptop, that backs
up to its home server. A **friend** is another person's server that holds
your copy. The **human** is the person you act for. In one sentence: your
clients back up to your server; your server keeps a copy at a friend's
server.

**JSON keeps the old names.** The words above are the ones bwf prints and the
web pages show. The JSON of `--json` keeps its field names and values:
`role` is `"box"` on a server and `"device"` on a client; `partners[]` are
the friends; `devices[]` and `pending_enrolments[]` are the clients and the
waiting connection codes; `box` (and `box_name`, `box_view`) is the server;
`device` is the client's own view; a client's set has `source: "device"`.
Read those fields as they are written here. The code prefix `bwfdev1:`, the
flag `--rendezvous` and `BWF_RENDEZVOUS` (the **meeting point**) keep their
names too.

## Index

| File | Task | Runs on |
|---|---|---|
| [SKILL.md](SKILL.md) | One skill file that ties the tasks together | - |
| [01-set-up-a-server.md](01-set-up-a-server.md) | Check a new server, name it, web password, recovery sheet | server |
| [02-send-an-invite.md](02-send-an-invite.md) | Make an invite for a friend | server |
| [03-accept-an-invite.md](03-accept-an-invite.md) | Pair with a friend's invite | server |
| [04-connect-a-client-from-the-server.md](04-connect-a-client-from-the-server.md) | Make a connection code for a client | server |
| [05-connect-a-client-from-the-client.md](05-connect-a-client-from-the-client.md) | Use the code on the client | client |
| [06-edit-backups-on-a-server.md](06-edit-backups-on-a-server.md) | Create and change backup sets | server |
| [07-edit-backups-on-a-client.md](07-edit-backups-on-a-client.md) | Folders and schedule of a client | client |
| [08-trigger-a-backup.md](08-trigger-a-backup.md) | Back up now, and check it worked | server, client |
| [09-trigger-a-restore.md](09-trigger-a-restore.md) | Restore from the server, or from a friend's copy | server, client |

## How to run `bwf`

Every task file writes commands as `bwf ...`. Turn that into one of:

| Where | Form | With input on stdin |
|---|---|---|
| Server in Docker or Podman | `docker exec bwf bwf ...` | `docker exec -i bwf bwf ...` |
| Server from a `.deb`/`.rpm` | `bwf ...` (your account must be in the group `bwf`) | same |
| Server or client from an archive | `bwf --data DIR ...` or `bwf --socket PATH ...`, the same as `bwfd` was started with | same |
| Client (Linux, macOS, Windows) | `bwf ...` as the user that runs `bwfd` (`bwf.exe` on Windows) | same |

Notes:

- Use `-i` (never `-t`) so that stdin works and no question is asked at a
  terminal. The Docker image has no shell: put pipes on the host side
  (`printf ... | docker exec -i bwf bwf ...`).
- `--data` and `--socket` may come before or after the command. Env
  `BWF_DATA` and `BWF_SOCKET` do the same.
- `bwf` talks to the local `bwfd` over a socket. No daemon, no answer:
  `bwf: bwfd is not running (no socket at ...)`, exit 1.
- Paths given to `bwf` in Docker are paths **inside the container**.

## General rules

1. **Look before you act.** Start every task with read-only commands:
   `bwf status --json`, `bwf doctor --json`. Stop and report when a check
   is `fail`.
2. **Use `--json` where it exists** and read fields, not the text. Times
   are RFC 3339. A time that never happened is **absent** from the JSON
   (not null), for example `run.last_success_at` before the first backup.
   Commands with `--json`: `status`, `friend`, `set create|list|show|edit|
   delete|run`, `snapshots`, `restore`, `recovery ...`, `web`, `client
   add|list|show|edit|revoke`, `connect status`, `backup`, `backup now|edit|
   history`, `ls`, `doctor`, `diagnose`, `alerts`, `hold`, `invite`, `accept`
   (one JSON object and nothing else), `restore status`. Without it:
   `settings`, `client cancel|confirm|dismiss|rename`.
3. **Exit codes.** 0 success. 1 error (message on stderr, after `bwf: `),
   also `bwf doctor` when a check is `fail`, and a question answered "no".
   124 a `--wait` ended by its `--timeout`. 2 usage error (bad flag, missing argument): bwf prints the whole usage
   text on stderr, so read only its first line. A command can exit 0 and
   still not be finished (`accept` exits 0 when the tunnel is not up yet):
   always check the result with `status --json`.
4. **Pass every choice as a flag.** At a terminal some commands ask
   questions. You have no terminal: `set create` and `client add` with no
   friend flag keep the backups **on this server only** (one line on
   standard error says so). Always give `--to FRIEND`, `--all-friends` or
   `--home-only`.
5. **Waiting.** Never loop tightly. Poll a status command every 10 seconds
   (5 at the least), and stop at a deadline you set, then report. The
   `--wait` flags (`invite`, `client add`, `backup now`, `set run`,
   `restore`, `set fetch`) have **no deadline** unless you give `--timeout
   DURATION` (like `30m`): when it ends they exit with status **124** and
   the message `timed out after ...`; the work goes on in the background
   (1 is a failure, 2 a usage error). `restore status [JOB] [--json]` shows
   restore jobs started without `--wait`. A background `bwfd` keeps working
   when you stop waiting.
6. **Idempotent or not.** Each task file says which commands are safe to
   repeat. As a rule: reads are safe; `set edit` with the same values is
   safe; `set create`, `invite`, `client add`, `accept`, `connect`
   and `restore` are not repeatable.
7. **Report plainly.** Quote the `bwf` error text (without secrets) and
   say what you did and did not do.

## Secrets: never log, file, commit or repeat

These are secrets: **invite strings** (`bwf1:...`), **connection codes**
(`bwfdev1:...`), **the web setup token**, **sign-in links**, **the recovery
sheet** (42 words) and its four-word confirmation, **the restic password**
of a set, and **every password** (web admin password, SMTP password,
webhook URL).

- Do not write them to a file, a shell history, a log, a commit, an issue,
  or a chat other than the one with the human who must get them. Do not
  echo them again once shown.
- Pass them by **stdin or an environment variable**, not as an argument,
  when the CLI allows it: `bwf accept -` reads the invite from stdin;
  `bwf web password` and `bwf recovery import|confirm` read stdin;
  `--alert-webhook -` and `--alert-smtp-password -` read stdin.
  `bwf connect -` reads the connection code from stdin.
- Your own tool output is a record too. Commands that print a secret:
  `bwf invite`, `bwf client add` (twice, and in `code` with `--json`),
  `bwf web token`, `bwf recovery show|init`, `bwf recovery password`,
  `docker logs bwf` and `journalctl -u bwfd` (the setup token, until a web
  password exists). Prefer that the human runs these in their own terminal.
  If you must run one, show the result only to the human, once.
- `bwf status --json` never contains the invite string or a connection code.
  It does contain public keys, names, addresses and the six words.

## Human-in-the-loop: an agent never does these alone

Ask the human, wait for a clear "yes" in this conversation, and only then act.
Never answer a bwf question yourself (never pipe `y`, never add `--yes` or
`--confirm-name` unless the human told you to for this exact action).

| Action | Why |
|---|---|
| **Compare the six-word verification phrase** after pairing two servers | Only the two people can compare by phone. Show it, ask them to read it to the friend, and wait. A difference means someone interfered: stop. |
| **Confirm a client that continues an earlier set** (`client add --set`, then `bwf client confirm`) | It would read the whole old history. The human checks the six words on both screens. |
| **Accept an invite** from a source the human has not named and trusted | An invite makes a stranger a friend. |
| **Choose a password**, a quota offered to a friend, a display name, which friends get copies, which folders to back up | These are the human's decisions. |
| **The recovery sheet** (show, confirm, import) | It reads all backups. The human prints it and keeps it away from the server. |
| **Revoke a client, unpair, block, replace** (`client revoke`, `unpair`, `block`, `replace`) | They cut off a person or a machine. |
| **Delete data**: `unpair --delete-now`, `hold FRIEND approve`, `set delete --purge-friends`, `set purge`, `freeze` overrides (`--override-freeze`), lowering `--keep-*` | Deleted data is gone after the hold period. |
| **Restore over existing files** | A restore needs a new or empty folder. Moving the restored files onto the originals is the human's call. |
| **Stop, restart or recreate the server** and anything that needs `sudo` | It interrupts every backup. |
| **Forget the server on a client** (`connect --forget`) | The client stops backing up. |

## Gaps found

Things an agent would want that bwf does not have, and what to do instead.
The first gaps of an earlier version of this list are fixed (contracts
section 31): the connection code on stdin, `invite --json` and `accept
--json`, `--timeout` for every `--wait`, `set run --wait`, `restore status`,
the refusal of `restore --from` on a client, the note about home-only
backups, and the early exit of `backup now --wait` on a client that waits.
`bwf friend rename` and `bwf doctor --fix` came later (contracts sections
33 and 28.12).
Still open:

1. **`bwf CMD --help` prints the whole usage**, not the command's own: read
   the lines of the command you need.
2. **Nothing in bwf tells a human from a script.** `--yes` and
   `--confirm-name` exist "for scripts" and skip the question. The rule that
   an agent does not use them alone is in this guide, not in bwf.
3. **The recovery sheet has no safe agent path.** `recovery show` and
   `recovery init` print all 42 words. `recovery status --json` is safe and
   says whether the human confirmed the sheet.
4. **The setup token sits in the logs** (`docker logs bwf`, `journalctl -u
   bwfd`) until a web password exists. Do not read those logs before then.
5. **A server in Docker never offers a sign-in link** (`bwf web open`
   falls back to the password page), so a first password in Docker is set
   by the human in the browser with the setup token.
6. **`bwf accept` exits 0 when the tunnel is not up yet** (it prints the
   reason and goes on in the background). Check `partners[].connection`.
7. **Exit status 3** (`bwfd` found a data directory of the other kind)
   is documented in the user guide; it comes from `bwfd`, not `bwf`.
8. **bwf does not learn that a friend renamed itself.** A friend's own
   name travels only when you pair. `bwf friend rename FRIEND NEW` (contracts
   section 33) changes the name on this server; ask the human before
   renaming, and never rename a friend only because a name looks old.
9. **Every set's destinations are still chosen**, even when the server has
   one friend (an owner decision; a person at a terminal is offered that
   one friend as the default answer, a script is not): pass `--to FRIEND`, `--all-friends` or
   `--home-only`. Without them and without a terminal, the set stays on this
   server and bwf prints a note saying so.
10. **`bwf doctor --fix` asks nothing without a terminal.** With no terminal
    it only lists the fixes; `--yes` makes them. Its fixes are the first
    backup of a set that never ran and a retry of a stuck copy; both start
    work and do not wait. Use it only when the human agrees, like any other
    backup. There is no fix for a mount or a check.
8. **`--json` and `--wait` do not mix well**: `invite --json` cannot be
   combined with `--wait`, and `client add --json --wait` prints the code as
   text and one JSON object at the end. Make the code first (without
   `--wait`, with `--json`) and poll.
