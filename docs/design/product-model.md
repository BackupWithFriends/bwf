# Product model proposal: managed backups, households and mirrors

> **Terminology note (2026-12-09).** The words people see have changed
> since this document was written: a *box* is now a **server**, a
> *device* or *laptop* that backs up to it is a **client**, a *partner*
> is a **friend**, *enrolment* is **connection** (a *device code* is a
> **connection code**), and the *rendezvous* is the **meeting point** in
> prose. This document keeps the words of its time. The mapping, and
> what kept its old name (the protocol, the state file, the API and
> the role values `box` and `device`), are in `docs/dev/contracts.md`
> §30 and in `DECISIONS.md`, "Owner decision: terminology (2026-12-09)".

Status: **approved in principle by the owner on 2026-12-04** (decisions in
§11; they override the proposal text where they differ). Originally a
proposal, Written 2026-12-04 after the owner asked for:
a two-person pairing as the simplest case; some management capability; no
restic configuration by the user; one view of friends, usage and quotas in
both directions; a home box that collects laptop backups and mirrors them,
plus a file server's backup, to one or more friends, with "critical" data
going to every friend.

Several of these reverse decided plan items (marked **[decided]**) or touch
§15 (marked **[§15]**); the owner's decisions in §11 cover them.

## 1. The key fact that makes this cheap

A restic repository can be copied file by file without its password
(restic `doc/design.rst`):

- "All files in a repository are only written once and never modified
  afterwards."
- Every file except `config` is named by the SHA-256 of its stored bytes, so
  a copy can be **verified without the key**.
- restic writes packs, then indexes, then snapshots, so a copy made in that
  order (`config`, `keys/`, `data/`, `index/`, `snapshots/`) is a valid
  repository at every step.
- Only prune deletes: it writes new indexes and packs first, then deletes
  superseded ones.

So a box can **mirror** a repository to a friend, and a friend's box can
**scrub** (re-hash) what it stores, with no password anywhere off-site.
restic itself cannot be imported as a Go library (its packages are under
`internal/` on purpose), so bwf runs the official `restic` binary
(BSD-2-Clause), bundled in the Docker image.

## 2. Nouns

| Noun | Meaning |
|---|---|
| **Box** | The always-on bwf machine at home (as today). |
| **Backup set** | One restic repository. Its source is either the box itself (folders on the box or mounted from a file server) or a **device** (a laptop) that backs up to the box over the LAN. |
| **Protection level** | Per backup set: **Home only**, **Off-site** (mirrored to one chosen friend) or **Critical** (mirrored to every friend). |
| **Friend** | A pairing (as today). Each side offers the other a quota. Everything one household stores on the other counts against that one quota. |
| **Mirror** | The copy of a backup set on a friend's box: ciphertext only, add-only, deletes delayed (§5). |

## 3. The three scenarios

**A. Two people, one box each (the default path).**

1. Run the box and set the admin password.
2. Choose folders on the box to protect. This creates one backup set at the
   Off-site level.
3. Save the recovery sheet. This step is mandatory (§4).
4. Invite the friend, or accept their invite.

Backups and mirroring then run on a schedule. Nobody types a restic command.
Compared with plan §18, this adds "choose folders" and "save the sheet" and
removes "set up restic by hand".

**B. Home network.** Each laptop is a device with its own backup set, stored
on the box (append-only for the laptop). The file server is a backup set run
by the box over a read-only mount. The user sets each set's level: for
example laptops Off-site to Bob, the file server Off-site to Carol, and
"Photos" Critical.

**C. Several friends.** Off-site sets go to the chosen friend and Critical
sets go to every friend. The Friends page shows, per friend:

- connection state;
- **what they store for me:** each set, its size, the last mirrored snapshot
  and how far behind it is;
- **what I store for them:** their total use against the quota I offered
  (set labels are hidden from me, §6).

Most of this view is the M5 status work already running, plus the M6 pages.

## 4. Who holds which secret

