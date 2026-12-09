# Threat model

This page says, for each kind of attacker or accident, what they can do
and what they cannot, and which risks remain. It collects what the
design documents already establish; it claims nothing new. After each
claim, the source is named: `plan` is `backup-with-friends-plan.md`,
`protocol` is `docs/protocol.md`, and `§N` is a section of
`docs/dev/contracts.md`. Where a claim has not been verified on every
system, it says so.

## What is being protected

- **Your files and their history** (backup sets), on your box and in the
  copies on your friends' boxes.
- **The household key** (and its 42-word recovery sheet): it lets a box
  read every set of the household. It exists only on the box and on the
  sheet (§22.6, §24.16).
- **The box's keys**: its WireGuard key and each pairing's secret, in the
  state file.
- **Control over the off-site copies**: deleting, freezing, unpairing.
- **Availability**: that your friend's box can be reached, and that your
  copy is still there when you need it.

## How the pieces fit, in one paragraph

Your files are encrypted by restic on your own box before anything leaves
it, so a friend's box stores ciphertext (plan §1, `docs/design/product-model.md`
§1). Boxes talk through a WireGuard tunnel with a preshared key derived
from the pairing (plan §15.3; protocol §5), and reach only two ports of
each other: storage (8000) and control (8001) (protocol §12.3). A
rendezvous service helps boxes find each other and keeps no state on
disk (protocol §10; `self-hosting.md`). Laptops are devices of a box and
reach only their own backup set on it (protocol §11A, §12.4).

## A curious partner (your friend)

Can learn (protocol §12.1): your display name, public key and addresses,
and the size and times of what you store with them, and how many sets
you keep there, by id only. They can see when you back up and how much.

**Cannot:** read your backup contents (restic encrypts them before
upload); learn your sets' labels or source paths (set labels are never
sent, §19.8); reach anything but the two in-tunnel ports; reach other
friends; read other friends' data on their own box (protocol §12.1,
§12.3). They never receive a key (`docs/design/product-model.md` §4).

**Residual:** they can see the volume and timing of your backups, and the
sizes of the files' encrypted pieces. A friend with an administrator
account on the machine that runs your box (for example if you share it)
is not a "partner" but a compromised box (below).

## A compromised or careless partner box

Whoever controls your friend's box, or has its web password, can delete
or withhold your copy there. That was always possible, because the data
is on their disk (§22.6, §23.13). What bwf adds:

- **They can read only ciphertext.** Your data is not exposed by
  their box being stolen or hacked (plan §1).
- **Deletes are held.** What your box deletes from your copy on theirs is
  held for the delete-protection period (default 30 days, minimum 7, or
  until your friend approves) before it is removed for good (§21.2, G1).
  That protects you from a compromised *source* box, not from a
  compromised *storing* box.
- **The storing box's owner can always remove data from their own box**
  (owner decision, 2026-12-06, `DECISIONS.md`). With the admin password,
  the typed friend name and an override when you froze the data, they can
  delete your held files, or your whole area, at once (§23.13). Your box is
  told, raises an alert by webhook or e-mail, and shows a warning for 30
  days. A modified bwf could suppress the notice: the notice is a
  courtesy of honest software, not a proof (§23.13).
- **A burst of deletions raises an alert** on both boxes (more than 20 %
  of a backup, or 10 GiB, or 100 snapshot files, or any key file within a
  day; more than 20 % within a week), by default (protocol §12.3).
- **Storage abuse is bounded**: a partner can fill only the quota it was
  offered, and cannot overwrite stored objects (protocol §12.3).
- **Misdirected handshakes**: a hostile partner chooses the addresses your
  box sends WireGuard handshakes to while the tunnel is down, at most
  about 8 initiations every 5 seconds. A nuisance, not a breach
  (protocol §12.3).

**Residual:** a lost copy. Keep more than one friend and a local copy for
anything you cannot lose. **Social engineering:** someone who convinces
your friend that they are you and that "your box is broken" can have your
copy removed, also over your freeze. The owner accepted this trade-off
(§23.13, `DECISIONS.md` 2026-12-06).

## A compromised machine of yours (ransomware)

**On your box** (the box's account or the box itself is controlled by an
attacker): the attacker has everything the box has: the household key,
the pairing secrets, your files' repositories. They can read all your
backups, and delete your copies on friends' boxes into the hold and
unpair (§22.6, §23.13). They **cannot** approve a purge or clear a
friend's freeze, and cannot shorten a hold faster than the rules allow
(§23.13, §25.6.4): a mass deletion survives on your friends' boxes for
their hold period, and raises the burst alert there. So the protection is
the friends' held copies, not the box. After a compromise, tell each
friend at once: they can freeze your data there and block the old box, so
that its key stops working (§22.6, protocol §11.3). **Residual:** the household key stays
compromised: there is no key rotation in version 1 (§22.6, known gap).

