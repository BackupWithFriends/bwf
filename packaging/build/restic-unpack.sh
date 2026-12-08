#!/usr/bin/env bash
# packaging/build/restic-unpack.sh: unpacks the checked restic release
# files (contracts §27.12) with tools/cmd/bwf-extract (/tools). Runs
# inside the pinned Go container with no network: /dl holds restic_VERSION_OS_ARCH.bz2 (or .zip) files whose
# checksums scripts/release.sh has already compared with the pinned ones;
# /out/OS-ARCH/ receives restic (restic.exe). Environment: RESTIC_VERSION.
set -euo pipefail

for f in /dl/*; do
	b=$(basename "$f")
	rest=${b#"restic_${RESTIC_VERSION}_"}
	rest=${rest%.*}
	d=/out/${rest/_/-}
	mkdir -p "$d"
	case "$b" in
	*.bz2) /tools/bwf-extract -o "$d/restic" "$f" ;;
	*.zip) /tools/bwf-extract -o "$d/restic.exe" -member "restic_${RESTIC_VERSION}_${rest}.exe" "$f" ;;
	esac
done

# The copy for this container's architecture must say it is the pinned
# version.
a=$(uname -m)
case "$a" in x86_64) a=amd64 ;; aarch64) a=arm64 ;; esac
if [ -x "/out/linux-$a/restic" ]; then
	v=$("/out/linux-$a/restic" version | head -1)
	case "$v" in
	"restic $RESTIC_VERSION "*) echo "$v" ;;
	*)
		echo "restic says: $v, pinned $RESTIC_VERSION" >&2
		exit 1
		;;
	esac
fi
