#!/bin/sh
# sign-and-notarize.sh: how the owner signs and notarizes the macOS
# packages once an Apple Developer ID exists (contracts §27.11.3, §35.1).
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
# variables set; for each package (user, system) it signs the programs
# and the app in work/KIND/root, rebuilds the package from them, then
# signs, notarizes and staples it.
set -eu
: "${DEVELOPER_ID_APP:?set DEVELOPER_ID_APP}"
: "${DEVELOPER_ID_INSTALLER:?set DEVELOPER_ID_INSTALLER}"
: "${NOTARY_PROFILE:?set NOTARY_PROFILE}"

IN=$(cd "$(dirname "$0")/../.." && pwd)
cd "$IN"
# shellcheck source=/dev/null
. ./BUILD.env
SHORT=${VERSION%%[-+]*}

sign() { codesign --force --options runtime --timestamp --sign "$DEVELOPER_ID_APP" "$@"; }

for kind in user system; do
	root=work/$kind/root
	app=$root/Applications/bwf.app
	# 1. The programs, then the app, with the hardened runtime and a
	#    secure timestamp. The system package's bwfd and restic are in
	#    the helper directory (§35.2.2).
	if [ "$kind" = user ]; then
		for b in restic bwfd bwf bwf-tray; do sign "$app/Contents/MacOS/$b"; done
		id=com.backupwithfriends.bwf
	else
		helper=$root/Library/PrivilegedHelperTools/com.backupwithfriends.bwf
		sign "$helper/restic"
		sign "$helper/bwfd"
		for b in bwf bwf-tray; do sign "$app/Contents/MacOS/$b"; done
		id=com.backupwithfriends.bwf.system
	fi
	sign "$app"
	codesign --verify --strict --verbose=2 "$app"

	# 2. The packages again, from the signed files (build-pkg.sh, pkg),
	#    then the product archive signed with the installer identity.
	pkgbuild --root "$root" --component-plist "work/$kind/component.plist" --scripts "work/$kind/scripts" \
		--identifier "$id" --version "$SHORT" --install-location / "work/$kind/bwf.pkg"
	productbuild --distribution "work/$kind/distribution.xml" --package-path "work/$kind" "work/bwf-$VERSION-macos-$kind-unsigned.pkg"
	out=out/bwf-$VERSION-macos-$kind.pkg
	productsign --sign "$DEVELOPER_ID_INSTALLER" "work/bwf-$VERSION-macos-$kind-unsigned.pkg" "$out"

	# 3. Notarize (Apple scans the package; waits for the verdict), staple
	#    the ticket so that it is checked offline, and check like
	#    Gatekeeper.
	xcrun notarytool submit "$out" --keychain-profile "$NOTARY_PROFILE" --wait
	xcrun stapler staple "$out"
	spctl -a -vv -t install "$out"
done
