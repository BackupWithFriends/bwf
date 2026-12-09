#!/usr/bin/env bash
# scripts/ci-restic.sh OS ARCH DIR: downloads the pinned restic release for
# the CI (contracts §28.8.1), checks its SHA-256 against
# packaging/restic/restic-0.18.1.sha256 and unpacks it to DIR/restic, or
# DIR/restic.exe for windows. Prints the file's path. Exit status 1 if the
# checksum does not match.
set -euo pipefail

if [ "$#" -ne 3 ]; then
	echo "usage: ci-restic.sh OS ARCH DIR" >&2
	exit 2
fi
os=$1
arch=$2
dir=$3
version=0.18.1
root=$(cd "$(dirname "$0")/.." && pwd)
pins=$root/packaging/restic/restic-$version.sha256

ext=bz2
[ "$os" = windows ] && ext=zip
name=restic_${version}_${os}_${arch}.$ext

want=$(awk -v n="$name" '$2 == n { print $1 }' "$pins")
if [ -z "$want" ]; then
	echo "no checksum for $name in $pins" >&2
	exit 1
fi

mkdir -p "$dir"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/$name" \
	"https://github.com/restic/restic/releases/download/v$version/$name"

if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$name" | awk '{ print $1 }')
else
	got=$(shasum -a 256 "$tmp/$name" | awk '{ print $1 }')
fi
if [ "$got" != "$want" ]; then
	echo "checksum mismatch for $name: got $got, want $want" >&2
	exit 1
fi

if [ "$os" = windows ]; then
	# Git Bash on the runner may lack unzip: fall back to 7z, then PowerShell.
	if command -v unzip >/dev/null 2>&1; then
		unzip -o -q "$tmp/$name" -d "$tmp/x"
	elif command -v 7z >/dev/null 2>&1; then
		7z x -y -o"$tmp/x" "$tmp/$name" >/dev/null
	else
		powershell.exe -NoProfile -Command \
			"Expand-Archive -Force -LiteralPath '$(cygpath -w "$tmp/$name")' -DestinationPath '$(cygpath -w "$tmp/x")'"
	fi
	mv "$(find "$tmp/x" -name 'restic*.exe' | head -n 1)" "$dir/restic.exe"
	out=$dir/restic.exe
else
	bunzip2 -c "$tmp/$name" >"$dir/restic"
	chmod +x "$dir/restic"
	out=$dir/restic
fi
echo "$out"
