# 2. Send an invite

Your clients back up to your server; your server keeps a copy at a
friend's server.

To become friends, one of you makes an **invite** and the other accepts
it. This guide makes the invite. Your friend then follows
[3. Accept an invite](03-accept-an-invite.md).

## What you need first

- Your server is set up and named ([1. Set up a server](01-set-up-a-server.md)).
  Your friend sees its name.
- A friend who runs bwf on their own server, or is willing to set one up
  (the link in step 2 explains it to them).
- How much space you offer your friend on your server, for example 500G.
  Sizes are decimal, like disk labels: 500G is 500 gigabytes; 1.5T is
  allowed. Not sure? bwf suggests an amount (step 1).
- A way to send your friend a message: a chat app you both trust.

In Docker, type `docker exec bwf bwf` where the examples say `bwf`.

## Steps

### 1. Make the invite

On your server's web page, open **Friends**, then **Invite a friend**.
Type the space you offer, then choose **Make an invite**. When your server
has backups, the field is already filled in: their size here times one
and a half, rounded up (for example 150 GB for 84 GB of backups). Ask your
friend to offer you about that much; offering each other the same is
fair. The page also says how much is free on your server; offering more
than that asks you to tick **Offer it anyway**.

![The page Invite a friend: the field Space you offer with 10G typed in, and the button Make an invite](../img/08-server-invite-form.png)

Or in a terminal:

```
$ bwf invite --quota 10G
Send this invite to your friend (it works once, until 2026-12-10 13:31 CST):

bwf1:EXAMPLE-INVITE@rendezvous.example.org

You offer 10 GB. Invite ID: a6ea31badd45754f0d9e1e6bbc06a7e7 (cancel with: bwf invite --cancel a6ea31badd45754f0d9e1e6bbc06a7e7)

Or send this link; its page tells your friend what the invite is and what to do:

https://backupwithfriends.com/i#bwf1:EXAMPLE-INVITE@rendezvous.example.org

A message ready to send (bwf invite --message prints only this):

Would you back up with me? Backup With Friends (bwf) lets our home servers keep an encrypted copy of each other's backups: ...
```

(from [examples/02-server-invite.txt](../examples/02-server-invite.txt);
the real invite is a long string that starts with `bwf1:`.) Without
`--quota`, in a terminal, `bwf invite` says how much your backups take and
asks, with the suggested amount as the answer to Enter:

```
Your backups on this server take about 84 GB. With room to grow, ask your friend to offer you about 150 GB.
Space you offer your friend on this server [150 GB]:
```

### 2. Send it to your friend

The page shows the invite **once**. Copy it and send it to your friend in
a chat you trust.

Easier for a friend who is new to bwf: under **A message to send**, the
page has one paragraph ready to send. It says what bwf is (your servers
keep an encrypted copy of each other's backups), the space you offer,
when the invite expires, a link, and the invite itself. Choose **Copy
message** and paste it into the chat. In a terminal, `bwf invite --quota
10G --message` prints only the message.

The link, `https://backupwithfriends.com/i#bwf1:...`, opens a page that
explains what you are asking, what to do with or without a bwf server, and
the six words. Its **Open my server's page** button opens Accept an invite
on your friend's own server with the invite filled in. The invite is the
part after the `#`: a browser never sends that part to the website, and the
page reads it only in your friend's browser.

![The page Invite created: the invite in a box (shown here as bwf1:EXAMPLE-INVITE@rendezvous.example.org), valid for 24 hours, for one friend only](../img/09-server-invite-created.png)

**Keep it private.** Whoever uses the invite first becomes your friend.
It works once, for 24 hours. Do not post it anywhere public.

### 3. Wait for your friend, then compare six words

Choose **Watch whether your friend has accepted it**, or open **Friends**
later. When your friend has accepted, their server appears there, and
its page shows **six words**, the verification phrase. Call your friend
and read the six words to each other: see
[3. Accept an invite](03-accept-an-invite.md#3-compare-the-six-words-by-phone).

Or in a terminal: `bwf status` lists the friend under "Friends", and
`bwf friend "Server B"` shows the six words on the line
"verification phrase".

### Optional: call the friend something else

The name on **Friends** is the one your friend's server gave itself when you
paired. If they rename their server later, yours keeps the old name. To
change it on your server only, open the friend's page and use **Call this
friend**, or run `bwf friend rename "Box B" "Server B"`. Nothing else changes.

## What you should see

Your friend's server is in the list on **Friends**, **Connected** (here
on Server B's page, which lists Server A):

![The Friends page of Server B: Server A, Connected, with how much each of you stores on the other's server](../img/13-server-friends-b.png)

The warning "not initialised yet" on this picture is explained in
[guide 3](03-accept-an-invite.md#what-you-should-see).

Or in a terminal (from
[examples/04-server-accept-other-side.txt](../examples/04-server-accept-other-side.txt)):

```
Friends:
  NAME      CONNECTION  LAST SEEN             MY DATA THERE  THEIR DATA HERE  REPOSITORY
  Server B  connected   2026-12-09 13:31 CST  0 B of 10 GB   0 B of 10 GB     rest:http://127.0.0.1:8431/
```

Connecting usually takes seconds, and up to a minute or two when both
servers are behind home routers.

## If something goes wrong

- **You lost the invite, or sent it to the wrong person.** Cancel it while
  nobody has used it: `bwf invite --cancel ID` (the ID is in the output
  above, and in `bwf status`). It says `Invite cancelled.` Then make a new
  one.
- **"10 invites are already waiting; cancel one first (bwf invite --cancel
  ID)".** Cancel old invites you no longer need.
- **"this server's display name is not valid; set one with: bwf settings
  --display-name NAME".** Name your server first (guide 1, step 3).
- **`--quota: size "..." is too large (at most N bytes)`.** Offer less space.
- **`invite needs --quota, the space you offer the friend (for example
  --quota 500G)`.** Add `--quota` with a size such as `500G`.
- **Your friend gets "invite not found" or "this invite has already been
  used or cancelled, or it has expired".** The invite is dead (used, more
  than 24 hours old, or cancelled). Make a new one. If neither of you used
  it, someone else may have: look at **Friends** for a server you do not
  know.
- **The friend does not connect.** Run `bwf diagnose`. It checks the
  meeting point and your network, and says why a friend is not connected.
  A forward of UDP port 41820 on your router to the server helps. See
  [the user guide, section 9](../../user-guide.md#9-troubleshooting).

## Next

- [3. Accept an invite](03-accept-an-invite.md): what your friend does, and
  the six words.
- [6. Change backups on a server](06-edit-backups-on-a-server.md): choose
  which backups go to your new friend.
