#!/usr/bin/env bash
# release-macos.sh: the Mac step of a release, driven from the Linux
# machine that ran scripts/release.sh (docs/building.md §8).
#
#   scripts/release-macos.sh [--port N] [--cert PEM] MAC DIST_DIR
#
# MAC is an ssh destination: the build account on the Mac (user@host,
# or a name from ~/.ssh/config);
# DIST_DIR is the release's dist/VERSION directory. It copies
# macos/bwf-VERSION-macos-inputs.tar.gz to the Mac, runs
# packaging/macos/build-pkg.sh there with the signing keychain unlocked
# (locked again afterwards), copies the two packages back into
# DIST_DIR/macos/, and rewrites SHA256SUMS as release.sh does. Nothing is
# uploaded.
#
# The app is signed with the project's certificate and no other: the
# certificate in packaging/macos/bwf-code-signing.pem (public), chosen in
# the keychain by its SHA-1 fingerprint. The step fails if either app's
# designated requirement does not name that certificate, since a release
# signed by another one (or ad-hoc) makes every user answer macOS's
# questions again. --cert PEM tries the step with another certificate:
# the packages then go to .cache/release/macos-test/VERSION/, never to
# DIST_DIR.
#
# The Mac needs, for that account: the keychain and ~/.bwf-signing that
# packaging/macos/make-signing-cert.sh makes (or, for a trial, any
# keychain codesign can use without a dialog), the Xcode command line
# tools, and Go at the version in BUILD.env in /usr/local/go/bin or on
# PATH. Nobody needs to be logged in at the screen, and the account
# needs no administrator rights. It works in ~/bwf-release/ and removes
# it when the step succeeds.
#
# It also fails if the packages contain the Mac's home path, user name
# or host names (release.sh's scan only knows the Linux machine).

set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
PORT=
CERT=
while [ $# -gt 0 ]; do
	case $1 in
	--port) PORT=$2; shift 2 ;;
	--cert) CERT=$2; shift 2 ;;
	-h|--help) sed -n '2,32p' "$0"; exit 0 ;;
	--*) echo "unknown option $1" >&2; exit 2 ;;
	*) break ;;
	esac
