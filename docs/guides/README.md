# Guides

Your clients back up to your server; your server keeps a copy at a
friend's server.

There are two sets of guides, one task per file:

- **Guides for people** (`human/`): short steps with pictures of the web
  pages and real examples from a terminal.
- **Guides for AI agents and scripts** (`agents/`): the same tasks, written
  for a program that runs `bwf` for you. They say what to check first, which
  answers to read and what an agent must never do alone.

The words: your **server** is the always-on computer at home that keeps
your backups. A **client** is a laptop or desktop that backs up to your
server. A **friend** is another person's server that keeps a copy of your
backups (and you keep a copy of theirs). You **connect** a client to your
server with a **connection code**. The **meeting point** is a small public
service that helps two servers find each other.

## Guides for people

| Guide | What it does | Where |
|---|---|---|
| [1. Set up a server](human/01-set-up-a-server.md) | Install bwf on the always-on computer, choose a password, name it | server |
| [2. Send an invite](human/02-send-an-invite.md) | Make an invite for a friend | server |
| [3. Accept an invite](human/03-accept-an-invite.md) | Pair with a friend's invite, compare the six words | server |
| [4. Connect a client: on the server](human/04-connect-a-client-from-the-server.md) | Make a connection code for a laptop | server |
| [5. Connect a client: on the client](human/05-connect-a-client-from-the-client.md) | Install bwf on the laptop and paste the code | client |
| [6. Change backups on a server](human/06-edit-backups-on-a-server.md) | Backup sets: folders, friends, schedule, how long to keep | server |
| [7. Change backups on a client](human/07-edit-backups-on-a-client.md) | Folders, schedule, pause | client |
| [8. Back up now](human/08-trigger-a-backup.md) | Start a backup and check that it worked | server, client |
| [9. Restore files](human/09-trigger-a-restore.md) | Bring files back, from your server or a friend's copy | server, client |

The pictures are in [img/](img/) and the terminal examples in
[examples/](examples/). Both are made by `scripts/docs-screenshots.sh`
(see [img/README.md](img/README.md)). The Windows pictures are taken by
hand: [docs/dev/screenshots-windows.md](../dev/screenshots-windows.md).

## Guides for AI agents and scripts

Start with [agents/README.md](agents/README.md) (how to run `bwf`, the
rules, the secrets) or the single skill file
[agents/SKILL.md](agents/SKILL.md).

| Guide | Task | Where |
|---|---|---|
| [01-set-up-a-server.md](agents/01-set-up-a-server.md) | Check a new server, name it, web password, recovery sheet | server |
| [02-send-an-invite.md](agents/02-send-an-invite.md) | Make an invite for a friend | server |
| [03-accept-an-invite.md](agents/03-accept-an-invite.md) | Pair with a friend's invite | server |
| [04-connect-a-client-from-the-server.md](agents/04-connect-a-client-from-the-server.md) | Make a connection code for a client | server |
| [05-connect-a-client-from-the-client.md](agents/05-connect-a-client-from-the-client.md) | Use the code on the client | client |
| [06-edit-backups-on-a-server.md](agents/06-edit-backups-on-a-server.md) | Create and change backup sets | server |
| [07-edit-backups-on-a-client.md](agents/07-edit-backups-on-a-client.md) | Folders and schedule of a client | client |
| [08-trigger-a-backup.md](agents/08-trigger-a-backup.md) | Back up now, and check it worked | server, client |
| [09-trigger-a-restore.md](agents/09-trigger-a-restore.md) | Restore from the server, or from a friend's copy | server, client |

## More

- [docs/user-guide.md](../user-guide.md): everything in one place, with
  troubleshooting.
- [docs/clients.md](../clients.md): clients and the tray in detail.
