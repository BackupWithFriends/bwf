# Threat model

This page says, for each kind of attacker or accident, what they can do
and what they cannot, and which risks remain. It collects what the
design documents already establish; it claims nothing new. After each
claim, the source is named: `plan` is `backup-with-friends-plan.md`,
`protocol` is `docs/protocol.md`, and `§N` is a section of
`docs/dev/contracts.md`. Where a claim has not been verified on every
system, it says so.

## What is being protected

- **Your files and their history** (backup sets), on your server and in
  the copies on your friends' servers.
- **The household key** (and its 42-word recovery sheet): it lets a server
  read every set of the household. It exists only on the server and on the
  sheet (§22.6, §24.16).
- **The server's keys**: its WireGuard key and each pairing's secret, in
  the state file.
- **Control over the off-site copies**: deleting, freezing, unpairing.
- **Availability**: that your friend's server can be reached, and that your
  copy is still there when you need it.

## How the pieces fit, in one paragraph

Your clients back up to your server; your server keeps a copy at a
friend's server. Your files are encrypted by restic on your own server
before anything leaves it, so a friend's server stores ciphertext (plan
§1, `docs/design/product-model.md` §1). Servers talk through a WireGuard
tunnel with a preshared key derived from the pairing (plan §15.3;
protocol §5), and reach only two ports of each other: storage (8000) and
control (8001) (protocol §12.3). A meeting point (the `bwf-rendezvous`
service) helps servers find each other and keeps no state on disk
(protocol §10; `self-hosting.md`). Clients (the computers that back up to
a server) reach only their own backup set on it (protocol §11A, §12.4).

## A curious friend

Can learn (protocol §12.1): your display name, public key and addresses,
and the size and times of what you store with them, and how many sets
you keep there, by id only. They can see when you back up and how much.

**Cannot:** read your backup contents (restic encrypts them before
upload); learn your sets' labels or source paths (set labels are never
sent, §19.8); reach anything but the two in-tunnel ports; reach other
friends; read other friends' data on their own server (protocol §12.1,
§12.3). They never receive a key (`docs/design/product-model.md` §4).

**Residual:** they can see the volume and timing of your backups, and the
sizes of the files' encrypted pieces. A friend with an administrator
account on the machine that runs your server (for example if you share
it) is not just a friend but a compromised server (below).

## A compromised or careless friend's server

Whoever controls your friend's server, or has its web password, can delete
or withhold your copy there. That was always possible, because the data
is on their disk (§22.6, §23.13). What bwf adds:

- **They can read only ciphertext.** Your data is not exposed by
  their server being stolen or hacked (plan §1).
- **Deletes are held.** What your server deletes from your copy on theirs is
  held for the delete-protection period (default 30 days, minimum 7, or
  until your friend approves) before it is removed for good (§21.2, G1).
  That protects you from a compromised *source* server, not from a
  compromised *storing* server.
- **The storing server's owner can always remove data from their own server**
  (owner decision, 2026-12-06, `DECISIONS.md`). With the admin password,
  the typed friend name and an override when you froze the data, they can
  delete your held files, or your whole area, at once (§23.13). Your server is
  told, raises an alert by webhook or e-mail, and shows a warning for 30
  days. A modified bwf could suppress the notice: the notice is a
  courtesy of honest software, not a proof (§23.13).
- **A burst of deletions raises an alert** on both servers (more than 20 %
  of a backup, or 10 GiB, or 100 snapshot files, or any key file within a
  day; more than 20 % within a week), by default (protocol §12.3).
- **Storage abuse is bounded**: a friend can fill only the quota it was
  offered, and cannot overwrite stored objects (protocol §12.3).
- **Misdirected handshakes**: a hostile friend chooses the addresses your
  server sends WireGuard handshakes to while the tunnel is down, at most
  about 8 initiations every 5 seconds. A nuisance, not a breach
  (protocol §12.3).

**Residual:** a lost copy. Keep more than one friend and a local copy for
anything you cannot lose. **Social engineering:** someone who convinces
your friend that they are you and that "your server is broken" can have your
copy removed, also over your freeze. The owner accepted this trade-off
(§23.13, `DECISIONS.md` 2026-12-06).

## A compromised machine of yours (ransomware)

