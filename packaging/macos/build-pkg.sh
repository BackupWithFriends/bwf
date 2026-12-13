#!/bin/sh
# build-pkg.sh: builds bwf-VERSION-macos-user.pkg and
# bwf-VERSION-macos-system.pkg on a Mac (contracts §27.11, §35.1).
# Not run by scripts/release.sh (no Mac there): it is shipped in the
# macos-inputs tarball, which holds everything a Mac needs except
# bwf-tray, which needs cgo and the macOS SDK and is built here. CI's
# macos-service job runs it on an inputs directory made from the
# checkout (test/macsvc/inputs.sh).
#
# Needs: Xcode command line tools (clang, lipo, pkgbuild, productbuild,
# iconutil, sips, plutil) and Go at exactly the version in BUILD.env.
# Network: Go module downloads only (for bwf-tray's build).
#
# Usage, in the unpacked bwf-VERSION-macos-inputs directory:
#
#	[BWF_MACOS_SIGN_IDENTITY=ID] sh packaging/macos/build-pkg.sh
#
# bwf.app is signed with the code-signing identity ID (a name or a SHA-1
# fingerprint) from the keychain: for a release, the project's own
# certificate, by fingerprint (scripts/release-macos.sh does this; the
# keychain comes from make-signing-cert.sh), so that macOS keeps the user's permissions
# (local network, folders) across updates. Without it, ad-hoc: the app
# works, but macOS asks for the folders again after each update. A
# fully unsigned app cannot reach the local network at all (macOS 26
# refused it even after the user allowed it).
#
# Output (not Developer ID signed; sign-and-notarize.sh says how the
# owner signs them; nothing is uploaded or installed):
#   out/bwf-VERSION-macos-user.pkg    the per-user install (§27.11): the
#                                     tray starts this user's bwfd
#   out/bwf-VERSION-macos-system.pkg  the system install (§35): bwfd as a
#                                     LaunchDaemon, for a server or a Mac
#                                     shared by several people
set -eu

IN=$(cd "$(dirname "$0")/../.." && pwd)
cd "$IN"
# shellcheck source=/dev/null
. ./BUILD.env # VERSION, COMMIT, SOURCE_DATE_EPOCH, GO_VERSION
export SOURCE_DATE_EPOCH
SHORT=${VERSION%%[-+]*} # MAJOR.MINOR.PATCH
OUT="$IN/out"
WORK="$IN/work"
rm -rf "$OUT" "$WORK"
mkdir -p "$OUT" "$WORK"

# 0. The pinned Go, and no other (the same compiler as every other
#    artifact of this version).
have=$(go env GOVERSION)
[ "$have" = "$GO_VERSION" ] || { echo "Go is $have; this build needs $GO_VERSION" >&2; exit 1; }

# 1. bwf-tray for both architectures, from the source tarball of the
#    release (the exact input of every artifact), with cgo and the flags
#    of contracts §27.13.2; then universal binaries of everything.
mkdir -p "$WORK/src"
tar -xzf "bwf-$VERSION-src.tar.gz" -C "$WORK/src" --strip-components 1
ld="-s -w -buildid= -X github.com/backupwithfriends/bwf/internal/version.Version=$VERSION -X github.com/backupwithfriends/bwf/internal/version.Commit=$COMMIT"
for a in arm64 amd64; do
	(cd "$WORK/src" && CGO_ENABLED=1 GOOS=darwin GOARCH=$a MACOSX_DEPLOYMENT_TARGET=13.0 GOTOOLCHAIN=local GOFLAGS=-mod=readonly \
		go build -trimpath -buildvcs=false -ldflags "$ld" -o "$WORK/darwin-$a/bwf-tray" ./cmd/bwf-tray)
done
mkdir -p "$WORK/universal"
lipo -create -output "$WORK/universal/bwf-tray" "$WORK/darwin-arm64/bwf-tray" "$WORK/darwin-amd64/bwf-tray"
for b in bwfd bwf restic; do
	lipo -create -output "$WORK/universal/$b" "darwin-arm64/$b" "darwin-amd64/$b"
done