**On a laptop** (malware on an enrolled laptop): it can read the laptop's
files directly, which is the larger loss, and it can use the laptop's
link to the box as a stolen laptop could (protocol §12.4, §24.16.5). It
**cannot** delete or change a backup on the box (append-only for the
device), reach the box's other sets, a friend, the box's web UI or its
local API (protocol §12.4). Old backups are thinned out by the box itself
by their arrival time, which the laptop cannot forge (protocol §11A.6).
**Residual:** malware can add junk up to the laptop's quota (none by
default) and read the history of what the laptop backed up, including
files deleted from the laptop earlier (§24.16.4).

## A lost or stolen laptop

Until you revoke it (`bwf device revoke`), a thief with access to the
laptop's disk can read the laptop's backup history on the box, **including
files deleted before the theft**, and add junk up to the device's quota.
They cannot delete or overwrite anything, reach other sets, friends, the
box's web UI or local API (protocol §12.4, §24.16.4). The set's password
is not on the laptop's disk (§24.9.1). After revoking, the device's key
cannot complete a handshake and its sessions end (§24.16.4). Full-disk
encryption on the laptop (FileVault, BitLocker, LUKS) prevents the thief
from reading the disk in the first place.

## A malicious or compromised rendezvous

It sees both boxes' IP addresses and timing, that two mailboxes belong
together, and message sizes (protocol §12.1). It **cannot** read pairing
messages or endpoint blobs, learn a WireGuard key or the pair secret,
insert itself into a pairing, or read or change backup data
(protocol §12.1; plan §15.1, §15.2). It can refuse service, delay or drop
messages, replay old blobs (ignored), and lie about observed addresses
(the "lying echo"), which can make boxes publish a wrong address and
misdirect a bounded number of handshakes (protocol §12.3). A laptop's
device code is a 256-bit secret of which it sees only a derived mailbox
id, so it cannot guess the code or read or answer an enrolment
(protocol §12.4; contracts §29.10). **Residual:** the operator learns that a
household exists, how many devices it has and roughly when they are
online (§24.16.2). You can run your own (`self-hosting.md`). The
rendezvous's own log holds no request paths, client addresses or bodies
(`self-hosting.md`).

## A network observer

Sees that a box talks to the rendezvous over TLS and to its partner over
WireGuard, and the address echo, which is unencrypted (nonce and observed
address). Cannot read anything inside TLS or WireGuard (protocol §12.1).
An observer who can *forge* echo answers (or controls DNS for the
rendezvous) can make a box publish a wrong address (a denial of service),
not make it accept a false partner, because WireGuard authenticates every
packet (protocol §12.1). The echo reply is never larger than its probe, so
it cannot amplify attacks (plan §15.11). A passive attacker who recorded
traffic cannot read it later: the preshared key also hedges against a
future attack on Curve25519 (protocol §12.2).

**The invite string is the root secret** (protocol §12.2). Until it is
used, whoever pastes it first becomes your partner. An attacker who can
read and replace the invite in your chat can pair with both of you; the
six-word verification phrase exposes this, at the cost of a very large
(about 2^48) computation to match it. Compare the six words by phone.
**Residual:** this protection is large and deliberate, not absolute
against a well-funded attacker, and version 1 has no password-
authenticated key exchange (protocol §12.2).

