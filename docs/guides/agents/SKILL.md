---
name: backup-with-friends
description: Use when asked to set up or operate Backup With Friends (bwf, bwfd) on a person's behalf - a box (NAS, Pi, server; Docker or package) or a laptop. Covers pairing two boxes (invite, accept), enrolling a laptop with a device code, creating or editing backup sets and laptop folders, starting a backup, and restoring files. Not for general restic use.
---

# Backup With Friends (bwf) for agents

You operate the `bwf` command line for a person (the **human**). Read
[README.md](README.md) once for the general rules, then the one task file
you need, in full.

## Before anything

1. Find out where you are: a **box** (Docker `docker exec bwf bwf ...`,
   package `bwf ...`) or a **laptop** (`bwf ...` as the logged-in user).
   `bwf status --json` says: `role` is `"box"` or `"device"`.
2. Read-only first: `bwf status --json`, `bwf doctor --json`. Stop on a
   `fail` and report its `fix`.
3. Use `--json`, pass every choice as a flag, never wait without a deadline
   (poll every 10 s; wrap `--wait` in `timeout`).

## Tasks

| You are asked to | File |
|---|---|
| Start with a new box: name, web password, recovery sheet | [01-set-up-a-box.md](01-set-up-a-box.md) |
| Invite a friend to pair (make an invite) | [02-send-an-invite.md](02-send-an-invite.md) |
| Pair with a friend's invite | [03-accept-an-invite.md](03-accept-an-invite.md) |
| Add a laptop: the box's code | [04-enrol-a-device-from-the-box.md](04-enrol-a-device-from-the-box.md) |
| Add a laptop: use the code on the laptop | [05-enrol-a-device-from-the-laptop.md](05-enrol-a-device-from-the-laptop.md) |
| Change what a box backs up | [06-edit-backups-on-a-box.md](06-edit-backups-on-a-box.md) |
| Choose a laptop's folders and schedule | [07-edit-backups-on-a-laptop.md](07-edit-backups-on-a-laptop.md) |
| Back up now, and check it | [08-trigger-a-backup.md](08-trigger-a-backup.md) |
| Restore files | [09-trigger-a-restore.md](09-trigger-a-restore.md) |

Typical order: 01, then 02 or 03 (pair), then 06 and 08 (first set and
backup), then 04 and 05 and 07 for each laptop, and 09 to test a restore.

## Hard rules

- **Secrets**: invite strings (`bwf1:`), device codes (`bwfdev1:`), the web
  setup token, sign-in links, the recovery sheet, the restic password and
  every password. Never log them, write them to a file, a commit or a
  chat other than with the human who needs them. Pass by stdin
  (`bwf accept -`, `bwf web password`) or an environment variable. Do not run
  `bwf recovery show`, `bwf web token` or read `docker logs bwf` yourself.
- **The human decides, and you ask first**: the six-word phrase comparison
  after pairing (they call the friend), accepting an invite from an
  unnamed source, quotas, names, passwords, which friends get copies, which
  folders, confirming a laptop that continues an earlier set, revoke,
  unpair, block, replace, any deletion (`--delete-now`, `--purge-friends`,
  `set purge`, `hold ... approve`, lowering `--keep-*`), restoring over
  existing files, `sudo`, forgetting a box on a laptop.
- **Never answer a bwf question for the human**: no piped `y`, no `--yes`,
  no `--confirm-name`, no `--without-proof`, no `--override-freeze`.
- **Always give the friends flag** to `set create` and `device add`:
  `--to FRIEND`, `--all-friends` or `--home-only`. With none and no
  terminal, data stays on this box only.
- **Single use**: an invite and a device code work once and expire (24 h).
  Do not retry them; make a new one.
- **Verify, do not assume**: `accept` can exit 0 before the tunnel is up;
  `set run` returns before the backup ends; read the state with
  `status --json`, `set show --json`, `backup --json`.
- Report with the real error text (never with a secret) and what you did.