# The third-party notices for these packages: bwfd, bwf and bwf-tray
# (with cgo: the tray library) and the bundled restic. They replace the
# provided file, which could not include bwf-tray.
(cd "$WORK/src" && (cd tools && go build -trimpath -o "$WORK/bwf-licenses" ./cmd/bwf-licenses) &&
	"$WORK/bwf-licenses" -goos darwin -goarch arm64 -cgo -o "$WORK/THIRD_PARTY_LICENSES.txt" \
		-restic-license packaging/restic/LICENSE-restic -restic-version "$("$WORK/universal/restic" version | awk '{print $2}')" \
		./cmd/bwfd ./cmd/bwf ./cmd/bwf-tray)

# The icon: the tray's "ok" icon at every size an .icns holds.
ICONSET="$WORK/bwf.iconset"
mkdir -p "$ICONSET"
for s in 16 32 128 256 512; do
	sips -z "$s" "$s" "$WORK/src/internal/tray/icons/ok.png" --out "$ICONSET/icon_${s}x${s}.png" >/dev/null
	d=$((s * 2))
	sips -z "$d" "$d" "$WORK/src/internal/tray/icons/ok.png" --out "$ICONSET/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns -o "$WORK/bwf.icns" "$ICONSET"

# 2. app ROOT KIND PROGRAM...: assembles ROOT/Applications/bwf.app with
#    PROGRAM... in Contents/MacOS. KIND user: the tray starts bwfd
#    (LSEnvironment BWF_TRAY_START_BWFD=1); bwfd is next to the tray
#    (§27.4.5) and finds ./restic (§27.4.4). KIND system: the tray finds
#    the system socket by itself (§35.9), so LSEnvironment is removed;
#    the daemon's bwfd and restic are root's, outside the app (§35.2.2).
app() {
	a="$1/Applications/bwf.app"
	kind=$2
	shift 2
	mkdir -p "$a/Contents/MacOS" "$a/Contents/Resources"
	sed -e "s/@SHORTVERSION@/$SHORT/" -e "s/@VERSION@/$VERSION/" packaging/macos/Info.plist.in >"$a/Contents/Info.plist"
	if [ "$kind" = system ]; then
		plutil -remove LSEnvironment "$a/Contents/Info.plist"
	fi
	plutil -lint "$a/Contents/Info.plist"
	for b in "$@"; do
		install -m 0755 "$WORK/universal/$b" "$a/Contents/MacOS/$b"
	done
	cp LICENSE "$a/Contents/Resources/LICENSE"
	cp "$WORK/THIRD_PARTY_LICENSES.txt" "$a/Contents/Resources/THIRD_PARTY_LICENSES.txt"
	cp README.md "$a/Contents/Resources/README.md"
	cp "$WORK/bwf.icns" "$a/Contents/Resources/bwf.icns"
}

