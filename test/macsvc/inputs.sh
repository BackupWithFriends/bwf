#!/bin/sh
# test/macsvc/inputs.sh DIR: makes, from this checkout, a directory laid
# out as the release's macos-inputs tarball (scripts/release.sh, step
# macos; contracts §27.11), for packaging/macos/build-pkg.sh on a Mac in
# CI: BUILD.env (a test version, the Go in use), the source tarball of
# HEAD, bwfd and bwf for darwin arm64 and amd64 (CGO_ENABLED=0, the
# release's flags), the pinned restic for both (scripts/ci-restic.sh,
# checksums checked), and the packaging/macos files. Not a release: the
# release builds these with its pinned images.
set -eu

[ "$#" -eq 1 ] || { echo "usage: inputs.sh DIR" >&2; exit 2; }
src=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$1"
out=$(cd "$1" && pwd)
cd "$src"

VERSION=0.0.0-ci
COMMIT=$(git rev-parse HEAD)
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)
printf 'VERSION=%s\nCOMMIT=%s\nSOURCE_DATE_EPOCH=%s\nGO_VERSION=%s\n' \
	"$VERSION" "$COMMIT" "$SOURCE_DATE_EPOCH" "$(go env GOVERSION)" >"$out/BUILD.env"
git archive --format=tar --prefix="bwf-$VERSION/" HEAD | gzip -n >"$out/bwf-$VERSION-src.tar.gz"

ld="-s -w -buildid= -X github.com/backupwithfriends/bwf/internal/version.Version=$VERSION -X github.com/backupwithfriends/bwf/internal/version.Commit=$COMMIT"
for a in arm64 amd64; do
	for c in bwfd bwf; do
		CGO_ENABLED=0 GOOS=darwin GOARCH=$a go build -trimpath -buildvcs=false -ldflags "$ld" -o "$out/darwin-$a/$c" "./cmd/$c"
	done
	bash scripts/ci-restic.sh darwin "$a" "$out/darwin-$a" >/dev/null
done
mkdir -p "$out/packaging"
rm -rf "$out/packaging/macos"
cp -R packaging/macos "$out/packaging/"
cp LICENSE README.md "$out/"
echo "inputs in $out"
