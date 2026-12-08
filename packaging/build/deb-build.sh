#!/usr/bin/env bash
# packaging/build/deb-build.sh: builds and lints the .deb (contracts
# §27.7). Runs inside the deb tool image (the pinned Debian image plus
# lintian) with no network; /w/root is the staged package tree.
# Environment: DPKG_VERSION, LINTIAN_VERSION (asserted), OUTNAME,
# SKIP_LINT, SOURCE_DATE_EPOCH. Writes /w/OUTNAME and /w/lintian.txt.
set -euo pipefail

v=$(dpkg-query -W -f '${Version}' dpkg)
[ "$v" = "$DPKG_VERSION" ] || { echo "dpkg is $v, pinned $DPKG_VERSION: update the pin in scripts/release.sh and DECISIONS.md after a lint run" >&2; exit 1; }
v=$(dpkg-query -W -f '${Version}' lintian)
[ "$v" = "$LINTIAN_VERSION" ] || { echo "lintian is $v, pinned $LINTIAN_VERSION: update the pin in scripts/release.sh and DECISIONS.md after a lint run" >&2; exit 1; }

# DEBIAN/md5sums: the files' checksums, for "dpkg --verify" (dpkg-deb
# does not write it).
(cd /w/root && find . -path ./DEBIAN -prune -o -type f -print | sed 's|^\./||' | LC_ALL=C sort |
	xargs -d '\n' md5sum >DEBIAN/md5sums)
chmod 0644 /w/root/DEBIAN/md5sums
dpkg-deb --root-owner-group -Zxz --build /w/root "/w/$OUTNAME"
if [ "$SKIP_LINT" != 1 ]; then
	# Zero errors; every remaining tag is overridden with a comment in
	# packaging/deb/lintian-overrides (installed in the package).
	lintian --fail-on error,warning --display-info --show-overrides "/w/$OUTNAME" | tee /w/lintian.txt
fi
