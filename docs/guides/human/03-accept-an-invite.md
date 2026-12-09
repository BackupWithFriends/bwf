# 3. Accept an invite

Your clients back up to your server; your server keeps a copy at a
friend's server.

Your friend made an invite on their server and sent it to you
([2. Send an invite](02-send-an-invite.md)). This guide pairs your server
with theirs. Then you compare six words with your friend by phone.

## What you need first

- Your server is set up and named ([1. Set up a server](01-set-up-a-server.md)).
- The invite, a long string that starts with `bwf1:`, or a link
  `https://backupwithfriends.com/i#bwf1:...`, from a friend you
  know, over a channel you trust. **Never accept an invite from someone
  you cannot place**: whoever's invite you accept becomes your friend.
- How much space you offer your friend on your server, for example 500G.
- Your friend's phone number, for step 3.

In Docker, type `docker exec -i bwf bwf` where the examples say `bwf`
(`-i` lets you paste the invite).

## Steps

### Got a link?

Open it. The page explains what your friend is asking and shows the
invite, with a **Copy the invite** button. If your server is running, type
its address (such as `https://192.168.1.10:8420`; on the server itself
`https://localhost:8420` is already there) and choose **Open my server's
page**: your server's **Accept an invite** page opens with the invite filled
in (sign in if it asks; if the invite is not filled in, copy it from the
link's page). Then go on with
step 1 from "type the space you offer". The invite is the part of the link
after the `#`: a browser never sends that part to the website, and neither
page sends it anywhere else.

No server yet? Set one up first ([1. Set up a server](01-set-up-a-server.md)),
and keep the link: the invite in it works once and expires 24 hours after
your friend made it (their message says when). If it expires, ask for a
new one.

### 1. Paste the invite

On your server's web page, open **Friends**, then **Accept an invite**.
Paste the invite, type the space you offer your friend, and choose
**Accept and pair**. The page shows how much is free on your server next
to the field; offering more than that asks you to tick **Offer it
anyway** (you can add space before your friend needs it). In a terminal,
`bwf accept` prints the free space and a warning when you offer more.

![The page Accept an invite: the invite pasted in (shown here as a placeholder), 10G as the space you offer, and the button Accept and pair](../img/10-server-accept-form.png)

Or in a terminal: run `bwf accept --quota 10G`, paste the invite, press
Enter, then Ctrl-D. Reading the invite this way keeps it out of the list
of running programs. From
[examples/03-server-accept.txt](../examples/03-server-accept.txt):

```
$ bwf accept --quota 10G
bwf1:EXAMPLE-INVITE@rendezvous.example.org
^D
Paired with Server A.
Verification phrase: apron pine pilot bridge garden turtle
  (compare it with your friend, for example on the phone; it should be the same on both servers)
They store 10 GB for you; you store 10 GB for them.

Connecting to Server A...
Connected. Your restic repository on Server A:
  restic -r rest:http://127.0.0.1:8431/ init
```

The last two lines are for people who also run restic by hand; you can
ignore them.

### 2. Wait until it is connected

The two servers connect by themselves. It usually takes seconds, and up
to a minute or two when both are behind home routers. `bwf accept` waits
up to about a minute and a half. If it ends with "not connected yet; bwfd
keeps trying in the background. Check with: bwf status", that is not an
error: the server goes on trying.

### 3. Compare the six words by phone

Both servers show the same **six words**, the **verification phrase**.
They are made from the two servers' keys. If someone changed the invite on
its way to you, the words differ.

**Call your friend and read the six words to each other.** Your friend
finds them on their server under **Friends**, on your server's page. You
find them under **Friends**, on your friend's page:

![Server A's page for its friend Server B: the verification phrase, six words in large type, then Connected and the friend's address](../img/11-server-friend-phrase-a.png)

![Server B's page for its friend Server A: the same six words](../img/12-server-friend-phrase-b.png)

Or in a terminal: `bwf friend "Server A"` (use your friend's server's
name) shows them on the line "verification phrase" (shortened here):

```
$ bwf friend "Server A"
Server A
  id                   ...
  connection           connected
  ...
  verification phrase  apron pine pilot bridge garden turtle
```

- **The words are the same:** all is well. You are friends.
- **The words differ:** someone else is in the middle. Do not use this
  pairing. End it (`bwf unpair "Server A"`, or the friend's page), and
  start again with a new invite sent another way.

Do this by phone or face to face, not in the chat that carried the invite.

## What you should see

Your friend's server is on **Friends**, **Connected**, with the space each
of you offers:

![The Friends page of Server B: Server A, Connected, 0 B of 10 GB used each way](../img/13-server-friends-b.png)

Or in a terminal (shortened; from
[examples/03-server-accept.txt](../examples/03-server-accept.txt)):

```
$ bwf status
...
Friends:
  NAME      CONNECTION  LAST SEEN             MY DATA THERE  THEIR DATA HERE  REPOSITORY
  Server A  connected   2026-12-09 13:31 CST  0 B of 10 GB   0 B of 10 GB     rest:http://127.0.0.1:8431/
```

A server with no backup sets of its own shows a warning that your
repository on your friend's server "is not initialised yet". It is about
the restic repository for people who run restic by hand. It goes away when
you make a backup set that goes to this friend
([guide 6](06-edit-backups-on-a-server.md)); if you only store your
friend's backups, you can leave it.

## If something goes wrong

- **"this is not a bwf invite; it should start with bwf1:".** You pasted
  something else. A string that starts with `bwfdev1:` is a connection
  code for a client ([guide 5](05-connect-a-client-from-the-client.md)),
  not an invite.
- **"this bwf invite is not valid; check that it was copied completely".**
  A piece is missing. Copy it again, all of it.
- **"invite not found: it may have expired (invites last 24 hours), been
  cancelled, or the meeting point may have restarted; ask for a new
  invite".** Ask your friend for a new invite.
- **"this invite has already been used or cancelled, or it has expired".**
  Ask for a new one. If you did not use it yourself, tell your friend:
  someone else may have.
- **"this invite was made by this server".** You pasted your own invite.
  Your friend must make one on their server.
- **`no invite given on the command line or standard input`.** In Docker
  you forgot the `-i` in `docker exec -i bwf bwf accept`.
- **`accept needs --quota, the space you offer the friend (for example
  --quota 500G)`.** Add `--quota 500G` (your size).
- **The friend stays "connecting" or "disconnected".** Run `bwf diagnose`.
  A forward of UDP port 41820 on your router to the server helps. If both
  homes are behind carrier-grade NAT with no IPv6, bwf cannot connect
  them and says so. See [the user guide, section
  9](../../user-guide.md#9-troubleshooting).

## Next

- [4. Connect a client](04-connect-a-client-from-the-server.md): back up a
  laptop through your server.
- [6. Change backups on a server](06-edit-backups-on-a-server.md): choose
  which backups your friend keeps.
