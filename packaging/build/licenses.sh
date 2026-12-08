#!/usr/bin/env bash
# packaging/build/licenses.sh: the third-party licence files of every
# artifact kind (contracts §27.13.3), with tools/cmd/bwf-licenses. Runs
# inside the pinned Go container: source at /src (read-only), the built
# tools and the output at /out. Environment: RESTIC_VERSION, ALL_TARGETS,
# RV_TARGETS. Writes /out/licenses/OS-ARCH/{archive,image,package,
# rendezvous}.txt and, for Linux, the Debian copyright file.
set -euo pipefail

L=/out/tools/bwf-licenses
R=(-restic-license packaging/restic/LICENSE-restic -restic-version "$RESTIC_VERSION")
for t in $ALL_TARGETS; do
	os=${t%/*}
	arch=${t#*/}
	d=/out/licenses/$os-$arch
	mkdir -p "$d"
	tray=(./cmd/bwf-tray)
	# bwf-tray for macOS is built on a Mac (cgo): not in these archives.
	[ "$os" = darwin ] && tray=()
	# Archives: bwfd, bwf, bwf-tray; no restic.
	"$L" -goos "$os" -goarch "$arch" -o "$d/archive.txt" ./cmd/bwfd ./cmd/bwf "${tray[@]}"
	# Artifacts that bundle restic.
	case "$os" in
	linux)
		"$L" -goos "$os" -goarch "$arch" -o "$d/image.txt" "${R[@]}" ./cmd/bwfd ./cmd/bwf
		"$L" -goos "$os" -goarch "$arch" -o "$d/package.txt" -debian-copyright "$d/copyright" "${R[@]}" \
			./cmd/bwfd ./cmd/bwf ./cmd/bwf-tray
		;;
	windows)
		"$L" -goos "$os" -goarch "$arch" -o "$d/package.txt" "${R[@]}" ./cmd/bwfd ./cmd/bwf ./cmd/bwf-tray
		;;
	darwin)
		"$L" -goos "$os" -goarch "$arch" -o "$d/package.txt" "${R[@]}" ./cmd/bwfd ./cmd/bwf
		;;
	esac
done
for t in $RV_TARGETS; do
	os=${t%/*}
	arch=${t#*/}
	"$L" -goos "$os" -goarch "$arch" -o "/out/licenses/$os-$arch/rendezvous.txt" ./cmd/bwf-rendezvous
done
