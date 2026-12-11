#!/usr/bin/env bash
# packaging/build/msi-build.sh: builds one of the two Windows MSIs with
# wixl (contracts §27.10, §35.1): KIND user (per-user, no elevation,
# packaging/windows/bwf-user.wxs) or system (per-machine, the bwfd
# service, packaging/windows/bwf-system.wxs). Runs inside the rpm tool
# image (msitools) with no network; /w/files holds the files to install,
# /w/bwf-KIND.wxs the source.
# Environment: MSITOOLS_VERSION (asserted), MSIVERSION (the
# ProductVersion, MAJOR.MINOR.BUILD), OUTNAME, KIND. Writes /w/OUTNAME
# and /w/KIND/ (suminfo.txt, wordcount.txt and the tables checked);
# fails if the package's elevation is not the kind's, or if its
# ProductVersion, its upgrade rows, its custom actions or (system) its
# service are not what installs and upgrades rely on.
set -euo pipefail

v=$(rpm -q --qf '%{VERSION}-%{RELEASE}' msitools)
[ "$v" = "$MSITOOLS_VERSION" ] || { echo "msitools is $v, pinned $MSITOOLS_VERSION: update the pin in scripts/release.sh and DECISIONS.md" >&2; exit 1; }
case "${KIND:-}" in user | system) ;; *) echo "KIND must be user or system" >&2; exit 1 ;; esac
msi="/w/$OUTNAME"
t="/w/$KIND"
mkdir -p "$t"

cd /w/files
wixl -a x64 -D Version="$MSIVERSION" -o "$msi" "/w/bwf-$KIND.wxs"

# Windows Installer loads a table only if its rows are in primary-key
# order (else notes 2211 and 2229 and msiexec 1603); this msitools
# writes the Upgrade table of a MajorUpgrade out of order (DECISIONS.md,
# "MSI tables sorted by key"). msi-sort.py reorders the rows in place;
# every table still exports the same rows, and then none is out of order.
sorter="$(dirname "$0")/msi-sort.py"
msiinfo tables "$msi" | tr -d '\r' >"$t/tables.txt"
exports() { # DIR: every table, its rows sorted, one file each
	mkdir -p "$1"
	local tb
	for tb in _Tables _Columns $(cat "$t/tables.txt"); do msiinfo export "$msi" "$tb" | tr -d '\r' | LC_ALL=C sort >"$1/$tb"; done
}
exports "$t/rows-wixl"
python3 "$sorter" "$msi"
exports "$t/rows-sorted"
diff -r "$t/rows-wixl" "$t/rows-sorted" >&2 || { echo "msi-sort.py changed a table's rows" >&2; exit 1; }
python3 "$sorter" --check "$msi" || { echo "the MSI has a table whose rows are not in key order: Windows Installer cannot load it" >&2; exit 1; }
rm -r "$t/rows-wixl" "$t/rows-sorted"

msiinfo suminfo "$msi" | tee "$t/suminfo.txt"
# The summary's Word Count (PID_WORDCOUNT, which msiinfo prints as
# "Source: N (hex)"), bit 3 (value 8): elevated privileges are not
# required. Set for the user MSI (per-user), clear for the system MSI
# (per-machine: Windows asks for an administrator).
wc=$(sed -n 's/^Source: \([0-9][0-9]*\) .*/\1/p' "$t/suminfo.txt")
[ -n "$wc" ] || { echo "msiinfo printed no word count" >&2; exit 1; }
if [ "$KIND" = user ]; then
	[ $((wc & 8)) -eq 8 ] || { echo "the user MSI would ask for elevation (word count $wc)" >&2; exit 1; }
else
	[ $((wc & 8)) -eq 0 ] || { echo "the system MSI would not ask for elevation (word count $wc)" >&2; exit 1; }
fi
echo "$wc" >"$t/wordcount.txt"

# msiinfo export writes CRLF line ends.
table() { msiinfo export "$msi" "$1" | tr -d '\r' >"$t/$1.txt"; }
for tb in Property Upgrade CustomAction InstallExecuteSequence LaunchCondition AppSearch RegLocator Registry Environment InstallUISequence; do table "$tb"; done

