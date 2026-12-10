#!/usr/bin/env bash
# test/winsvc/msi-variants.sh: the MSIs the CI job windows-service
# installs (contracts §35.10), after scripts/release.sh --only msi built
# the release's two in DIST. Writes to OUT, for KIND user and system:
#
#   KIND.msi        the release's MSI
#   KIND-again.msi  the same version again, another ProductCode (wixl
#                   makes a new one each build): a same-version upgrade
#   KIND-old.msi    version 0.0.1: an upgrade from it, and a downgrade
#                   to it that is refused
#
# The variants are built from the files of the release's MSI by
# packaging/build/msi-build.sh in the release's own tool image (which
# release.sh left in podman's storage), with its checks. Run from the
# repository's top directory with rootless podman.
#
#   test/winsvc/msi-variants.sh DIST OUT
set -euo pipefail
[ $# -eq 2 ] || { echo "usage: $0 DIST OUT" >&2; exit 2; }
dist=$1 out=$2
# (awk reads all its input: an early exit, as grep -m1 does, can fail
# the pipeline with SIGPIPE under pipefail.)
img=$(podman images --format '{{.Repository}}:{{.Tag}}' | awk '/^localhost\/bwf-rel-tools-rpm:/ && !f {print; f = 1}')
[ -n "$img" ] || { echo "no release tool image: run scripts/release.sh --only msi first" >&2; exit 1; }
msitools=$(sed -n 's/^MSITOOLS_VERSION=//p' scripts/release.sh)
z="" ro=":ro"
if command -v selinuxenabled >/dev/null && selinuxenabled; then z=":Z" ro=":ro,Z"; fi
w=$(mktemp -d)
trap 'rm -rf "$w"' EXIT
mkdir -p "$out"
for kind in user system; do
	src=$(find "$dist" -name "bwf-*-windows-amd64-$kind.msi" | awk 'NR == 1')
	[ -n "$src" ] || { echo "no $kind MSI in $dist" >&2; exit 1; }
	cp "$src" "$out/$kind.msi"
	d="$w/$kind"
	mkdir -p "$d/x" "$d/files"
	cp "$src" "$d/x/in.msi"
	cp "packaging/windows/bwf-$kind.wxs" "$d/"
	podman run --rm --network=none -v "$d:/w$z" -w /w/x "$img" msiextract in.msi >/dev/null
	find "$d/x" -type f ! -name in.msi -exec cp {} "$d/files/" \;
	ver=$(podman run --rm --network=none -v "$d:/w$z" "$img" msiinfo export /w/x/in.msi Property | tr -d '\r' | awk -F '\t' '$1 == "ProductVersion" {print $2}')
	[ -n "$ver" ] || { echo "the $kind MSI has no ProductVersion" >&2; exit 1; }
	for v in "again:$ver" "old:0.0.1"; do
		name=${v%%:*}
		podman run --rm --network=none -v "$d:/w$z" -v "$PWD/packaging/build:/build$ro" \
			-e MSITOOLS_VERSION="$msitools" -e MSIVERSION="${v#*:}" -e KIND="$kind" -e OUTNAME="$name.msi" \
			"$img" bash /build/msi-build.sh >"$d/$name.log" 2>&1 || { cat "$d/$name.log" >&2; exit 1; }
		cp "$d/$name.msi" "$out/$kind-$name.msi"
	done
	echo "$kind: $(basename "$src") (ProductVersion $ver), again, old (0.0.1)"
done