| Operation | Runs where, unattended | Needs the restic password? |
|---|---|---|
| Back up the box's own folders | box | yes (box) |
| Back up a laptop | laptop | yes (that laptop's set only) |
| Mirror a set to a friend | box | **no** |
| Scrub a mirror | friend's box | **no** |
| Prune / retention | box | yes (box) |
| Restore after disaster | wherever the user is | yes (recovery sheet) |

The proposal is one **household recovery key**, generated at setup and
printed on the recovery sheet. Every set's restic password is derived from
it (HKDF with the set ID). The box stores the household key, and each laptop
stores only its own set's password.

- **What this changes [decided, §11 and §2 "No backup engine"]:** today bwf
  never runs restic and never sees the password. Under this proposal the
  home box can decrypt the household's own backups. That box sits in the
  same house as the data, so this adds little exposure at home.
- **What stays true:** **friends never get a key.** Off-site copies remain
  ciphertext, and a friend's box can verify but not read them.
- **Recovery:** the sheet becomes mandatory. Setup does not finish until the
  user confirms the sheet, for example by re-typing 4 random words of the
  key. If the sheet is lost along with the house, the off-site copies cannot
  be decrypted by anyone. That is the same outcome as losing a restic
  password today.

## 5. Retention without giving up ransomware protection

Managed backups need pruning, but plan §9.1 and §15.5 make off-site storage
append-only except during a manually opened 24-hour window **[§15]**. The
proposal replaces that window with **delayed deletion** on the friend's box:

- A mirror accepts deletes, but each deleted file moves to a holding area
  for **30 days** (configurable by the storing friend) before it is really
  removed. Held files still count against the quota.
- A burst of deletes raises an alert on **both** boxes, for example when
  more than 20% of a set is deleted in a day. Either owner can
  **freeze** the holding area, which keeps everything until they unfreeze
  it.
- Result: a compromised laptop cannot delete anything (laptops only append).
  A compromised home box can at worst mark data for deletion, which stays
  recoverable on the friend's box for 30 days, and both people are told.
  Normal pruning just works, with no phone call.

Locally, laptops' sets on the box are append-only for the laptop; the box
runs retention itself (§4). The default retention (for example 7 daily, 4
weekly, 12 monthly, then yearly) is set per set.

## 6. Storage layout and privacy

- A partner's area becomes `<data>/repos/<pairing_id>/<set_id>/`. `set_id`
  is 16 random bytes chosen by the source box. The storing box checks that it
  is 32 lowercase hex characters and allows at most N sets per partner. The
  request path still never leaves that partner's area, which keeps the M4
  isolation guarantee one level down. The quota, file cap and accounting
  remain **per pairing**, summed over that partner's sets.
- **Set labels** ("Alice's laptop") are never sent to the friend. The
  friend sees "3 sets, 412 GB of 500 GB". The source box keeps the labels;
  for recovery they are also written into the mirror encrypted with a key
  derived from the household key, so a restore can list them.
- The box's **local store** for devices has its own disk accounting and an
  optional overall cap, separate from partner quotas.

## 7. Laptops: the biggest scope choice

"No restic configuration" on a laptop needs something on the laptop. The
options are:

1. **Copy-paste installer (v1-sized).** The box UI enrols a device and shows
   a one-line command per OS. The command installs restic, stores that set's
   password in the OS keychain or a protected file, and schedules backups
   (launchd, Task Scheduler or a systemd timer). Backups run when the laptop
   is on the home LAN, as the plan already says.
2. **A `bwf` device agent.** The same binary in a device mode, enrolled with
   a code from the box. It bundles restic, has a small status UI, and could
   later reach the box from outside the home (plan §14). This is roughly a
   new milestone of cross-platform work: service installation and
   permissions on macOS and Windows.
3. **No laptops in v1.** Laptops keep using their own tools (Time Machine,
   File History) onto a share, and the box backs up that share as a set.

**Recommendation:** option 1 for v1 and option 2 after v1. If v1 must be as
small as possible, option 3.

## 8. Plan changes this implies

| Plan item | Today | Proposed | Marker |
|---|---|---|---|
| §2 non-goal "No backup engine" | bwf never runs restic | bwf runs restic for the box's sets, laptops via installer | **[decided]** |
| §11 "never stores or asks for the restic password" | the user holds it | household key on the box and the sheet; derived per set | **[decided]** |
| §9.1 prune window, §15.5 append-only | manual 24-hour window | delayed deletion (30 days), burst alerts, freeze | **[§15]** |
| §8.1 one repository per partner | `repos/<pairing_id>/` | `repos/<pairing_id>/<set_id>/`, quota per pairing | addition |
| §14 "wrapper that schedules restic" | later | v1 | moved |
| §10 health | per partner | per partner and per set (mirror lag, last snapshot) | addition |
| §12.1 pages | as listed | Friends, Backup sets, Devices, Recovery sheet in setup | addition |
| Dependencies | none for restic | bundled `restic` binary (BSD-2-Clause) | new dependency |

## 9. Suggested order

- **M5** (running): control status, liveness, health and alerts. Its status
  types already report a list of repositories per partner.
- **M5b, product model:** sets, mirroring engine (add-only copy in the safe
  order, hash-verified), multi-set storage, household key and recovery
  sheet, box-run restic with retention, delayed deletion and freeze, scrub.
- **M6, web UI:** built on M5b's model, with the first-run wizard of
  scenario A.
- **M7, lifecycle:** unpair, replace device (now also "restore household
  from friends"), grace periods.
- **M7b, laptops:** the option chosen in §7.
- **M8, packaging.**

## 10. Decisions needed

1. **Make bwf a backup engine with a household key** (reverses §2 "No backup
   engine" and §11): yes or no.
2. **Replace the manual prune window with 30-day delayed deletion, burst
   alerts and freeze** (§15.5): yes or no.
3. **Laptops in v1:** the copy-paste installer, the device agent, or none.
4. **Protection levels:** Home only, Off-site to one chosen friend, and
   Critical to every friend. Or should each set simply list its friends?

## 11. Owner decisions (2026-12-04)

1. **bwf becomes a backup engine, where appropriate.** It runs restic for
   the box's own sets and in the bwf app on devices, with the household key
   (§4). Bringing your own restic stays supported: the forwarder and the
   repository URL keep working for people who run restic themselves.
2. **Deletion protection is configurable.** Shape confirmed by the owner on
   2026-12-05:
   - Per pairing, each side sets a **hold period** for deletes on the
     mirrors the friend stores for it. The default is 30 days, the minimum
     is 7, and a mode of "hold until I approve" keeps the plan's manual
     window.
   - The storing box applies the **longer** of the two sides' settings, so
     neither box alone, and so no single compromised box, can shorten the
     protection.
   - Shortening a setting takes effect only after the old hold period has
     passed. Lengthening it takes effect at once.
   - Burst-delete alerts and freeze stay as in §5.
   - **As built (M5b slice 3; contracts §21, DECISIONS):** "hold until
     approved" is approved on the **storing** box, by its owner, per
     friend (a compromised source box must not be able to approve the
     purge of its own off-site copy). An approval covers only what the
     page or prompt showed, and asks for a second confirmation while the
     burst alert is on. Either side can freeze; only the side that froze
     can unfreeze; while frozen, held files can be put back. The burst
     alert fires above 20 % (configurable) of a repository's or the
     pairing's bytes or snapshot files within 24 hours, or on any key
     file deleted. The owner's box propagates deletes to its mirrors
     only after its own prune, and repairs damaged copies on friends.
     **Follow-ups after M7 (contracts §23):** the storing box's owner
     can always remove a friend's data from their own box (held files
     now, or everything, ending the pairing if it is active), also over
     a freeze and before the hold or grace period ends, after a warning
     and a typed confirmation; the friend's box is told and raises a
     notice, also when it comes back after a long absence (a notice not
     yet delivered is kept until it is). The first hold value a box
     learns from a friend applies at once; later shortenings wait as
     before. Each box sends its default (30 days) when a pairing first
     connects, so in practice that default is the first value, and a
     user's first choice of a shorter hold still waits (an open question
     for the owner). The burst alert also fires
     above a fixed amount (10 GiB or 100 snapshot files of one backup
     within a day) and above 20 % of a backup's data within 7 days, each
     configurable.
     **Follow-ups after laptop app slice 1 (owner, 2026-12-07; contracts
     §25.6):** the first-value rule above is replaced. While a friend's
     box holds none of a pairing's backup data (no data, index or
     snapshot file has ever arrived there), a change of either side's
     setting, shorter ones included, applies there at once; so two new
     friends can both choose 7 days and have 7 days at once. The storing
     box records the first data's arrival, never resets it (deleting
     everything does not reopen the window) and reports it to the
     owner's box; after it, a shortening waits for the old period as
     above.
