#!/bin/sh
# build-pkg.sh: builds bwf-VERSION-macos.pkg on a Mac (contracts §27.11).
# Not run by scripts/release.sh (no Mac there): it is shipped in the
# macos-inputs tarball, which holds everything a Mac needs except
# bwf-tray, which needs cgo and the macOS SDK and is built here.
#
# Needs: Xcode command line tools (clang, lipo, pkgbuild, productbuild,
# iconutil, sips, plutil) and Go at exactly the version in BUILD.env.
# Network: Go module downloads only (for bwf-tray's build).
#
# Usage, in the unpacked bwf-VERSION-macos-inputs directory:
#
#	sh packaging/macos/build-pkg.sh
#
# Output: out/bwf-VERSION-macos.pkg (unsigned; sign-and-notarize.sh says
# how the owner signs it). Nothing is uploaded or installed.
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
	(cd "$WORK/src" && CGO_ENABLED=1 GOOS=darwin GOARCH=$a MACOSX_DEPLOYMENT_TARGET=12.0 GOTOOLCHAIN=local GOFLAGS=-mod=readonly \
		go build -trimpath -buildvcs=false -ldflags "$ld" -o "$WORK/darwin-$a/bwf-tray" ./cmd/bwf-tray)
done
mkdir -p "$WORK/universal"
lipo -create -output "$WORK/universal/bwf-tray" "$WORK/darwin-arm64/bwf-tray" "$WORK/darwin-amd64/bwf-tray"
for b in bwfd bwf restic; do
	lipo -create -output "$WORK/universal/$b" "darwin-arm64/$b" "darwin-amd64/$b"
done

# The third-party notices for this package: bwfd, bwf and bwf-tray (with
# cgo: the tray library) and the bundled restic. They replace the
# provided file, which could not include bwf-tray.
(cd "$WORK/src" && (cd tools && go build -trimpath -o "$WORK/bwf-licenses" ./cmd/bwf-licenses) &&
	"$WORK/bwf-licenses" -goos darwin -goarch arm64 -cgo -o "$WORK/THIRD_PARTY_LICENSES.txt" \
		-restic-license packaging/restic/LICENSE-restic -restic-version "$("$WORK/universal/restic" version | awk '{print $2}')" \
		./cmd/bwfd ./cmd/bwf ./cmd/bwf-tray)

# 2. bwf.app.
ROOT="$WORK/root"
APP="$ROOT/Applications/bwf.app"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
sed -e "s/@SHORTVERSION@/$SHORT/" -e "s/@VERSION@/$VERSION/" packaging/macos/Info.plist.in >"$APP/Contents/Info.plist"
plutil -lint "$APP/Contents/Info.plist"
for b in bwf-tray bwfd bwf restic; do
	# bwfd finds ./restic next to itself (contracts §27.4.4); the tray
	# finds bwfd next to itself (§27.4.5).
	install -m 0755 "$WORK/universal/$b" "$APP/Contents/MacOS/$b"
done
cp LICENSE "$APP/Contents/Resources/LICENSE"
cp "$WORK/THIRD_PARTY_LICENSES.txt" "$APP/Contents/Resources/THIRD_PARTY_LICENSES.txt"
cp README.md "$APP/Contents/Resources/README.md"
# The uninstaller, where the user guide points to it.
install -m 0755 packaging/macos/uninstall.sh "$APP/Contents/Resources/uninstall.sh"
# The icon: the tray's "ok" icon at every size an .icns holds.
ICONSET="$WORK/bwf.iconset"
mkdir -p "$ICONSET"
for s in 16 32 128 256 512; do
	sips -z "$s" "$s" "$WORK/src/internal/tray/icons/ok.png" --out "$ICONSET/icon_${s}x${s}.png" >/dev/null
	d=$((s * 2))
	sips -z "$d" "$d" "$WORK/src/internal/tray/icons/ok.png" --out "$ICONSET/icon_${s}x${s}@2x.png" >/dev/null
done
iconutil -c icns -o "$APP/Contents/Resources/bwf.icns" "$ICONSET"

# 3. The component package: the app, and links so that bwf and bwfd work
#    in a Terminal; postinstall starts the tray for the console user.
mkdir -p "$ROOT/usr/local/bin"
ln -s /Applications/bwf.app/Contents/MacOS/bwf "$ROOT/usr/local/bin/bwf"
ln -s /Applications/bwf.app/Contents/MacOS/bwfd "$ROOT/usr/local/bin/bwfd"
SCRIPTS="$WORK/scripts"
mkdir -p "$SCRIPTS"
install -m 0755 packaging/macos/postinstall "$SCRIPTS/postinstall"
cp packaging/macos/com.backupwithfriends.bwf-tray.plist.in "$SCRIPTS/"
# The app is installed where it is put, not "relocated" to a copy the
# installer finds elsewhere on the disk.
pkgbuild --analyze --root "$ROOT" "$WORK/component.plist"
plutil -replace 0.BundleIsRelocatable -bool NO "$WORK/component.plist"
pkgbuild --root "$ROOT" --component-plist "$WORK/component.plist" --scripts "$SCRIPTS" \
	--identifier com.backupwithfriends.bwf --version "$SHORT" --install-location / "$WORK/bwf.pkg"

# 4. The product archive (unsigned).
sed "s/@SHORTVERSION@/$SHORT/" packaging/macos/distribution.xml.in >"$WORK/distribution.xml"
productbuild --distribution "$WORK/distribution.xml" --package-path "$WORK" "$OUT/bwf-$VERSION-macos.pkg"
echo "built $OUT/bwf-$VERSION-macos.pkg (unsigned)"
