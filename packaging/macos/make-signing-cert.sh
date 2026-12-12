#!/bin/sh
# make-signing-cert.sh: makes the project's own code-signing
# certificate, once, on the owner's Mac (docs/building.md §9). It is
# not an Apple certificate: Gatekeeper still calls bwf an unidentified
# developer. What it gives is a signature that stays the same from one
# version to the next, so that macOS keeps the permissions a user gave
# bwf.app (local network, Desktop, Documents, Photos) across updates.
# Changing it later makes every user answer those questions again, so
# it is made for 20 years and kept.
#
# Usage: sh packaging/macos/make-signing-cert.sh DIR
#
# Writes DIR/bwf-code-signing.p12 (the key and certificate, encrypted
# with a passphrase you choose: keep it offline, as you would any
# signing key; whoever has it can make an app that macOS treats as
# bwf), imports it into your login keychain for codesign, and trusts
# the certificate for code signing on this Mac only (macOS asks for
# your password in a dialog). Users never install it.
#
# On another Mac, import and trust an existing one instead:
#   security import bwf-code-signing.p12 -k ~/Library/Keychains/login.keychain-db -T /usr/bin/codesign
#   security add-trusted-cert -r trustRoot -p codeSign -k ~/Library/Keychains/login.keychain-db bwf-code-signing.pem
#
# Then: BWF_MACOS_SIGN_IDENTITY="Backup With Friends code signing" sh packaging/macos/build-pkg.sh
set -eu
umask 077
DIR=${1:?usage: make-signing-cert.sh DIR}
NAME="Backup With Friends code signing"
KC="$HOME/Library/Keychains/login.keychain-db"
[ ! -e "$DIR/bwf-code-signing.p12" ] || { echo "$DIR/bwf-code-signing.p12 exists; keep using it (to put it in this Mac's keychain, see \"On another Mac\" at the top of this script)" >&2; exit 1; }
# A second certificate of the same name would leave codesign choosing
# between two identities, and a build signed by the new one would make
# every user answer macOS's questions again.
if security find-certificate -c "$NAME" "$KC" >/dev/null 2>&1; then
	echo "your login keychain already has a certificate called \"$NAME\"; keep using it (or delete it in Keychain Access first)" >&2
	exit 1
fi
mkdir -p "$DIR"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"; [ ! -t 0 ] || stty echo' EXIT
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
printf 'Choose a passphrase for the .p12 (you need it to import the key on another Mac): '
[ ! -t 0 ] || stty -echo
IFS= read -r P12PASS
[ ! -t 0 ] || { stty echo; echo; }
[ -n "$P12PASS" ] || { echo "no passphrase given" >&2; exit 1; }
export P12PASS
/usr/bin/openssl pkcs12 -export -inkey "$TMP/key.pem" -in "$DIR/bwf-code-signing.pem" \
	-name "$NAME" -out "$DIR/bwf-code-signing.p12" -passout env:P12PASS
# security import takes the passphrase only as an argument, so for that
# moment it is visible in the process list of this Mac.
security import "$DIR/bwf-code-signing.p12" -k "$KC" -P "$P12PASS" -T /usr/bin/codesign
unset P12PASS
echo "macOS now asks for your password to trust the certificate for code signing."
security add-trusted-cert -r trustRoot -p codeSign -k "$KC" "$DIR/bwf-code-signing.pem"
security find-identity -v -p codesigning "$KC" | grep "$NAME"
echo "Done. Keep $DIR/bwf-code-signing.p12 and its passphrase offline; the certificate (.pem) is public."
