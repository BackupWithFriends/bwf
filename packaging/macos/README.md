# macOS packaging

The files here build `bwf-VERSION-macos.pkg` **on a Mac** (contracts
§27.11). `scripts/release.sh` cannot run them (no Mac, and `bwf-tray`
needs cgo and the macOS SDK); it ships them in
`macos/bwf-VERSION-macos-inputs.tar.gz` together with `bwfd`, `bwf` and
the verified restic for both architectures, the source tarball and
`BUILD.env`.

| File | What it is |
|---|---|
| `build-pkg.sh` | Builds `bwf-tray` (arm64 and amd64, cgo) from the source tarball with the pinned Go, makes universal binaries, assembles `bwf.app`, and builds the unsigned product archive. |
| `Info.plist.in` | `bwf.app`'s Info.plist: a menu bar app (`LSUIElement`), macOS 12 or later, `BWF_TRAY_START_BWFD=1` so that the tray starts `bwfd`. |
| `distribution.xml.in` | The product archive's distribution file. |
| `postinstall` | Runs as root after the install: writes the tray's LaunchAgent for the user at the console and starts it; on an upgrade it first stops the old tray and the `bwfd` it started. |
| `com.backupwithfriends.bwf-tray.plist.in` | That LaunchAgent. It must equal what the tray's "Start at login" writes, byte for byte (`test/packaging` checks it), so the tray shows it ticked. |
| `uninstall.sh` | Stops the user's tray and `bwfd`, removes the app, the links and the agent; keeps the data. Also installed as `bwf.app/Contents/Resources/uninstall.sh`. |
| `sign-and-notarize.sh` | For the owner once an Apple Developer ID exists: signs, notarizes and staples. Not run by the release. |

## Building

On a Mac with the Xcode command line tools and the Go version named in
`BUILD.env`:

```sh
tar -xzf bwf-VERSION-macos-inputs.tar.gz
cd bwf-VERSION-macos-inputs
sh packaging/macos/build-pkg.sh
```

The package is `out/bwf-VERSION-macos.pkg`. It is unsigned: macOS
refuses to open it with a double click; right-click it, choose Open, and
confirm (docs/user-guide.md, the macOS part).

## What it installs

- `/Applications/bwf.app`, holding `bwf-tray` (the app's program),
  `bwfd`, `bwf` and `restic` in `Contents/MacOS`. The tray starts
  `bwfd` when none answers; `bwfd` finds `restic` next to itself.
- `/usr/local/bin/bwf` and `/usr/local/bin/bwfd`, links into the app.
- For the user logged in at the console:
  `~/Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist`, so the
  tray (and with it `bwfd`) starts at login.

`bwfd`'s data is in `~/Library/Application Support/bwf`; uninstalling
keeps it.

## Known gap

Whether macOS's Full Disk Access granted to `bwf.app` also covers `bwfd`
and restic started by the tray is not verified. The guide tells the user
to also add `bwfd` if backups report "operation not permitted".