# sign_app APP: signs the programs in APP/Contents/MacOS, then APP,
# inside out and without --deep (as sign-and-notarize.sh does), with
# SIGN_ID. No timestamp: none is needed outside Developer ID.
SIGN_ID=${BWF_MACOS_SIGN_IDENTITY:--}
sign_app() {
	main=$(plutil -extract CFBundleExecutable raw "$1/Contents/Info.plist")
	for b in "$1"/Contents/MacOS/*; do
		[ "$(basename "$b")" = "$main" ] || codesign --force --timestamp=none --sign "$SIGN_ID" "$b"
	done
	codesign --force --timestamp=none --sign "$SIGN_ID" "$1"
	codesign --verify --strict "$1"
}

# pkg KIND ID TITLE: the component package of WORK/KIND/root with the
# scripts in WORK/KIND/scripts, then the product archive (unsigned)
# out/bwf-VERSION-macos-KIND.pkg.
pkg() {
	k="$WORK/$1"
	# The app is installed where it is put, not "relocated" to a copy the
	# installer finds elsewhere on the disk.
	pkgbuild --analyze --root "$k/root" "$k/component.plist"
	plutil -replace 0.BundleIsRelocatable -bool NO "$k/component.plist"
	pkgbuild --root "$k/root" --component-plist "$k/component.plist" --scripts "$k/scripts" \
		--identifier "$2" --version "$SHORT" --install-location / "$k/bwf.pkg"
	sed -e "s/@SHORTVERSION@/$SHORT/" -e "s/@PKGID@/$2/g" -e "s/@TITLE@/$3/" packaging/macos/distribution.xml.in >"$k/distribution.xml"
	productbuild --distribution "$k/distribution.xml" --package-path "$k" "$OUT/bwf-$VERSION-macos-$1.pkg"
	if [ "$SIGN_ID" = - ]; then how="app signed ad-hoc"; else how="app signed by $SIGN_ID"; fi
	echo "built $OUT/bwf-$VERSION-macos-$1.pkg ($how; the package is unsigned)"
}

# 3. The user package (§27.11.1): the app with bwfd and restic, and links
#    so that bwf and bwfd work in a Terminal. preinstall refuses to
#    install over a system install (§35.1); postinstall starts the tray
#    for the console user.
ROOT="$WORK/user/root"
app "$ROOT" user bwf-tray bwfd bwf restic
# The uninstaller, where the user guide points to it.
install -m 0755 packaging/macos/uninstall.sh "$ROOT/Applications/bwf.app/Contents/Resources/uninstall.sh"
sign_app "$ROOT/Applications/bwf.app"
mkdir -p "$ROOT/usr/local/bin"
ln -s /Applications/bwf.app/Contents/MacOS/bwf "$ROOT/usr/local/bin/bwf"
ln -s /Applications/bwf.app/Contents/MacOS/bwfd "$ROOT/usr/local/bin/bwfd"
SCRIPTS="$WORK/user/scripts"
mkdir -p "$SCRIPTS"
install -m 0755 packaging/macos/preinstall "$SCRIPTS/preinstall"
install -m 0755 packaging/macos/postinstall "$SCRIPTS/postinstall"
cp packaging/macos/com.backupwithfriends.bwf-tray.plist.in "$SCRIPTS/"
pkg user com.backupwithfriends.bwf bwf

# 4. The system package (§35.1, §35.2.2): the app (tray and bwf); bwfd,
#    restic and the uninstaller in the helper directory (0755; pkgbuild
#    gives every file to root:wheel), out of /Applications; the link to
#    bwf; the tray's LaunchAgent for every account (§35.9). preinstall
#    refuses to install over a user install and stops an old bwfd;
#    postinstall writes and loads bwfd's LaunchDaemon from its template
#    and allows bwfd in the application firewall (§35.6).
ROOT="$WORK/system/root"
app "$ROOT" system bwf-tray bwf
# Only the app: the helper's bwfd and restic stay unsigned (an
# ad-hoc signature would make macOS forget bwfd's Full Disk Access at
# each update; the root daemon needs no signature for the local network).
sign_app "$ROOT/Applications/bwf.app"
HELPER="$ROOT/Library/PrivilegedHelperTools/com.backupwithfriends.bwf"
mkdir -p "$HELPER"
chmod 0755 "$ROOT/Library" "$ROOT/Library/PrivilegedHelperTools" "$HELPER"
install -m 0755 "$WORK/universal/bwfd" "$HELPER/bwfd"
install -m 0755 "$WORK/universal/restic" "$HELPER/restic"
install -m 0755 packaging/macos/uninstall-system.sh "$HELPER/uninstall.sh"
mkdir -p "$ROOT/Library/LaunchAgents"
install -m 0644 packaging/macos/com.backupwithfriends.bwf-tray.system.plist "$ROOT/Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist"
mkdir -p "$ROOT/usr/local/bin"
ln -s /Applications/bwf.app/Contents/MacOS/bwf "$ROOT/usr/local/bin/bwf"
SCRIPTS="$WORK/system/scripts"
mkdir -p "$SCRIPTS"
install -m 0755 packaging/macos/system-preinstall "$SCRIPTS/preinstall"
install -m 0755 packaging/macos/system-postinstall "$SCRIPTS/postinstall"
cp packaging/macos/com.backupwithfriends.bwfd.plist "$SCRIPTS/"
pkg system com.backupwithfriends.bwf.system "bwf (all users)"