**On your server** (the server's account or the server itself is
controlled by an attacker): the attacker has everything the server has: the household key,
the pairing secrets, your files' repositories. They can read all your
backups, and delete your copies on friends' servers into the hold and
unpair (§22.6, §23.13). They **cannot** approve a purge or clear a
friend's freeze, and cannot shorten a hold faster than the rules allow
(§23.13, §25.6.4): a mass deletion survives on your friends' servers for
their hold period, and raises the burst alert there. So the protection is
the friends' held copies, not the server. After a compromise, tell each
friend at once: they can freeze your data there and block the old server, so
that its key stops working (§22.6, protocol §11.3). **Residual:** the household key stays
compromised: there is no key rotation in version 1 (§22.6, known gap).

**On a client** (malware on a connected client): it can read the client's
files directly, which is the larger loss, and it can use the client's
link to the server as a stolen client could (protocol §12.4, §24.16.5). It
**cannot** delete or change a backup on the server (append-only for the
client), reach the server's other sets, a friend, the server's web UI or
its local API (protocol §12.4). Old backups are thinned out by the server
itself by their arrival time, which the client cannot forge (protocol
§11A.6). **Residual:** malware can add junk up to the client's quota
(none by default) and read the history of what the client backed up,
including files deleted from the client earlier (§24.16.4).

## A lost or stolen client

Until you revoke it (`bwf client revoke`), a thief with access to the
client's disk can read the client's backup history on the server,
**including files deleted before the theft**, and add junk up to the
client's quota. They cannot delete or overwrite anything, reach other
sets, friends, the server's web UI or local API (protocol §12.4,
§24.16.4). The set's password is not on the client's disk (§24.9.1).
After revoking, the client's key cannot complete a handshake and its
sessions end (§24.16.4). Full-disk encryption on the client (FileVault,
BitLocker, LUKS) prevents the thief from reading the disk in the first
place.

## A malicious or compromised meeting point

The meeting point (the `bwf-rendezvous` service, yours or the public one)
sees both servers' IP addresses and timing, that two mailboxes belong
together, and message sizes (protocol §12.1). It **cannot** read pairing
messages or endpoint blobs, learn a WireGuard key or the pair secret,
insert itself into a pairing, or read or change backup data
(protocol §12.1; plan §15.1, §15.2). It can refuse service, delay or drop
messages, replay old blobs (ignored), and lie about observed addresses
(the "lying echo"), which can make servers publish a wrong address and
misdirect a bounded number of handshakes (protocol §12.3). A client's
connection code is a 256-bit secret of which it sees only a derived
mailbox id, so it cannot guess the code or read or answer a connection
(protocol §12.4; contracts §29.10). **Residual:** the operator learns that a
household exists, how many clients it has and roughly when they are
online (§24.16.2). You can run your own (`self-hosting.md`). The
meeting point's own log holds no request paths, addresses of the
computers that use it or bodies (`self-hosting.md`).

## A network observer

Sees that a server talks to the meeting point over TLS and to its friend over
WireGuard, and the address echo, which is unencrypted (nonce and observed
address). Cannot read anything inside TLS or WireGuard (protocol §12.1).
An observer who can *forge* echo answers (or controls DNS for the
meeting point) can make a server publish a wrong address (a denial of
service), not make it accept a false friend, because WireGuard authenticates every
packet (protocol §12.1). The echo reply is never larger than its probe, so
it cannot amplify attacks (plan §15.11). A passive attacker who recorded
traffic cannot read it later: the preshared key also hedges against a
future attack on Curve25519 (protocol §12.2).

**The invite string is the root secret** (protocol §12.2). Until it is
used, whoever pastes it first becomes your friend. An attacker who can
read and replace the invite in your chat can pair with both of you; the
six-word verification phrase exposes this, at the cost of a very large
(about 2^48) computation to match it. Compare the six words by phone.
**Residual:** this protection is large and deliberate, not absolute
against a well-funded attacker, and version 1 has no password-
authenticated key exchange (protocol §12.2).

