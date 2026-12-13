#!/bin/sh
# make-signing-cert.sh: makes the project's own code-signing
# certificate, once, in the account on the Mac that builds releases
# (docs/building.md §9). It is not an Apple certificate: Gatekeeper still
# calls bwf an unidentified developer. What it gives is a signature that
# stays the same from one version to the next, so that macOS keeps the
# permissions a user gave bwf.app (local network, Desktop, Documents,
# Photos) across updates. Changing it later makes every user answer
# those questions again, so it is made for 20 years and kept.
#
# Usage, as the build account (over ssh is fine; no dialog, no password
# to type):
#
#	sh make-signing-cert.sh
#
# It writes, in ~/.bwf-signing (0700):
#   bwf-code-signing.p12         the key and certificate, encrypted
#   p12-passphrase               the .p12's passphrase (random)
#   bwf-code-signing.pem         the certificate (public: commit it as
#                                packaging/macos/bwf-code-signing.pem)
#   keychain-password            the password of the keychain below
#                                (random)
# and makes ~/Library/Keychains/bwf-signing.keychain-db holding the key,
# with codesign allowed to use it without asking, on the account's
# keychain search list. scripts/release-macos.sh unlocks it for a build
# and locks it again. The certificate is not trusted anywhere: codesign
# needs no trust when the identity is named by its SHA-1 fingerprint, and
# users never install it.
#
# Copy the .p12 and its passphrase somewhere safe off this Mac: whoever
# has them can make an app that macOS treats as bwf, and losing them
# costs every user the questions again. The passwords are given to
# security(1) as arguments, so for those moments they are visible in
# this Mac's process list.
#
# To put an existing .p12 on another Mac: put it and p12-passphrase in
# ~/.bwf-signing, make a keychain-password file (openssl rand -base64
# 32), and run the commands below from "Keychain" on.
set -eu
umask 077
NAME="Backup With Friends code signing"
DIR="$HOME/.bwf-signing"
KC="$HOME/Library/Keychains/bwf-signing.keychain-db"
[ ! -e "$DIR/bwf-code-signing.p12" ] || { echo "$DIR/bwf-code-signing.p12 exists; keep using it" >&2; exit 1; }
[ ! -e "$KC" ] || { echo "$KC exists; keep using it" >&2; exit 1; }
mkdir -p "$DIR" "$HOME/Library/Keychains"
chmod 700 "$DIR"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
cat >"$TMP/cert.cnf" <<CNF
[req]
distinguished_name = dn
x509_extensions = ext
prompt = no
[dn]
CN = $NAME
[ext]
basicConstraints = critical,CA:false
keyUsage = critical,digitalSignature
extendedKeyUsage = critical,codeSigning
subjectKeyIdentifier = hash
CNF
# macOS's own openssl (LibreSSL) writes a .p12 the keychain can import.
/usr/bin/openssl req -x509 -newkey rsa:3072 -nodes -days 7300 -config "$TMP/cert.cnf" \
	-keyout "$TMP/key.pem" -out "$DIR/bwf-code-signing.pem" 2>/dev/null
/usr/bin/openssl rand -base64 32 >"$DIR/p12-passphrase"
/usr/bin/openssl rand -base64 32 >"$DIR/keychain-password"
/usr/bin/openssl pkcs12 -export -inkey "$TMP/key.pem" -in "$DIR/bwf-code-signing.pem" \
	-name "$NAME" -out "$DIR/bwf-code-signing.p12" -passout file:"$DIR/p12-passphrase"
chmod 644 "$DIR/bwf-code-signing.pem"

# Keychain
P12PASS=$(cat "$DIR/p12-passphrase")
KCPASS=$(cat "$DIR/keychain-password")
security create-keychain -p "$KCPASS" "$KC"
security set-keychain-settings "$KC" # no automatic locking
security unlock-keychain -p "$KCPASS" "$KC"
security import "$DIR/bwf-code-signing.p12" -k "$KC" -P "$P12PASS" -T /usr/bin/codesign >/dev/null
# Lets codesign use the key without the "wants to access key" dialog.
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$KCPASS" "$KC" >/dev/null
# shellcheck disable=SC2046 # one keychain path per line, none with spaces
security list-keychains -d user -s "$KC" $(security list-keychains -d user | tr -d '"' | grep -v "^ *$KC\$")
security lock-keychain "$KC"
unset P12PASS KCPASS
FP=$(/usr/bin/openssl x509 -in "$DIR/bwf-code-signing.pem" -noout -fingerprint -sha1 | sed 's/.*=//; s/://g')
echo "Made \"$NAME\", SHA-1 $FP, in $KC."
echo "Commit $DIR/bwf-code-signing.pem as packaging/macos/bwf-code-signing.pem; keep the .p12 and p12-passphrase safe off this Mac."
