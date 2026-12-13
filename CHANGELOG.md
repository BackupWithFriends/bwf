# Changelog

All notable changes to Backup With Friends (bwf) are listed here. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the
project uses [Semantic Versioning](https://semver.org/) (before 1.0, a
minor version may change things that a patch version would not).

## [Unreleased]

### Added
- `bwf setup`: the first-run wizard of the web page as an interview in the
  terminal, for people who work over SSH. Name, folders (with the presets and
  their sizes), the recovery sheet's words, a friend; each step can be
  skipped and a second run shows what is done.
- Windows: a second installer, `bwf-VERSION-windows-amd64-system.msi`, for a
  server or a computer shared by several people. It installs bwf for all
  users and runs `bwfd` as the Windows service `bwfd` (LocalSystem, started
  with the computer, restarted after a failure, log in
  `%ProgramData%\bwf\logs\bwfd.log`), opens bwf's UDP port for `bwfd.exe`
  in the Windows firewall (`bwfd firewall add|remove`), and starts the tray
  at login for every account. Administrators of the computer use bwf fully;
  other accounts see the status only. Not yet tried by hand on a real
  Windows: a CI job installs it.
- macOS: a second package, `bwf-VERSION-macos-system.pkg`, for a server or a
  Mac shared by several people. It runs `bwfd` as the LaunchDaemon
  `com.backupwithfriends.bwfd` (root, started with the Mac, restarted after
  a failure, log in `/Library/Logs/bwf/bwfd.log`) from
  `/Library/PrivilegedHelperTools/com.backupwithfriends.bwf/`, allows `bwfd`
  in the application firewall, and starts the tray at login for every
  account. Administrators (the admin group) use bwf fully, the tray's Stop
  and Start asking for their password; other accounts see the status only.
  Removed with `sudo sh
  /Library/PrivilegedHelperTools/com.backupwithfriends.bwf/uninstall.sh`,
  which keeps the data. Installed, used and removed on macOS 26 (Intel, a
  virtual machine); a CI job installs it on a macOS runner.
- `bwf service account [NAME]` (macOS system install, with sudo): the account
  `bwfd` runs as, root by default. Not on Windows yet.

- macOS: `bwf.app` is signed with the project's own certificate (not an
  Apple one), so macOS keeps the permissions a user gave bwf (local
  network, Desktop, Documents, Photos) across updates.

### Security
- macOS: the one-time sign-in link ("Open bwf", `bwf web open`) now works
  only in a browser of the account that asked for it, as on Linux.
  macOS 26 shows other accounts' program arguments, so another account
  could otherwise have used a link it saw (before a password exists, to
  choose the admin password).

### Changed
- macOS: bwf needs macOS 13 (Ventura) or later, the oldest Go 1.27
  supports.
- macOS: `bwf doctor`'s Full Disk Access advice names the place
  System Settings shows `bwfd`.
- The per-user Windows installer is now `bwf-VERSION-windows-amd64-user.msi`
  (the same installer, renamed). Each Windows installer refuses to install
  while it sees the other.
- The per-user macOS package is now `bwf-VERSION-macos-user.pkg` (the same
  package, renamed). Each macOS package refuses to install while it sees the
  other.

## [0.1.0] - not yet released

The first release. Nothing has been published: the files are made locally
with `scripts/release.sh` (see `docs/building.md` and `docs/dev/releasing.md`).
The installers are not signed (see Known limits).

### Added

**Pairing and the connection between servers**
- A **server** makes an invite, a friend's server accepts it, and the two
  people compare six words by phone to be sure nobody got in between.
- An encrypted tunnel (userspace WireGuard) between the two servers.
  A small public **meeting point**
  (`bwf-rendezvous`) only helps two servers find each other; it sees no
  backups and no keys, and you can run your own.
- Two servers on the same network connect over that network.
- `bwf diagnose` and `bwf doctor`: checks of the meeting point, the network,
  restic, folders, the last backup and disk space, with what to do about each
  problem (`bwf doctor --fix` makes the safe fixes).

**Backups**
- Backup sets: what to back up, to which friends, when, and how long to keep
  it. Presets for photos, documents, the home folder and Docker volumes, and a
  standard or lean keep rule.
- Backups run with [restic](https://restic.net/), which is bundled. Everything
  is encrypted on your server before it leaves, so a friend stores ciphertext
  only. Your server keeps the copy and passes it to the friends you choose.
- Restore a file, a folder or a whole snapshot, from your own server or from a
  friend's copy.
- Quotas: each friend offers the other a share of disk space, with the free
  space and a suggested size shown when you offer.

**Safety**
- The **recovery sheet**: 42 words that rebuild a lost server from a friend's
  copy, with a check that you saved it. A new server can take over a friend
  relationship with a proof from the sheet.
- **Delete hold**: what you delete on a friend's server is held for a time
  (7 to 365 days, 30 by default), a freeze stops every deletion, and large
  deletions raise an alert. Ransomware cannot wipe the copy.
- Ending a friendship has a grace period with an undo; a lost or stolen
  server can be blocked; a friend's server can be replaced.
- Alerts by webhook or email: a friend that is unreachable, an old backup, a
  quota nearly full, a burst of deletions, a failed check.

**Clients (laptops and desktops)**
- A client backs up to your server, as the logged-in person, and the server
  passes the copy on to your friends. Connect it with a connection code from
  the server (valid 24 hours); the server tells you when a client joins.
- Folders are suggested for each computer; a client can be limited by a quota
  and a cap, and edited or removed from the server.
- The **tray icon** (`bwf-tray`): status, "Back up now", "Open bwf", the
  progress of a running backup, notifications when backups fail or stop, and
  "Restore files". On first run the tray's link lets you choose the password.

**The web page and the command line**
- A web page on every server (HTTPS, a password with Argon2id, rate limits,
  a setup wizard for the first run, a one-click sign-in link from the tray or
  `bwf web open`). Let's Encrypt certificates are an option.
- The `bwf` command line covers everything the web page does, with `--json`
  for scripts.
- Guides for people and for AI agents and scripts in `docs/guides`.

**Installing**
- Docker image (amd64, arm64), `.deb` and `.rpm` packages with a systemd
  service and a `bwf` group, static archives for Linux, macOS and Windows,
  a Windows installer (MSI), and macOS packaging scripts to run on a Mac.
- Builds are reproducible: a pinned toolchain, checksums in `SHA256SUMS`, and
  a record in `BUILDINFO.txt`.

### Known limits
- The Windows installer and the macOS package are **not signed**: Windows
  SmartScreen and macOS Gatekeeper will warn. See `docs/building.md`, section 9.
- bwf has not run on an Apple silicon Mac yet (only on Intel).
- On Windows, the one-time sign-in link is not yet tied to the account
  that asked for it (it is on Linux and macOS).
- The checksums file is not signed yet.
- The sign-in link does not work for a server in Docker (the browser's
  connection does not come from inside the container); use the password.