**A connection code is a secret too** (contracts §29). Until it is used or
expires (24 hours by default; `bwf client add --expires 10m` for less),
whoever pastes it first joins your server as a client, with no
confirmation on either side. What they get is a **fenced space**: a new,
empty backup set of their own on your server, up to the code's storage
limit, which they can only add to (and which the server copies to the
friends you chose for that code, within those friends' quotas). They get
**none of your data**: not your server's sets, not other clients' sets,
not your friends' data, not the household key. The server tells you at
once: an event, and a notice for seven days in `bwf status`, `bwf doctor`
and the web pages, "Alex's laptop (windows/amd64) connected on DATE. Not
yours? Remove it: bwf client revoke "Alex's laptop"". Your real client's
attempt fails, which is a second sign. The six words are still shown on
both screens, for information: the meeting point cannot guess the code,
so only someone who has the code could stand in the middle. A code made
to continue an earlier client's set (`--set`, "Continue an earlier
client's backups" on the web) would give that set's whole
history, so the client that uses it gets nothing from the set until you
confirm it on the server (`bwf client confirm "Alex's laptop"`, or
Confirm on the web page with the admin password), after checking that it
shows the same six words. A stranger with such a code gets a waiting
client and no data; it is removed after seven days if you do not confirm
it, and you can reject it at once with `bwf client revoke`.
**Residual:** a stranger with a stolen code can fill the space up to its
limit until you revoke it.

## The invite link and message

An invite can also be sent as a link, `https://backupwithfriends.com/i#INVITE`,
inside a ready-made message (contracts §34). A link is the invite: treat
it as the same secret.

- **The website does not receive the invite.** A browser does not put the
  part of an address after `#` (the fragment) in its request, so a visit to
  the link sends the website only `/i`. The page's script reads the invite
  in the browser and makes no request with it (no network calls, no
  storage, no logging; the page's Content-Security-Policy allows no
  connections, and a packaging test checks the script).
- **Chat apps.** Many chat apps fetch a link to show a preview. That fetch
  does not send the fragment to the website either. But the chat service
  holds the whole message, link included, exactly as it holds a bare
  invite: sending the link instead of the invite does not change who on
  the chat's path can read it.
- **Browser history.** The browser that opens the link keeps the whole
  address, fragment included, in its history (and in synced history). The
  `/i` page leaves the fragment in the address bar so that a reload or a
  bookmark still works. The server's Accept page removes it from the
  address bar once it has filled the field, which does not remove it from
  history already written. An invite found in a history is useless once it
  has been used or after 24 hours.
- **The website serves the script.** Whoever controls
  `backupwithfriends.com` could serve a script that sends the invite
  elsewhere. That is the same trust as downloading bwf from the website, with
  one more consequence: the website and the default meeting point have the
  same operator, so a malicious page would hand the invite's secret to the
  party that plan §15.1 keeps it from. With it, that operator could accept
  the invite first, or show the friend another invite of its own and stand
  in the middle. **The six words expose both.** In the first case the
  friend's own accept fails ("already used"). In the second, the two servers
  show different words. Matching them costs about 2^48 work, as for any
  swapped invite. Nothing in bwf needs the page: the message carries the
  bare invite too, for anyone who prefers to paste it.
- **A swapped link.** Someone who can change the message can change the
  link and the invite alike. As for a bare invite, the six words expose it.
- **Prefill only.** Anyone can make a link that opens a server's
  `/accept/link#INVITE` (and so `/accept`) with an invite of their
  choosing. The Accept page only fills the field; nothing is submitted.
  But the space field is already filled with the suggested amount, so a
  signed-in person is **one click** (**Accept and pair**) from pairing with
  whoever made that invite. The question is who sent the link, as for a
  bare invite; the six words still show the other side is not the friend
  they think. The sign-in that may come first follows
  only the fixed path `/accept` afterwards (no open redirect). The
  fragment travels in the browser only, never to the server.
- **An expired or used invite is harmless.** The page cannot tell. Accepting
  it fails with "invite not found" or "already been used".
- **What the page does not claim.** The invite carries neither the space
  offered (it is in the encrypted pairing message) nor its expiry (the
  inviting server and the meeting point keep it), so the page states
  neither. The message, written by the inviting server,
  does.

## Another account on the server

**A person who cannot run commands as `bwf`'s group** (a non-member): on a
server installed from a package, the data directory `/var/lib/bwf` is mode
0700 and the state file 0600, owned by the service account (plan §15.10,
§27 intro). The socket `/run/bwf/bwfd.sock` is mode 0660, group `bwf`:
a non-member cannot open it and gets a message that names the group
(§27.4.1, §27.4.3). The socket is made under a temporary name and given
its mode and group before it gets its final name, so no other account can
connect in between (§27.4.1). A non-member can still see that `bwfd`
runs, its ports, and its web UI, which needs the admin password.

**A member of the group `bwf` is an administrator of the server** (owner
decision 2026-12-08, `DECISIONS.md`; §27 intro). Whoever can open the
socket can replace the web password, create and edit sets, restore files,
and unpair friends (§26.9.1). Group membership does **not** give read
access to the data directory or the state file (the data directory
stays 0700); it gives control of `bwfd`. By default `bwfd` reads only
what the account `bwf` may read (§27.5.4). If you install the optional
read-everything drop-in, every member can read every file on the machine
through a backup set and a restore (§27.5.4, §27.18 item 4): give the
group only to people who may.

**The sign-in link** ("Open bwf", `bwf web open`) is bound to the account
that asked for it, on Linux: the web server looks up the browser's
connection in the kernel's TCP table and accepts the link only when it
belongs to the same user id as the caller of the socket (protocol §12.5,
§26.9.2). Another account that reads the link from a process list cannot
use it, and the refusal does not spend it. **Residuals:** on macOS and
Windows this account check does not exist yet; those systems are relied on to hide one account's
program arguments from another, which has not been verified there
(protocol §12.5, §27.18 item 3). In Docker the link is always refused
(the browser's connection is not inside the container) and you sign in
with the password (protocol §12.5).

**First run** (contracts §28.2, owner decision 2026-12-08). Before an
admin password exists, the same link is a **setup link**: it leads to a
page where the user only chooses the password, with no setup token. So,
in this state, the proof of ownership is control of the local API socket
(the link) or of the log (the setup token). The socket's caller could
already read the token (`bwf web token`) and set the password (`bwf web
password`), so the link gives it nothing new. The link keeps every rule
above: it works once, for 60 seconds, from this computer only, and its
URL is never logged. Using it gives that browser 10 minutes to choose the
password, bound to its own cookie. The kind of link is fixed when it is
made: a link made after a password exists only signs in, and can never
set or replace a password. Setting any password voids every link. Someone
on the network still needs the setup token. **Residual, higher in this
state:** on macOS and Windows, where the account check does not exist
yet, another account that got hold of the link first could choose the
first admin password, not only open a session. If that happens, your
own link is refused as expired or used, and you are never asked to
choose a password. Set a new one with `bwf web password`, which also
signs every browser out. The setup token remains the other way. A link can also name the page it opens (such as
`/snapshots`); that page is kept by `bwfd` with the link, never put in the
URL, and must be a page of the web UI, so it cannot send a browser to
another site.

**On a client**, the per-user `bwfd` has a 0600 socket in a 0700 data
directory, so other accounts cannot open it (§24.16.6, §26.9.1); on Windows
the profile folder's access list is relied on, not verified (§26.9.1).
The client's web UI, on `127.0.0.1:8420` by default, asks for the admin
password; other accounts that reach the port cannot sign in without it
(protocol §12.4). Because it uses plain HTTP on this computer, the password
and the session cookie cross the loopback interface unencrypted,
readable only with administrator rights, and browsers send the cookie to
any other web server on `localhost` the same browser visits (§25.1.3).
Sign out when done, and do not use the same browser for local web
servers you do not trust.

## Another account on this computer

What a second account on the same computer (a family member's login, a
guest, a program running under another account) can and cannot do
depends on how bwf is installed (contracts §35).

**A per-user install** (the Windows and macOS user packages, a client
started by the tray, `bwfd` run by hand): the socket is the owner's
alone and the data directory is private to the owner, as above ("On a
client"). Another account cannot use `bwfd`, cannot read the state file,
and sees neither status nor settings. It can see that `bwfd` runs and
reach its loopback ports: the web UI needs the admin password, and on a
server the friends' restic forwarders (below) answer anyone on the
computer.

**A Linux server from the packages**: as in "Another account on the
server" above. The group `bwf` decides: a member is an administrator, a
non-member cannot open the socket. **Residual:** the per-friend restic
forwarders listen on loopback **without a token** (§19, §35.12), so any
account on the computer can use them to read and add to this server's
copies at its friends. What it reads is encrypted with the household key
it does not have; it can append, and it can ask for deletes, which go to
the friend's delete hold (§21), not away at once. This gap is known and
listed (contracts §35.12).

**A system install on Windows or macOS** (bwf installed for all users,
`bwfd --service`, contracts §35): the service runs as LocalSystem or
root by default (§35.3). Its data directory is readable only by the
service account and administrators: on Windows a protected access list
(SYSTEM, Administrators, the service account), on macOS mode 0700
(§35.5). Every account may connect to the socket, and `bwfd` decides per
connection who is calling (§35.4):

- **Administrators of the computer** (the Windows Administrators group,
  also from an ordinary, not elevated window; the macOS `admin` group)
  and the service account may do everything, as the group `bwf` on
  Linux.
- **Every other account** gets the status and the alerts, the two
  things the tray shows, and nothing else: every other request,
  including the web UI's sign-in link, restores, folder browsing and
  settings, answers "Only an administrator of this computer can do
  this." The status it sees has no restic repository URLs. It can see
  your friends' names, the sets' names and their state, and the data
  directory's path; not their contents.
- If `bwfd` cannot tell who is calling, the caller gets the status only.
- **The forwarder token.** In a system install each friend's restic
  forwarder needs a token (HTTP Basic `bwf:TOKEN`, 32 random bytes per
  forwarder, made at each start of `bwfd`, kept in memory only). So
  another account cannot use the forwarders, unlike on a Linux server.
  `bwfd`'s own restic gets the token in its environment, never in its
  command line, which other accounts can read. Administrators see it in
  the repository URL (`bwf friend NAME`); a restic command of yours that
  uses that URL stops working when `bwfd` restarts, because the token
  changes.
- **Windows: the process-id window.** On Windows `bwfd` learns the
  caller from the connection's process id: it opens that process at
  once and reads its account while the connection is open, holding the
  process so that its id cannot be reused during the check. What
  remains: a caller that connects, hands its connection to another
  process of its own and exits before `bwfd` opens it; if, in that
  moment, a new process of an administrator got the same process id,
  the caller would be taken for an administrator. This needs precise
  timing and luck with process ids; it is accepted for now (§35.4). A
  named pipe, whose server can ask Windows who the client is, would
  close it.
- **The sign-in link** ("Open bwf") is made only for administrators in a
  system install. Its binding to the caller's account (the browser's
  connection must belong to the same account) exists on Linux only
  (§26.8): on Windows and macOS an administrator's link could be used by
  another account's browser that got the link within its 60 seconds,
  from the program arguments of the browser it was given to. The web UI's
  password login is unchanged: whoever knows the password.

**What no install protects against:** an administrator of the computer,
or anyone who can act as the service account, controls bwf and can
read what it reads (every folder, as backup software usually can).

## Someone on the home network (LAN)

A server's web UI listens on every address, on TCP 8420, with HTTPS (a
certificate the server made, or one from Let's Encrypt). It requires an
admin password of at least 12 characters, protects against cross-site
request forgery, and rate-limits sign-in attempts (plan §15.9; §20.5,
§20.6). Sessions expire after 30 minutes idle, 12 hours at most, and all
end when the password changes (§20.6). The self-signed certificate means
your browser cannot tell your server from an impostor on the LAN unless you
compare the fingerprint (`bwf web`). A browser on the server itself
(connecting from loopback to loopback, as the tray's "Open bwf" does) is
served plain HTTP instead, like a client's UI: the password and the
session cookie cross the loopback interface unencrypted, readable only with
administrator rights, and that browser sends the cookie to other web
servers on `127.0.0.1` it visits (§25.1.3; a session made over plain HTTP
is not accepted over HTTPS, nor the reverse). Anyone on the LAN can attempt to
guess the password (rate-limited) or flood the port. **Do not forward
TCP 8420 from the internet** unless you also use a trusted certificate
and a strong password. The one-time sign-in link works only from
loopback on the server itself (§26.9.2). A LAN neighbour also sees the
UDP traffic between your server and your clients and friends, which is
WireGuard (§24.16.3).

## The supply chain

- **Unsigned packages.** The `.deb`, `.rpm`, MSI and macOS package are
  not signed (owner decision, 2026-12-08). Check each file's SHA-256
  against `SHA256SUMS` from a source you trust, or build them yourself
  from the source (`building.md`). macOS and Windows warn about unsigned
  installers by design. Signing steps for the owner are in `building.md`.
- **No automatic updates.** Nothing updates itself. A release is installed
  by a person.
- **restic is bundled**, version 0.18.1, from the official release
  binaries, checked against checksums recorded in the repository, which
  were taken from the release's signed checksum list (§27.12). It is run
  as a child program and never linked into bwf. The bundled copy is used
  in preference to your distribution's older restic (§27.4.4). Upgrading
  it is a decision of its own (§27.12).
- **Pinned build inputs.** The release script builds in a container image
  of the Go toolchain and uses base images for the Docker image and the
  packaging tools, each pinned by its content digest (§27.14.2).
  The release's `BUILDINFO.txt` records them. Go modules are checked
  against `go.sum` (§27.13.2). The third-party notices list every linked
  module and the build fails if a new one appears unreviewed (§27.13.3).
- **The Docker image** is built on a minimal base without a shell or
  package manager, runs as a non-root user, and holds only `bwfd`, `bwf`,
  restic and licence files (§27.8.1).
- **Reproducibility.** Binaries and archives are built to be bit-for-bit
  reproducible with the pinned toolchain; packages, images and the MSI are
  checked and reported, not guaranteed (§27.14.3).
- **No publishing.** Nothing is uploaded by the build (§27 intro).

## Secrets, logs and files at rest

- The server's state file holds the server's private key, each pairing's
  secret, and pending invites' secrets. It is written atomically, mode
  0600, in a 0700 directory (plan §15.10; protocol §12.3). It does not
  hold the restic passwords of sets: they derive from the household key
  and are given to a client only inside the tunnel, per run (§24.9.1).
- Secrets are never written to logs: not the admin password, session
  cookies, invites, recovery words, webhook URLs or passwords. The one
  exception is the **one-time setup token**, printed once while no admin
  password exists, and void once a password is set (§20.14).
  The sign-in link and the first-run setup link are never printed or
  logged (§26.9.2, §28.2).
- A client's tray shows desktop notifications (§28.6): the server's name and
  a backup's error message, never a secret. The desktop may show them on
  the lock screen; untick "Notifications" to stop them. The tray's
  settings file (`bwf/tray-….json` in the user's configuration folder,
  0600) holds only the settings and what was already told.
- `bwf doctor` and the checklist at the top of the web page Diagnostics
  (§28.7) only read. They answer for whoever may open the local socket or
  sign in, show folder names, the server's name and addresses, and what
  restic's error said, never a key, password, token or link. `bwf doctor`
  asks the web page for `/login` and sends nothing else. For `https` on
  this computer it does not check the page's own certificate. For any
  other address it accepts only the certificate `bwfd` says it serves
  (by its SHA-256) or one that is valid for the address; with any other
  it warns that something else answers there.
- The recovery sheet is the household key in 42 words: anyone holding it
  can read all your backups wherever they obtain a copy; it alone does not
  give them any copy (§22.6).
- A stolen server (or its disk, if not encrypted) gives the thief the
  household key and your server's identity. Use full-disk encryption on the
  server's storage if your threat model includes theft of the machine, and
  ask a friend to block the old server (`bwf block`) to cut it off (§22.6).

## What bwf does not protect against

- A friend who deletes your copy. Keep more than one copy.
- Losing both the server and the recovery sheet: your friends' copies are
  then unreadable (the sheet is the only other holder of the key).
- Someone who has your server's administrator access or its state file.
- Analysis of when and how much you back up, by your friend or the
  meeting point.
- Both households behind carrier-grade NAT without IPv6: bwf has no relay
  and says so (plan §2).
- The household key cannot be changed in this version (§22.6).

## Where to read more

- `protocol.md`: the exact messages and what each party learns (§12).
- `dev/contracts.md`: the analyses cited above, with the reasons.
- `user-guide.md`, `clients.md`, `self-hosting.md`: how to run it.
