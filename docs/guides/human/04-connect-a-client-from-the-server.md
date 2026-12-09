# 4. Connect a client: on the server

Your clients back up to your server; your server keeps a copy at a
friend's server.

A **client** is a laptop or desktop that backs up to your server. To
connect one, your server makes a one-time **connection code**. You then
paste the code on the client ([5. Connect a client: on the
client](05-connect-a-client-from-the-client.md)). This guide makes the
code.

## What you need first

- Your server is set up ([1. Set up a server](01-set-up-a-server.md)).
- A name for the client, for example "Alex's laptop". It must not be the
  name of another client or backup set.
- Which friends keep a copy of this client's backups. With none, the
  backups stay on your server only and are lost with it.
- A way to carry the code to the client: a message to yourself, for
  example.

In Docker, type `docker exec bwf bwf` where the examples say `bwf`.

## Steps

### 1. Make the connection code

On your server's web page, open **Clients**, then **Add a client**.

![The Clients page before any client: No clients yet, and the link Add a client](../img/14-server-clients-empty.png)

Type the client's name. Tick the friends that get a copy of its backups
(if you have exactly one friend that friend is already ticked, and you can untick it; with more, nothing is ticked for you). A storage limit is optional. Choose how long
the code works: 24 hours or 1 hour. Then choose **Make a connection
code**.

![The page Add a client: the name Alex's laptop, the friend Server B ticked, no storage limit, the code works for 24 hours, and the button Make a connection code](../img/15-server-client-new.png)

The next page shows the code **once**:

![The page Connection code for Alex's laptop: the code (shown here as a placeholder), the command bwf connect CODE for the client, and the link Next: see when the client joins](../img/16-server-connection-code.png)

Or in a terminal (from
[examples/05-server-client-add.txt](../examples/05-server-client-add.txt);
the real code is a long string that starts with `bwfdev1:`):

```
$ bwf client add "Sam's laptop" --to "Server B"
Connection code for Sam's laptop: bwfdev1:EXAMPLE-CONNECTION-CODE@rendezvous.example.org
It expires at 2026-12-10 13:31 CST (in 24 hours).
Copies: Server B.
Storage limit: none.
On the client, choose "Connect to a server…" in the bwf tray menu and paste the code, or run: bwf connect bwfdev1:EXAMPLE-CONNECTION-CODE@rendezvous.example.org
The client joins as soon as it uses the code; bwf status then shows it here. Until then anyone with the code can use it: keep it private, or cancel it with: bwf client cancel "Sam's laptop"
```

Useful choices:

- `--to FRIEND` (you can give it more than once), `--all-friends` (every
  friend, also friends you add later) or `--home-only` (this server only).
  At a terminal, with none of the three, `bwf` asks you.
- `--quota 200G` gives the client a storage limit on your server.
- `--expires 1h` makes the code work for less time (from 10 minutes to 24
  hours).

### 2. Keep the code private and carry it to the client

**The code is a secret until it is used.** Whoever uses it first becomes
the client. Send it only to yourself, or to the person whose computer it
is, for example in a private message. It works once.

If you lose it, it cannot be shown again: cancel it and make a new one.
On the Clients page, or in a terminal:

```sh
bwf client cancel "Alex's laptop"
```

It says `The connection of Alex's laptop was cancelled.`

Until the client uses it, the code is listed as waiting:

```
$ bwf client list
Pending connections:
  Alex's laptop  waiting for the client  expires 2026-12-10 13:31 CST  copies: Server B
  Sam's laptop  waiting for the client  expires 2026-12-10 13:31 CST  copies: Server B
```

### 3. Paste the code on the client

Follow [5. Connect a client: on the
client](05-connect-a-client-from-the-client.md). The client joins your
server as soon as it uses the code. There is nothing to confirm on the
server.

### 4. Check the "joined" notice

When a client joins, your server tells you, for seven days: on the home
page, on **Clients**, and in `bwf status` and `bwf doctor`. The notice
says which system joined and when:

![The Clients page with two notices, New client: Alex's laptop (linux/amd64) connected, and the same for Sam's laptop, each with Open its page and It is mine: hide this; below, both clients Connected](../img/21-server-clients-joined.png)

The home page shows the same notice:

![The server's home page with the New client notices above the friends and backup sets](../img/23-server-home-notice.png)

- **It is your computer:** choose **It is mine: hide this**.
- **It is not yours:** someone else used your code. Remove that client at
  once: open its page and choose **Remove it**, or run
  `bwf client revoke "Alex's laptop"`. A stranger with your code gets only
  an empty space of their own on your server, never your files. Then make
  a new code.

Or in a terminal (from
[examples/08-server-client-joined.txt](../examples/08-server-client-joined.txt)):

```
Clients: 2 (2 backed up within their alert period)
  notice: Alex's laptop (linux/amd64) connected on 2026-12-09 13:31. Not yours? Remove it: bwf client revoke "Alex's laptop". Yours? Hide this: bwf client dismiss "Alex's laptop"
```

`bwf client dismiss "Alex's laptop"` hides the notice. It says `The
notice that Alex's laptop joined is hidden. bwf client list still shows
it.`

## What you should see

The client is on **Clients**, **Connected**. Its page shows its state,
its six words and its backup set:

![The page of Alex's laptop on the server: the New client notice, Connected, the six words of this link, and its backup set Alex's laptop, copied to Server B](../img/22-server-client-page.png)

The six words on this page are for information: the client shows the same
words. You do not need to compare them.

Or in a terminal:

```
$ bwf client list
NAME           CONNECTION  LAST BACKUP  LAST SEEN             SIZE    LIMIT  COPIES    SET
Alex's laptop  connected   never        2026-12-09 13:31 CST  8.1 KB  none   Server B  1adac00e
Sam's laptop   connected   never        2026-12-09 13:31 CST  8.1 KB  none   Server B  f5f705cb
```

"never" under LAST BACKUP is normal: **nothing is backed up until folders
are chosen on the client** ([7. Change backups on a
client](07-edit-backups-on-a-client.md)).

## If something goes wrong

- **"the name Alex's laptop is already used by a client, a connection or
  a backup set".** Choose another name.
- **"4 connection codes are already waiting; cancel one first: bwf client
  cancel NAME (see bwf client list), or Clients in the web UI".** Cancel
  codes nobody will use.
- **`--expires: give a time from 10m to 24h, like 30m, 1h or 24h`.** Use
  a time in that range.
- **The client never joins.** The code may have expired (24 hours at
  most) or been cancelled: it is then in neither list of `bwf client
  list`. Make a new code. If your server was off when the client used the
  code, the client joins when the server is back.
- **A client you do not know joined.** Remove it:
  `bwf client revoke "NAME"` (it asks you to type the name), or **Remove
  it** on its page.

The one case that needs a confirmation is a code that continues an earlier
client's backups (for a reinstalled or replaced laptop): see
[docs/clients.md](../../clients.md#a-new-client-a-reinstalled-client-a-new-server).

## Next

- [5. Connect a client: on the client](05-connect-a-client-from-the-client.md)
- [7. Change backups on a client](07-edit-backups-on-a-client.md)