# PATH: set on install, appended, and removed on uninstall. The name's
# "-" is what removes it; "*" makes it the system variable. The pinned
# msitools writes "-" only for Permanent="yes" (the .wxs explains why it
# says so); this catches an msitools that no longer inverts it.
want_env=$([ "$KIND" = user ] && echo '=-PATH' || echo '=-*PATH')
awk -F '\t' -v n="$want_env" '$2 == n && $3 == "[~];[INSTALLDIR]" {f = 1} END {exit !f}' "$t/Environment.txt" ||
	{ echo "the MSI's PATH row is not $want_env (removed on uninstall); flip Permanent in packaging/windows/bwf-$KIND.wxs if msitools changed:" >&2; cat "$t/Environment.txt" >&2; exit 1; }

# The ProductVersion is the one asked for, and the Upgrade table has the
# three rows a major upgrade needs: an older version (attribute 1:
# migrate features), the same version (0x300: both bounds inclusive, so
# an installer of the same version replaces the installed one), and the
# downgrade check.
pv=$(awk -F '\t' '$1 == "ProductVersion" {print $2}' "$t/Property.txt")
[ "$pv" = "$MSIVERSION" ] || { echo "the MSI's ProductVersion is $pv, want $MSIVERSION" >&2; exit 1; }
for prop in WIX_UPGRADE_DETECTED WIX_SAME_VERSION_UPGRADE_DETECTED WIX_DOWNGRADE_DETECTED; do
	grep -q "	$prop\$" "$t/Upgrade.txt" || { echo "the MSI's Upgrade table has no $prop row:" >&2; cat "$t/Upgrade.txt" >&2; exit 1; }
done
same=$(awk -F '\t' '$7 == "WIX_SAME_VERSION_UPGRADE_DETECTED" {print $5}' "$t/Upgrade.txt")
[ $((same & 0x300)) -eq $((0x300)) ] || { echo "the same-version upgrade row has attributes $same" >&2; exit 1; }
echo "ProductVersion $pv; upgrade rows:"
cat "$t/Upgrade.txt"

want_ca() { # ACTION TYPE SOURCE TARGET
	# (ENVIRON, not -v: -v would turn the "\b" of "bwf\bwfd.sock" into a backspace.)
	A="$1" TY="$2" SO="$3" TA="$4" awk -F '\t' '$1 == ENVIRON["A"] && $2 == ENVIRON["TY"] && $3 == ENVIRON["SO"] && $4 == ENVIRON["TA"] {f = 1} END {exit !f}' "$t/CustomAction.txt" ||
		{ echo "the MSI's CustomAction table lacks $1 ($2, $3, $4):" >&2; cat "$t/CustomAction.txt" >&2; exit 1; }
}
seq() { awk -F '\t' -v a="$1" '$1 == a {print $3}' "$t/InstallExecuteSequence.txt"; }
cond() { awk -F '\t' -v a="$1" '$1 == a {print $2}' "$t/InstallExecuteSequence.txt"; }
# in_order A B C...: each action is sequenced, after the one before it.
in_order() {
	local prev="" a n
	for a in "$@"; do
		n=$(seq "$a")
		[ -n "$n" ] || { echo "$a is not in the InstallExecuteSequence:" >&2; cat "$t/InstallExecuteSequence.txt" >&2; exit 1; }
		[ -z "$prev" ] || [ "$n" -gt "$prev" ] || { echo "$a ($n) is not after the action before it ($prev): $*" >&2; cat "$t/InstallExecuteSequence.txt" >&2; exit 1; }
		prev=$n
	done
}
installed="Installed OR WIX_UPGRADE_DETECTED OR WIX_SAME_VERSION_UPGRADE_DETECTED"
# want_launch CONDITION: a launch condition, after AppSearch (which sets
# what it reads).
want_launch() {
	awk -F '\t' -v c="$1" '$1 == c {f = 1} END {exit !f}' "$t/LaunchCondition.txt" ||
		{ echo "the MSI has no launch condition '$1':" >&2; cat "$t/LaunchCondition.txt" >&2; exit 1; }
	in_order AppSearch LaunchConditions
}

