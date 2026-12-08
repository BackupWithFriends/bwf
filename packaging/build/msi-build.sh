#!/usr/bin/env bash
# packaging/build/msi-build.sh: builds the per-user Windows MSI with wixl
# (contracts §27.10). Runs inside the rpm tool image (msitools) with no
# network; /w/files holds the files to install, /w/bwf.wxs the source.
# Environment: MSITOOLS_VERSION (asserted), MSIVERSION (the
# ProductVersion, MAJOR.MINOR.BUILD), OUTNAME. Writes /w/OUTNAME and
# /w/suminfo.txt; fails if the package would ask for elevation, or if its
# ProductVersion or its upgrade rows are not what upgrades rely on.
set -euo pipefail

v=$(rpm -q --qf '%{VERSION}-%{RELEASE}' msitools)
[ "$v" = "$MSITOOLS_VERSION" ] || { echo "msitools is $v, pinned $MSITOOLS_VERSION: update the pin in scripts/release.sh and DECISIONS.md" >&2; exit 1; }

cd /w/files
wixl -a x64 -D Version="$MSIVERSION" -o "/w/$OUTNAME" /w/bwf.wxs
msiinfo suminfo "/w/$OUTNAME" | tee /w/suminfo.txt
# The summary's Word Count (PID_WORDCOUNT, which msiinfo prints as
# "Source: N (hex)"), bit 3 (value 8): elevated privileges are not
# required (a per-user package).
wc=$(sed -n 's/^Source: \([0-9][0-9]*\) .*/\1/p' /w/suminfo.txt)
[ -n "$wc" ] || { echo "msiinfo printed no word count" >&2; exit 1; }
[ $((wc & 8)) -eq 8 ] || { echo "the MSI would ask for elevation (word count $wc)" >&2; exit 1; }
echo "$wc" >/w/wordcount.txt

# The ProductVersion is the one asked for, and the Upgrade table has the
# three rows a major upgrade needs: an older version (attribute 1:
# migrate features), the same version (0x300: both bounds inclusive, so
# an installer of the same version replaces the installed one), and the
# downgrade check.
# msiinfo export writes CRLF line ends.
pv=$(msiinfo export "/w/$OUTNAME" Property | tr -d '\r' | awk -F '\t' '$1 == "ProductVersion" {print $2}')
[ "$pv" = "$MSIVERSION" ] || { echo "the MSI's ProductVersion is $pv, want $MSIVERSION" >&2; exit 1; }
msiinfo export "/w/$OUTNAME" Upgrade | tr -d '\r' >/w/upgrade.txt
for prop in WIX_UPGRADE_DETECTED WIX_SAME_VERSION_UPGRADE_DETECTED WIX_DOWNGRADE_DETECTED; do
	grep -q "	$prop\$" /w/upgrade.txt || { echo "the MSI's Upgrade table has no $prop row:" >&2; cat /w/upgrade.txt >&2; exit 1; }
done
same=$(awk -F '\t' '$7 == "WIX_SAME_VERSION_UPGRADE_DETECTED" {print $5}' /w/upgrade.txt)
[ $((same & 0x300)) -eq $((0x300)) ] || { echo "the same-version upgrade row has attributes $same" >&2; exit 1; }
echo "ProductVersion $pv; upgrade rows:"
cat /w/upgrade.txt