3. **Laptops get a bwf app** (option 2 in §7), not a copy-paste installer.
   It is planned as its own milestone after the web UI (§12).
   - **As built (slice 1, contracts §24):** the app is `bwfd` in device
     mode (`bwfd --mode device`) with the `bwf` command and its own web
     pages on loopback; no tray yet (slice 2). A laptop is enrolled
     with a code from the box (since 2026-12-09 a 256-bit `bwfdev1:`
     code used with no confirmation, contracts §29); it is a WireGuard peer of its box, found through the
     rendezvous or directly on the home LAN, and backs up from anywhere
     into one device set on the box. The device can only add to that
     set (session-gated, append-only); the box plans its retention over
     arrival times. The laptop does not store the set's password: it
     receives it inside the tunnel for each run (a departure from §4).
   - **Follow-ups (owner, 2026-12-07; contracts §25):** the laptop's own
     pages are plain HTTP on 127.0.0.1 (no certificate warning; HTTPS
     only if its owner forces a network address with
     `--web-allow-remote`). A laptop's set gets destinations like any
     set (item 4): home only until the owner picks friends, and "add a
     device" asks for them with none preselected. The box has a default
     storage limit for new laptops beside each laptop's own limit, and a
     laptop over its limit says so in words. No practical limit on
     laptops per box (a ceiling of 1024 laptops' sets). The laptop's
     backup window is configurable (up to 12 hours, past midnight
     allowed). The 7-day "has not backed up" alert stays.
4. **Each backup set has its own destination list** (any subset of
   friends, possibly empty for home only). This replaces the fixed
   protection levels. The UI may offer "all friends" as a shortcut, and a
   set marked that way gains new friends automatically.
   - **As built (laptop app slice 2, owner 2026-12-07; contracts §26.2):**
     every set's destinations are chosen, never defaulted: the web form
     for a new set and the wizard's first set start with nothing ticked
     (home only until the owner picks friends or "every friend"), "every
     friend" and some friends ticked together are refused, and `bwf set
     create` asks at a terminal (`--home-only` says it in a script).
     Home, the wizard's last step and `bwf status` name the sets kept on
     the box only once the box has a friend.

## 12. Open questions for the bwf app (to settle before its milestone)

- **Platforms:** macOS, Windows and Linux are assumed.
- **Shape:** the proposed default is a background service plus the same
  browser UI as the box, with no native GUI in the first version. This keeps
  the binary pure Go and static. A tray icon needs cgo on macOS.
- **Away from home:** the app could be a WireGuard peer of the home box,
  found through the rendezvous like a friend. Laptops would then back up
  from anywhere, which reverses the plan §2 non-goal "No travelling-laptop
  support". **Confirmed by the owner on 2026-12-05.**
- **Enrolment:** a short code from the box UI, using the same mailbox
  exchange as pairing, within the household.

**As built (slice 1, contracts §24):** platforms as assumed (Linux is
tested; macOS and Windows build). Shape: a background `bwfd`, the
`bwf` command and the same browser UI as the box, with the device's own
pages, on 127.0.0.1 only (plain HTTP there since the 2026-12-07
follow-ups, contracts §25.1); the tray is later work (slice 2). Away from home: built (§24.5). Enrolment: built as proposed, with
the code stretched by Argon2id and the six words confirmed on both
sides (§24.3). *Changed 2026-12-09 (contracts §29):* the code is now a
256-bit secret like a box invite (`bwfdev1:…`), lasts up to 24 hours,
and is used with no confirmation; the six words are shown for
information, and the box tells its owner when a device joins.

**As built (slice 2, contracts §26):** a separate tray program,
`bwf-tray`, over the owner-approved `fyne.io/systray`: pure Go on Linux
(D-Bus) and Windows, cgo on macOS only, so `bwfd` and `bwf` stay pure Go
and do not link it. It shows the status as one of four icons and a menu
("Back up now", "Pause backups", "Open bwf", "Start at login", "Quit
tray") and talks only to the local `bwfd` over its socket. "Open bwf"
(and `bwf web open`) signs the browser in with a one-time link from the
daemon: one use, 60 seconds, bound to the page's address, and on Linux
refused when the browser runs under another account. Before an admin
password exists, the same link leads to a page where the user only
chooses the password (contracts §28.2).

