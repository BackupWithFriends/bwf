# macOS packaging

The files here build `bwf-VERSION-macos-user.pkg` and
`bwf-VERSION-macos-system.pkg` **on a Mac** (contracts §27.11, §35).
`scripts/release.sh` cannot run them (no Mac, and `bwf-tray` needs cgo
and the macOS SDK); it ships them in
`macos/bwf-VERSION-macos-inputs.tar.gz` together with `bwfd`, `bwf` and
the verified restic for both architectures, the source tarball and
`BUILD.env`. CI's `macos-service` job builds both packages on a GitHub
macOS runner from the checkout (`test/macsvc/inputs.sh`) and installs
the system package there (`test/macsvc/macos-service.sh`).

| File | What it is |
|---|---|
| `build-pkg.sh` | Builds `bwf-tray` (arm64 and amd64, cgo) from the source tarball with the pinned Go, makes universal binaries, assembles `bwf.app` for each package, and builds the two unsigned product archives. |
| `Info.plist.in` | `bwf.app`'s Info.plist: a menu bar app (`LSUIElement`), macOS 13 or later (Go 1.27's minimum), `BWF_TRAY_START_BWFD=1` so that the tray starts `bwfd` (removed in the system package). |
| `distribution.xml.in` | The product archive's distribution file (both packages). |
| `preinstall` | User package, as root before the install: refuses to install over a system install. |
| `postinstall` | User package, as root after the install: writes the tray's LaunchAgent for the user at the console and starts it; on an upgrade it first stops the old tray and the `bwfd` it started. |
| `com.backupwithfriends.bwf-tray.plist.in` | That LaunchAgent. It must equal what the tray's "Start at login" writes, byte for byte (`test/packaging` checks it), so the tray shows it ticked. |
| `uninstall.sh` | User install: stops the user's tray and `bwfd`, removes the app, the links and the agent; keeps the data. Installed as `bwf.app/Contents/Resources/uninstall.sh`. |
| `system-preinstall` | System package's `preinstall`: refuses to install over a user install; on an upgrade stops the old `bwfd` and the console user's tray. |
| `system-postinstall` | System package's `postinstall`: the data and log directories, the LaunchDaemon from its template (keeping the account of `bwf service account`), `launchctl bootstrap`, `bwfd` allowed in the application firewall, the tray for the console user. |
| `com.backupwithfriends.bwfd.plist` | The LaunchDaemon (`internal/launchd.DaemonPlist("root")`, byte for byte; `test/packaging` checks it). |
| `com.backupwithfriends.bwf-tray.system.plist` | The tray's LaunchAgent in `/Library/LaunchAgents`, for every account: `--socket /var/run/bwf/bwfd.sock`, no `--start-bwfd`. |
| `uninstall-system.sh` | System install: stops and removes the LaunchDaemon, the firewall entry, every account's tray and its agent, the programs; keeps the data and the logs. Installed as `/Library/PrivilegedHelperTools/com.backupwithfriends.bwf/uninstall.sh`. |
| `sign-and-notarize.sh` | For the owner once an Apple Developer ID exists: signs, notarizes and staples both packages. Not run by the release. |

## Building

On a Mac with the Xcode command line tools and the Go version named in
`BUILD.env`:

```sh
tar -xzf bwf-VERSION-macos-inputs.tar.gz
cd bwf-VERSION-macos-inputs
sh packaging/macos/build-pkg.sh
```

The packages are in `out/`. They are unsigned: macOS refuses to open
them with a double click; right-click one, choose Open, and confirm
(docs/user-guide.md, the macOS part).

## What the user package installs

- `/Applications/bwf.app`, holding `bwf-tray` (the app's program),
  `bwfd`, `bwf` and `restic` in `Contents/MacOS`. The tray starts
  `bwfd` when none answers; `bwfd` finds `restic` next to itself.
- `/usr/local/bin/bwf` and `/usr/local/bin/bwfd`, links into the app.
- For the user logged in at the console:
  `~/Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist`, so the
  tray (and with it `bwfd`) starts at login.

`bwfd`'s data is in `~/Library/Application Support/bwf`; uninstalling
keeps it.

## What the system package installs

- `/Library/PrivilegedHelperTools/com.backupwithfriends.bwf/`: `bwfd`,
  `restic` and `uninstall.sh`, root's (not in `/Applications`, where an
  administrator can replace a program without a password).
- `/Library/LaunchDaemons/com.backupwithfriends.bwfd.plist` (written by
  postinstall): `bwfd --service` as root, at boot, restarted after a
  failure but not after a clean stop; its output in
  `/Library/Logs/bwf/bwfd.log`.
- `/Applications/bwf.app` with `bwf-tray` and `bwf`; the link
  `/usr/local/bin/bwf`; the tray's LaunchAgent in `/Library/LaunchAgents`.

The data is in `/Library/Application Support/bwf` (0700, the service
account's); uninstalling keeps it and the logs.

## Known gaps

- Whether macOS's Full Disk Access granted to `bwf.app` also covers
  `bwfd` and restic started by the tray is not verified. The guide tells
  the user to also add `bwfd` if backups report "operation not
  permitted". For the system install, Full Disk Access must be granted
  to `/Library/PrivilegedHelperTools/com.backupwithfriends.bwf/bwfd`
  (not verified on a Mac either).
- The packages are unsigned; the system package's firewall entry may
  still make macOS ask once.