# After an interactive install, upgrade or repair the tray starts and
# opens the first-run page while setup is not finished (bwf-tray
# --open-setup): an EXE from the installed bwf-tray.exe, asynchronous
# without waiting (18 + 192 = 210), in the InstallUISequence right
# after ExecuteAction, so that a silent install (/qn, /qb), which skips
# that sequence, starts nothing; never in the InstallExecuteSequence.
if [ "$KIND" = user ]; then
	want_ca BwfStartTray 210 bwf_tray.exe '--start-bwfd --open-setup'
else
	want_ca BwfStartTray 210 bwf_tray.exe '--socket "[CommonAppDataFolder]bwf\bwfd.sock" --open-setup'
fi
awk -F '\t' '$1 == "BwfStartTray" && $2 == "NOT REMOVE~=\"ALL\"" {s = $3} $1 == "ExecuteAction" {e = $3} END {exit !(s != "" && e != "" && s + 0 > e + 0)}' "$t/InstallUISequence.txt" ||
	{ echo "BwfStartTray is not in the InstallUISequence after ExecuteAction, for NOT REMOVE~=\"ALL\":" >&2; cat "$t/InstallUISequence.txt" >&2; exit 1; }
[ -z "$(seq BwfStartTray)" ] || { echo "BwfStartTray is in the InstallExecuteSequence: a silent install would start the tray" >&2; exit 1; }

if [ "$KIND" = user ]; then
	# Stopping bwf before an upgrade or a removal
	# (packaging/windows/bwf-user.wxs): the custom actions are what the
	# source asks for (type 51: set a property; 50 + 64 = 114: run the
	# EXE the property names, exit status ignored), and the five run
	# after CostFinalize, in their order, before InstallValidate and
	# RemoveExistingProducts, only when something is installed.
	want_ca BwfSetTaskkill 51 BWF_TASKKILL '[System64Folder]taskkill.exe'
	want_ca BwfSetInstalledTray 51 BWF_INSTALLED_TRAY '[INSTALLDIR]bwf-tray.exe'
	want_ca BwfEndTrays 114 BWF_TASKKILL '/F /IM bwf-tray.exe'
	want_ca BwfStopBwfd 114 BWF_INSTALLED_TRAY '--stop-bwfd --data "[LocalAppDataFolder]bwf"'
	want_ca BwfEndBwfd 114 BWF_TASKKILL '/F /T /IM bwfd.exe'
	in_order CostFinalize BwfSetTaskkill BwfSetInstalledTray BwfEndTrays BwfStopBwfd BwfEndBwfd InstallValidate RemoveExistingProducts
	for a in BwfSetTaskkill BwfSetInstalledTray BwfEndTrays BwfStopBwfd BwfEndBwfd; do
		[ "$(cond "$a")" = "$installed" ] || { echo "$a has the condition '$(cond "$a")'" >&2; exit 1; }
	done
	# Not next to a system install (contracts §35.1): the system MSI's
	# HKLM marker, searched in the 64-bit registry (type 2 raw + 16).
	want_launch 'Installed OR NOT BWF_SYSTEM_INSTALL'
	awk -F '\t' '$1 == "BwfSystemInstall" && $2 == 2 && $3 == "Software\\Backup With Friends\\bwf" && $4 == "system" && $5 == 18 {f = 1} END {exit !f}' "$t/RegLocator.txt" ||
		{ echo "the system install's marker is not searched for:" >&2; cat "$t/RegLocator.txt" >&2; exit 1; }
	echo "stop actions:"
	grep '^Bwf' "$t/CustomAction.txt"
	awk -F '\t' '$1 ~ /^Bwf/ || $1 == "CostFinalize" || $1 == "InstallValidate" || $1 == "RemoveExistingProducts" {print $3 "\t" $1}' "$t/InstallExecuteSequence.txt" | sort -n
	exit 0
fi

# The system MSI (packaging/windows/bwf-system.wxs).
# The service (contracts §35.2.1): own process (16), automatic (2),
# error control normal (1), LocalSystem, the flag service; and its
# control: start on install (1), stop on install (2) and uninstall (32),
# delete on uninstall (128) = 163, waiting.
table ServiceInstall
table ServiceControl
awk -F '\t' '$2 == "bwfd" && $3 == "bwf (Backup With Friends)" && $4 == 16 && $5 == 2 && $6 == 1 && $9 == "LocalSystem" && $11 == "--service" && $12 == "Bwfd" && $13 == "Keeps encrypted backups with your friends'"'"' computers." {f = 1} END {exit !f}' "$t/ServiceInstall.txt" ||
	{ echo "the MSI's ServiceInstall table is not the service of contracts §35.2.1:" >&2; cat "$t/ServiceInstall.txt" >&2; exit 1; }