**A device code is a secret too** (contracts §29). Until it is used or
expires (24 hours by default; `bwf device add --expires 10m` for less),
whoever pastes it first joins your box as a laptop, with no confirmation
on either side. What they get is a **fenced space**: a new, empty backup
set of their own on your box, up to the code's storage limit, which they
can only add to (and which the box copies to the friends you chose for
that code, within those friends' quotas). They get **none of your data**:
not your box's sets, not other laptops' sets, not your friends' data,
not the household key. The box tells you at once: an event, and a notice
for seven days in `bwf status`, `bwf doctor` and the web pages, "Laptop
X (windows/amd64) connected on DATE. Not yours? Remove it: bwf
device revoke "Laptop X"". Your real laptop's attempt fails, which is a
second sign. The six words are still shown on both screens, for
information: the rendezvous cannot guess the code, so only someone who
has the code could stand in the middle. A code made to continue an earlier laptop's set (`--set`, "Continue an
earlier device's backups") would give that set's whole history, so the
laptop that uses it gets nothing from the set until you confirm it on the
box (`bwf device confirm "Laptop X"`, or Confirm on the web page with the
admin password), after checking that it shows the same six words. A
stranger with such a code gets a waiting device and no data; it is
removed after seven days if you do not confirm it, and you can reject it
at once with `bwf device revoke`.
**Residual:** a stranger with a stolen code can fill the space up to its
limit until you revoke it.

## Another account on the box

**A person who cannot run commands as `bwf`'s group** (a non-member): on a
box installed from a package, the data directory `/var/lib/bwf` is mode
0700 and the state file 0600, owned by the service account (plan §15.10,
§27 intro). The socket `/run/bwf/bwfd.sock` is mode 0660, group `bwf`:
a non-member cannot open it and gets a message that names the group
(§27.4.1, §27.4.3). The socket is made under a temporary name and given
its mode and group before it gets its final name, so no other account can
connect in between (§27.4.1). A non-member can still see that `bwfd`
runs, its ports, and its web UI, which needs the admin password.

**A member of the group `bwf` is an administrator of the box** (owner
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

**On a laptop**, the per-user `bwfd` has a 0600 socket in a 0700 data
directory, so other accounts cannot open it (§24.16.6, §26.9.1); on Windows
the profile folder's access list is relied on, not verified (§26.9.1).
The laptop's web UI, on `127.0.0.1:8420` by default, asks for the admin
password; other accounts that reach the port cannot sign in without it
(protocol §12.4). Because it uses plain HTTP on this computer, the password
and the session cookie cross the loopback interface unencrypted,
readable only with administrator rights, and browsers send the cookie to
any other web server on `localhost` the same browser visits (§25.1.3).
Sign out when done, and do not use the same browser for local web
servers you do not trust.

## Someone on the home network (LAN)

A box's web UI listens on every address, on TCP 8420, with HTTPS (a
certificate the box made, or one from Let's Encrypt). It requires an
admin password of at least 12 characters, protects against cross-site
request forgery, and rate-limits sign-in attempts (plan §15.9; §20.5,
§20.6). Sessions expire after 30 minutes idle, 12 hours at most, and all
end when the password changes (§20.6). The self-signed certificate means
your browser cannot tell your box from an impostor on the LAN unless you
compare the fingerprint (`bwf web`). Anyone on the LAN can attempt to
guess the password (rate-limited) or flood the port. **Do not forward
TCP 8420 from the internet** unless you also use a trusted certificate
and a strong password. The one-time sign-in link works only from
loopback on the box itself (§26.9.2). A LAN neighbour also sees the UDP
traffic between your box and your laptops and friends, which is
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

- The box's state file holds the box's private key, each pairing's
  secret, and pending invites' secrets. It is written atomically, mode
  0600, in a 0700 directory (plan §15.10; protocol §12.3). It does not
  hold the restic passwords of sets: they derive from the household key
  and are given to a laptop only inside the tunnel, per run (§24.9.1).
- Secrets are never written to logs: not the admin password, session
  cookies, invites, recovery words, webhook URLs or passwords. The one
  exception is the **one-time setup token**, printed once while no admin
  password exists, and void once a password is set (§20.14).
  The sign-in link and the first-run setup link are never printed or
  logged (§26.9.2, §28.2).
- A laptop's tray shows desktop notifications (§28.6): the box's name and
  a backup's error message, never a secret. The desktop may show them on
  the lock screen; untick "Notifications" to stop them. The tray's
  settings file (`bwf/tray-….json` in the user's configuration folder,
  0600) holds only the settings and what was already told.
- `bwf doctor` and the checklist at the top of the web page Diagnostics
  (§28.7) only read. They answer for whoever may open the local socket or
  sign in, show folder names, the box's name and addresses, and what
  restic's error said, never a key, password, token or link. `bwf doctor`
  asks the web page for `/login` and sends nothing else. For `https` on
  this computer it does not check the page's own certificate. For any
  other address it accepts only the certificate `bwfd` says it serves
  (by its SHA-256) or one that is valid for the address; with any other
  it warns that something else answers there.
- The recovery sheet is the household key in 42 words: anyone holding it
  can read all your backups wherever they obtain a copy; it alone does not
  give them any copy (§22.6).
- A stolen box (or its disk, if not encrypted) gives the thief the
  household key and your box's identity. Use full-disk encryption on the
  box's storage if your threat model includes theft of the machine, and
  ask a friend to block the old box (`bwf block`) to cut it off (§22.6).

## What bwf does not protect against

- A friend who deletes your copy. Keep more than one copy.
- Losing both the box and the recovery sheet: your friends' copies are
  then unreadable (the sheet is the only other holder of the key).
- Someone who has your box's administrator access or its state file.
- Analysis of when and how much you back up, by your friend or the
  rendezvous.
- Both households behind carrier-grade NAT without IPv6: bwf has no relay
  and says so (plan §2).
- The household key cannot be changed in this version (§22.6).

## Where to read more

- `protocol.md`: the exact messages and what each party learns (§12).
- `dev/contracts.md`: the analyses cited above, with the reasons.
- `user-guide.md`, `laptops.md`, `self-hosting.md`: how to run it.
