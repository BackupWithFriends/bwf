#!/usr/bin/env bash
# packaging/build/go-build.sh: the release builds (contracts §27.13.2).
# Runs inside the pinned Go container, started by scripts/release.sh with
# the source at /src (read-only) and the output directory at /out.
# Environment: VERSION, COMMIT, GO_VERSION, ALL_TARGETS, TRAY_TARGETS,
# RV_TARGETS (space-separated OS/ARCH lists), and CGO_ENABLED=0,
# GOTOOLCHAIN=local, GOFLAGS=-mod=readonly set by the caller.
# It never uploads anything; network only for Go module downloads.
set -euo pipefail

v=$(go env GOVERSION)
[ "$v" = "$GO_VERSION" ] || { echo "the Go image has $v, pinned $GO_VERSION" >&2; exit 1; }
[ -z "$(go env GOEXPERIMENT)" ] || { echo "GOEXPERIMENT is set in the Go image" >&2; exit 1; }

ld="-s -w -buildid= -X github.com/backupwithfriends/bwf/internal/version.Version=$VERSION -X github.com/backupwithfriends/bwf/internal/version.Commit=$COMMIT"

# build OS ARCH NAME [EXTRA_LDFLAGS]
build() {
	local ext=""
	[ "$1" = windows ] && ext=.exe
	echo "build $3 $1/$2"
	GOOS=$1 GOARCH=$2 go build -trimpath -buildvcs=false -ldflags "$ld ${4:-}" -o "/out/$1-$2/$3$ext" "./cmd/$3"
}

for t in $ALL_TARGETS; do
	build "${t%/*}" "${t#*/}" bwfd
	build "${t%/*}" "${t#*/}" bwf
done
for t in $TRAY_TARGETS; do
	extra=""
	# A GUI program on Windows: no console window.
	[ "${t%/*}" = windows ] && extra=-H=windowsgui
	build "${t%/*}" "${t#*/}" bwf-tray "$extra"
done
for t in $RV_TARGETS; do
	build "${t%/*}" "${t#*/}" bwf-rendezvous
done

# The tools module (standard library only), for use in this image.
mkdir -p /out/tools
(cd tools && GOFLAGS='' go build -trimpath -buildvcs=false -o /out/tools/ ./cmd/...)
go version >/out/go-version.txt