awk -F '\t' '$2 == "bwfd" && $3 == 163 && $5 == 1 && $6 == "Bwfd" {f = 1} END {exit !f}' "$t/ServiceControl.txt" ||
	{ echo "the MSI's ServiceControl table is not start, stop both, remove on uninstall, wait:" >&2; cat "$t/ServiceControl.txt" >&2; exit 1; }
# The firewall (contracts §35.6): deferred, no impersonation, the
# installed bwfd.exe, exit status ignored (18 + 64 + 1024 + 2048 =
# 3154), add after InstallFiles and before the service starts, remove
# after the service stopped and before RemoveFiles (wixl misplaces
# Before="RemoveFiles": the source gives Sequence numbers).
want_ca BwfFirewallAdd 3154 bwfd.exe 'firewall add'
want_ca BwfFirewallRemove 3154 bwfd.exe 'firewall remove'
in_order InstallInitialize StopServices DeleteServices BwfFirewallRemove RemoveFiles InstallFiles BwfFirewallAdd InstallServices StartServices InstallFinalize
[ "$(cond BwfFirewallAdd)" = 'NOT REMOVE~="ALL"' ] || { echo "BwfFirewallAdd has the condition '$(cond BwfFirewallAdd)'" >&2; exit 1; }
[ "$(cond BwfFirewallRemove)" = 'REMOVE~="ALL"' ] || { echo "BwfFirewallRemove has the condition '$(cond BwfFirewallRemove)'" >&2; exit 1; }
# The trays of every account end before an upgrade or a removal.
want_ca BwfSetTaskkill 51 BWF_TASKKILL '[System64Folder]taskkill.exe'
want_ca BwfEndTrays 114 BWF_TASKKILL '/F /IM bwf-tray.exe'
in_order CostFinalize BwfSetTaskkill BwfEndTrays InstallValidate RemoveExistingProducts
for a in BwfSetTaskkill BwfEndTrays; do
	[ "$(cond "$a")" = "$installed" ] || { echo "$a has the condition '$(cond "$a")'" >&2; exit 1; }
done
# Per-machine; the tray at login for every account with the system
# socket and without start-bwfd (contracts §35.9).
[ "$(awk -F '\t' '$1 == "ALLUSERS" {print $2}' "$t/Property.txt")" = 1 ] || { echo "ALLUSERS is not 1" >&2; exit 1; }
awk -F '\t' '$2 == 2 && $3 == "Software\\Microsoft\\Windows\\CurrentVersion\\Run" && $4 == "bwf-tray" && $5 == "\"[INSTALLDIR]bwf-tray.exe\" --socket \"[CommonAppDataFolder]bwf\\bwfd.sock\"" {f = 1} END {exit !f}' "$t/Registry.txt" ||
	{ echo "the MSI does not start the tray at login for every account:" >&2; cat "$t/Registry.txt" >&2; exit 1; }
# Not next to a user install (contracts §35.1): the user MSI's HKCU
# marker, in the 64-bit registry.
want_launch 'Installed OR NOT (BWF_USER_INSTALL OR BWF_USER_PRODUCT)'
awk -F '\t' '$1 == "BwfUserInstall" && $2 == 1 && $3 == "Software\\Backup With Friends\\bwf" && $4 == "programs" && $5 == 18 {f = 1} END {exit !f}' "$t/RegLocator.txt" ||
	{ echo "the user install's marker is not searched for:" >&2; cat "$t/RegLocator.txt" >&2; exit 1; }
echo "service:"
cat "$t/ServiceInstall.txt" "$t/ServiceControl.txt"
echo "custom actions:"
grep '^Bwf' "$t/CustomAction.txt"
awk -F '\t' '$1 ~ /^Bwf/ || $1 ~ /Services$/ || $1 ~ /Files$/ {print $3 "\t" $1}' "$t/InstallExecuteSequence.txt" | sort -n
