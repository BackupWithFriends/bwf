#!/bin/sh
# sign-and-notarize.sh: how the owner signs and notarizes the macOS
# package once an Apple Developer ID exists (contracts §27.11.3).
# Documented, not run by the release: every step is a command with the
# placeholders below, in the order Apple requires (inside out: restic,
# bwfd, bwf, bwf-tray, then the app; no --deep). No entitlements file is
# needed (no JIT, no camera; the hardened runtime works with Go
# binaries). Re-signing restic is allowed by its licence (BSD-2-Clause).
#
#	DEVELOPER_ID_APP="Developer ID Application: NAME (TEAMID)"
#	DEVELOPER_ID_INSTALLER="Developer ID Installer: NAME (TEAMID)"
#	NOTARY_PROFILE=a notarytool keychain profile
#	  (xcrun notarytool store-credentials NOTARY_PROFILE ...)
#
# Run after build-pkg.sh, in the same directory, with the three
# variables set; it signs work/root/Applications/bwf.app, rebuilds the
# package from it, then signs, notarizes and staples the package.
set -eu
: "${DEVELOPER_ID_APP:?set DEVELOPER_ID_APP}"
: "${DEVELOPER_ID_INSTALLER:?set DEVELOPER_ID_INSTALLER}"
: "${NOTARY_PROFILE:?set NOTARY_PROFILE}"

IN=$(cd "$(dirname "$0")/../.." && pwd)
cd "$IN"
# shellcheck source=/dev/null
. ./BUILD.env
SHORT=${VERSION%%[-+]*}
APP=work/root/Applications/bwf.app

# 1. The programs, then the app, with the hardened runtime and a secure
#    timestamp.
for b in restic bwfd bwf bwf-tray; do
	codesign --force --options runtime --timestamp --sign "$DEVELOPER_ID_APP" "$APP/Contents/MacOS/$b"
done
codesign --force --options runtime --timestamp --sign "$DEVELOPER_ID_APP" "$APP"
codesign --verify --strict --verbose=2 "$APP"

# 2. The packages again, from the signed app (build-pkg.sh steps 3 and
#    4), then the product archive signed with the installer identity.
pkgbuild --root work/root --component-plist work/component.plist --scripts work/scripts \
	--identifier com.backupwithfriends.bwf --version "$SHORT" --install-location / work/bwf.pkg
productbuild --distribution work/distribution.xml --package-path work "work/bwf-$VERSION-macos-unsigned.pkg"
productsign --sign "$DEVELOPER_ID_INSTALLER" "work/bwf-$VERSION-macos-unsigned.pkg" "out/bwf-$VERSION-macos.pkg"

# 3. Notarize (Apple scans the package; waits for the verdict), staple
#    the ticket so that it is checked offline, and check like Gatekeeper.
xcrun notarytool submit "out/bwf-$VERSION-macos.pkg" --keychain-profile "$NOTARY_PROFILE" --wait
xcrun stapler staple "out/bwf-$VERSION-macos.pkg"
spctl -a -vv -t install "out/bwf-$VERSION-macos.pkg"