done
[ $# -eq 2 ] || { echo "usage: scripts/release-macos.sh [--port N] [--cert PEM] MAC DIST_DIR" >&2; exit 2; }
MAC=$1
DIST=$(cd "$2" && pwd)

SSH=(ssh -o BatchMode=yes)
SCP=(scp -q -o BatchMode=yes)
if [ -n "$PORT" ]; then SSH+=(-p "$PORT"); SCP+=(-P "$PORT"); fi

INPUTS=$(find "$DIST/macos" -maxdepth 1 -name 'bwf-*-macos-inputs.tar.gz' 2>/dev/null)
[ -n "$INPUTS" ] && [ "$(printf '%s\n' "$INPUTS" | wc -l)" -eq 1 ] ||
	{ echo "$DIST/macos holds no single bwf-*-macos-inputs.tar.gz: run scripts/release.sh first" >&2; exit 1; }
NAME=$(basename "$INPUTS" .tar.gz) # bwf-VERSION-macos-inputs
VERSION=${NAME#bwf-}
VERSION=${VERSION%-macos-inputs}

if [ -n "$CERT" ]; then
	OUT="$ROOT/.cache/release/macos-test/$VERSION"
	echo "--cert given: a trial, not a release; packages go to $OUT"
else
	CERT="$ROOT/packaging/macos/bwf-code-signing.pem"
	[ -f "$CERT" ] || { echo "$CERT is missing: the project's certificate is not made yet (docs/building.md §9); try the step with --cert PEM" >&2; exit 1; }
	OUT="$DIST/macos"
fi
FP=$(openssl x509 -in "$CERT" -noout -fingerprint -sha1 | sed 's/.*=//; s/://g' | tr 'A-F' 'a-f')
[ ${#FP} -eq 40 ] || { echo "cannot read a certificate from $CERT" >&2; exit 1; }
echo "signing with the certificate $FP"

# Expanded by the Mac's shell, not here.
# shellcheck disable=SC2088
REMOTE='~/bwf-release'
"${SSH[@]}" "$MAC" "rm -rf $REMOTE && mkdir -p $REMOTE"
"${SCP[@]}" "$INPUTS" "$MAC:bwf-release/"

# The Mac side. Arguments: NAME FP.
"${SSH[@]}" "$MAC" "cat > $REMOTE/build.sh" <<'MAC'
set -eu
NAME=$1 FP=$2
export PATH="/usr/local/go/bin:$PATH"
cd ~/bwf-release
tar -xzf "$NAME.tar.gz"
cd "$NAME"
KC=~/Library/Keychains/bwf-signing.keychain-db
if [ -f ~/.bwf-signing/keychain-password ] && [ -f "$KC" ]; then
	security unlock-keychain -p "$(cat ~/.bwf-signing/keychain-password)" "$KC"
	trap 'security lock-keychain "$KC"' EXIT
fi
# Not -v: that lists trusted identities only, and codesign needs no
# trust when the identity is named by its fingerprint.
security find-identity -p codesigning | grep -qi "$FP" ||
	{ echo "no code-signing identity $FP in the keychain" >&2; exit 1; }
BWF_MACOS_SIGN_IDENTITY=$(echo "$FP" | tr 'a-f' 'A-F') sh packaging/macos/build-pkg.sh
fail=0
mkdir -p ~/bwf-release/expand
for p in out/*.pkg; do
	x=~/bwf-release/expand/$(basename "$p" .pkg)
	pkgutil --expand-full "$p" "$x" >/dev/null
	app=$(find "$x" -type d -name bwf.app -path '*Payload*' | head -1)
	codesign --verify --strict "$app"
	dr=$(codesign -d -r - "$app" 2>&1 | sed -n 's/^designated => //p')
	case $(echo "$dr" | tr 'A-F' 'a-f') in
	*"certificate leaf = H\"$FP\""*) echo "$(basename "$p"): $dr" ;;
	*) echo "$(basename "$p"): designated requirement does not name $FP: $dr" >&2; fail=1 ;;
	esac
	# The Mac's own names must not be in what users download.
	for v in "$HOME" "$(id -un)" "$(scutil --get LocalHostName 2>/dev/null)" "$(scutil --get ComputerName 2>/dev/null)" "$(hostname -s)"; do
		[ ${#v} -ge 4 ] || continue
		if grep -rlF -- "$v" "$x" >/dev/null 2>&1; then
			echo "$(basename "$p") contains a value of this Mac ($v):" >&2
			grep -rlF -- "$v" "$x" | sed "s|^$x/|  |" | head >&2
			fail=1
		fi
	done
done
{
	echo "macOS packages (scripts/release-macos.sh):"
	echo "  $(sw_vers -productName) $(sw_vers -productVersion) $(uname -m)"
	echo "  $(go version)"
	echo "  command line tools $(pkgutil --pkg-info=com.apple.pkg.CLTools_Executables 2>/dev/null | sed -n 's/^version: //p')"
	echo "  bwf.app signed by the certificate SHA-1 $FP"
} > out/buildinfo
exit $fail
MAC
"${SSH[@]}" "$MAC" "sh $REMOTE/build.sh $NAME $FP"

mkdir -p "$OUT"
"${SCP[@]}" "$MAC:bwf-release/$NAME/out/bwf-$VERSION-macos-user.pkg" "$MAC:bwf-release/$NAME/out/bwf-$VERSION-macos-system.pkg" "$MAC:bwf-release/$NAME/out/buildinfo" "$OUT/"
"${SSH[@]}" "$MAC" "rm -rf $REMOTE"

if [ "$OUT" = "$DIST/macos" ]; then
	cat "$OUT/buildinfo" >>"$DIST/BUILDINFO.txt"
	rm "$OUT/buildinfo"
	# The same list and order as release.sh's step_checksums.
	list=$(cd "$DIST" && find . -type f ! -name SHA256SUMS ! -name BUILDINFO.txt | sed 's|^\./||' | LC_ALL=C sort)
	(cd "$DIST" && printf '%s\n' "$list" | xargs -r sha256sum) >"$DIST/SHA256SUMS.new"
	mv "$DIST/SHA256SUMS.new" "$DIST/SHA256SUMS"
	echo "SHA256SUMS: $(grep -c . "$DIST/SHA256SUMS") files"
fi
ls -l "$OUT"/*.pkg
