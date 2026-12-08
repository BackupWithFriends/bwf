#!/usr/bin/env bash
# packaging/build/msi-build.sh: builds the per-user Windows MSI with wixl
# (contracts §27.10). Runs inside the rpm tool image (msitools) with no
# network; /w/files holds the files to install, /w/bwf.wxs the source.
# Environment: MSITOOLS_VERSION (asserted), MSIVERSION (the
# ProductVersion, MAJOR.MINOR.BUILD), OUTNAME. Writes /w/OUTNAME and
# /w/suminfo.txt; fails if the package would ask for elevation, or if its
# ProductVersion, its upgrade rows or its stop actions are not what
# upgrades rely on.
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

# Stopping bwf before an upgrade or a removal (packaging/windows/bwf.wxs):
# the custom actions are what the source asks for (type 51: set a
# property; 50 + 64 = 114: run the EXE the property names, exit status
# ignored), and the five run after CostFinalize, in their order, before
# InstallValidate and RemoveExistingProducts, only when something is
# installed.
msiinfo export "/w/$OUTNAME" CustomAction | tr -d '\r' >/w/customaction.txt
msiinfo export "/w/$OUTNAME" InstallExecuteSequence | tr -d '\r' >/w/sequence.txt
want_ca() { # ACTION TYPE SOURCE TARGET
	awk -F '\t' -v a="$1" -v ty="$2" -v so="$3" -v ta="$4" '$1 == a && $2 == ty && $3 == so && $4 == ta {f = 1} END {exit !f}' /w/customaction.txt ||
		{ echo "the MSI's CustomAction table lacks $1 ($2, $3, $4):" >&2; cat /w/customaction.txt >&2; exit 1; }
}
want_ca BwfSetTaskkill 51 BWF_TASKKILL '[System64Folder]taskkill.exe'
want_ca BwfSetInstalledTray 51 BWF_INSTALLED_TRAY '[INSTALLDIR]bwf-tray.exe'
want_ca BwfEndTrays 114 BWF_TASKKILL '/F /IM bwf-tray.exe'
want_ca BwfStopBwfd 114 BWF_INSTALLED_TRAY '--stop-bwfd --data "[LocalAppDataFolder]bwf"'
want_ca BwfEndBwfd 114 BWF_TASKKILL '/F /T /IM bwfd.exe'
seq() { awk -F '\t' -v a="$1" '$1 == a {print $3}' /w/sequence.txt; }
cond() { awk -F '\t' -v a="$1" '$1 == a {print $2}' /w/sequence.txt; }
prev=$(seq CostFinalize)
for a in BwfSetTaskkill BwfSetInstalledTray BwfEndTrays BwfStopBwfd BwfEndBwfd; do
	n=$(seq "$a")
	[ -n "$n" ] && [ "$n" -gt "$prev" ] || { echo "$a is not sequenced after the step before it ($n after $prev):" >&2; cat /w/sequence.txt >&2; exit 1; }
	[ "$(cond "$a")" = "Installed OR WIX_UPGRADE_DETECTED OR WIX_SAME_VERSION_UPGRADE_DETECTED" ] || { echo "$a has the condition '$(cond "$a")'" >&2; exit 1; }
	prev=$n
done
for a in InstallValidate RemoveExistingProducts; do
	n=$(seq "$a")
	[ -n "$n" ] && [ "$prev" -lt "$n" ] || { echo "the stop actions do not come before $a ($prev, $n)" >&2; exit 1; }
done
echo "stop actions:"
grep '^Bwf' /w/customaction.txt
awk -F '\t' '$1 ~ /^Bwf/ || $1 == "CostFinalize" || $1 == "InstallValidate" || $1 == "RemoveExistingProducts" {print $3 "\t" $1}' /w/sequence.txt | sort -n
