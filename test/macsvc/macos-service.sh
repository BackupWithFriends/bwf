#!/bin/bash
# test/macsvc/macos-service.sh: the CI job macos-service (contracts
# §35.10). On a GitHub macos-latest runner (an administrator with sudo
# without a password), it installs the system package, checks the bwfd
# LaunchDaemon, bwf as the runner's administrator and as a new standard
# account, the firewall entry, bwf service account, a stop and a start
# as the tray does them, that the user package refuses to install next to
# it, and the uninstall script. Not for a person's Mac: it makes a local
# account and installs and removes bwf for all users.
#
#   bash test/macsvc/macos-service.sh SYSTEM_PKG USER_PKG LOGS
#
# Each command's output, launchctl print at each state, the installer's
# log and bwfd's log go to LOGS. Exit status 1 when a check failed (all
# checks run; the first ones that cannot go on stop it).
#
# The outputs are written by the runner's account, not by sudo:
# shellcheck disable=SC2024
set -u

[ "$#" -eq 3 ] || { echo "usage: macos-service.sh SYSTEM_PKG USER_PKG LOGS" >&2; exit 2; }
SYSPKG=$1
USERPKG=$2
LOGS=$3
mkdir -p "$LOGS"

LABEL=com.backupwithfriends.bwfd
PLIST=/Library/LaunchDaemons/$LABEL.plist
RUNDIR_PLIST=/Library/LaunchDaemons/com.backupwithfriends.bwfd-rundir.plist
HELPER=/Library/PrivilegedHelperTools/com.backupwithfriends.bwf
BWF=/usr/local/bin/bwf
DATA="/Library/Application Support/bwf"
FW=/usr/libexec/ApplicationFirewall/socketfilterfw
USER_NAME=bwfci

failed=()
fail() { echo "FAIL: $*"; failed+=("$*"); }
pass() { echo "ok: $*"; }
finish() {
	sudo cp /var/log/install.log "$LOGS/install.log" 2>/dev/null
	sudo cp /Library/Logs/bwf/bwfd.log "$LOGS/bwfd.log" 2>/dev/null
	sudo chmod a+r "$LOGS"/* 2>/dev/null
	sudo sysadminctl -deleteUser "$USER_NAME" >/dev/null 2>&1
	if [ "${#failed[@]}" -gt 0 ]; then
		echo "${#failed[@]} check(s) failed:"
		printf '  %s\n' "${failed[@]}"
		exit 1
	fi
	echo "all checks passed"
	exit 0
}

# state: the daemon's state line of launchctl print ("" when not loaded);
# the whole output goes to LOGS/print-NAME.txt.
state() {
	sudo launchctl print "system/$LABEL" >"$LOGS/print-$1.txt" 2>&1 || { echo ""; return; }
	sed -n 's/^	state = //p' "$LOGS/print-$1.txt" | head -n 1
}
# wait_state NAME WANT SECONDS: until the state is WANT.
wait_state() {
	local i s
	for ((i = 0; i < $3 * 2; i++)); do
		s=$(state "$1")
		[ "$s" = "$2" ] && return 0
		sleep 0.5
	done
	echo "state: \"$s\", want \"$2\""
	return 1
}
# status_ok NAME [sudo -u USER]: bwf status answers within 30 s.
status_ok() {
	local name=$1 i
	shift
	for ((i = 0; i < 30; i++)); do
		if (cd /tmp && "$@" "$BWF" status) >"$LOGS/status-$name.txt" 2>&1; then
			return 0
		fi
		sleep 1
	done
	cat "$LOGS/status-$name.txt"
	return 1
}
# mode_owner PATH: "MODE OWNER:GROUP".
mode_owner() { stat -f '%Lp %Su:%Sg' "$1"; }

# 1. Install.
if sudo installer -pkg "$SYSPKG" -target / -verboseR >"$LOGS/installer-system.txt" 2>&1; then
	pass "installed"
else
	cat "$LOGS/installer-system.txt"
	fail "installer -pkg (system) failed"
	finish
fi

# 2. The files: the daemon's programs root's, out of /Applications.
for p in "$HELPER" "$HELPER/bwfd" "$HELPER/restic" "$HELPER/uninstall.sh"; do
	got=$(mode_owner "$p")
	[ "$got" = "755 root:wheel" ] || fail "$p is $got, want 755 root:wheel"
done
got=$(mode_owner "$PLIST")
[ "$got" = "644 root:wheel" ] || fail "$PLIST is $got"
plutil -lint "$PLIST" || fail "$PLIST does not parse"
[ -e /Applications/bwf.app/Contents/MacOS/bwf-tray ] || fail "no bwf-tray in the app"
[ -e /Applications/bwf.app/Contents/MacOS/bwfd ] && fail "the system app holds a bwfd"
plutil -extract LSEnvironment raw /Applications/bwf.app/Contents/Info.plist >/dev/null 2>&1 && fail "the system app's Info.plist has LSEnvironment"
[ -e /Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist ] || fail "no tray LaunchAgent in /Library/LaunchAgents"
got=$(mode_owner /Library/Logs/bwf)
[ "$got" = "750 root:admin" ] || fail "/Library/Logs/bwf is $got"
pass "files"

# 3. The daemon runs, as root, with --service.
if wait_state running running 30; then pass "bwfd running"; else fail "bwfd is not running"; fi
pid=$(sed -n 's/^	pid = //p' "$LOGS/print-running.txt")
ps -o user=,command= -p "$pid" | tee "$LOGS/ps-root.txt"
read -r who cmd <"$LOGS/ps-root.txt"
[ "$who" = root ] || fail "bwfd runs as $who"
[ "$cmd" = "$HELPER/bwfd --service" ] || fail "bwfd's command line: $cmd"
pgrep -fl bwf-tray >"$LOGS/trays.txt" || true

# 4. bwf status as the runner (an administrator).
if status_ok admin; then pass "bwf status (administrator)"; else fail "bwf status as the administrator"; fi

# 5. A standard account: the status, and admin_only for a change.
pw="Bw1!$(openssl rand -hex 8)"
sudo sysadminctl -deleteUser "$USER_NAME" >/dev/null 2>&1
sudo sysadminctl -addUser "$USER_NAME" -password "$pw" >"$LOGS/sysadminctl.txt" 2>&1
if ! id "$USER_NAME" >/dev/null 2>&1; then
	cat "$LOGS/sysadminctl.txt"
	fail "cannot make the account $USER_NAME"
else
	dsmemberutil checkmembership -U "$USER_NAME" -G admin | tee "$LOGS/standard-admin.txt"
	if status_ok standard sudo -H -u "$USER_NAME" && grep -q 'This server:' "$LOGS/status-standard.txt"; then
		pass "bwf status (standard account)"
	else
		fail "bwf status as a standard account"
	fi
	(cd /tmp && sudo -H -u "$USER_NAME" "$BWF" invite --quota 1G) >"$LOGS/invite-standard.txt" 2>&1
	code=$?
	cat "$LOGS/invite-standard.txt"
	if [ $code -eq 1 ] && grep -q 'Only an administrator of this computer can do this' "$LOGS/invite-standard.txt"; then
		pass "admin_only for a change (standard account)"
	else
		fail "bwf invite as a standard account: exit $code"
	fi
	# What the tray of such an account reads (informational).
	(cd /tmp && sudo -H -u "$USER_NAME" launchctl print "system/$LABEL") >"$LOGS/print-as-standard.txt" 2>&1
	echo "launchctl print as a standard account: exit $?"
fi

# 6. The firewall entry, where the application firewall answers.
if [ -x "$FW" ] && sudo "$FW" --getglobalstate >"$LOGS/firewall-state.txt" 2>&1; then
	sudo "$FW" --listapps >"$LOGS/firewall-apps.txt" 2>&1
	if grep -q "$HELPER/bwfd" "$LOGS/firewall-apps.txt"; then pass "firewall entry"; else fail "no firewall entry for bwfd"; fi
else
	echo "the application firewall does not answer here: entry not checked"
fi

# 7. bwf service account: another account, a boot without /var/run/bwf,
#    and back to root (contracts §35.3).
if id "$USER_NAME" >/dev/null 2>&1; then
	got=$(sudo "$BWF" service account)
	[ "$got" = root ] || fail "bwf service account printed $got"
	if sudo "$BWF" service account "$USER_NAME" >"$LOGS/account-set.txt" 2>&1 && wait_state account running 30; then
		pid=$(sed -n 's/^	pid = //p' "$LOGS/print-account.txt")
		who=$(ps -o user= -p "$pid")
		if [ "$who" = "$USER_NAME" ]; then pass "bwfd runs as $USER_NAME"; else fail "bwfd runs as $who after service account"; fi
		status_ok account || fail "bwf status with bwfd as $USER_NAME"
		[ "$(sudo "$BWF" service account)" = "$USER_NAME" ] || fail "bwf service account does not print $USER_NAME"
		# As at boot: /var/run/bwf is gone, the run directory's daemon
		# makes it (bwfd may start first and be started again by launchd).
		sudo launchctl bootout "system/$LABEL"
		sudo rm -rf /var/run/bwf
		sudo launchctl bootout system/com.backupwithfriends.bwfd-rundir 2>/dev/null
		sudo launchctl bootstrap system "$RUNDIR_PLIST"
		sudo launchctl bootstrap system "$PLIST"
		if wait_state boot running 60 && status_ok boot; then
			pass "bwfd as $USER_NAME after /var/run/bwf was cleared"
		else
			fail "bwfd as $USER_NAME does not come back without /var/run/bwf"
		fi
		ls -la /var/run/bwf "$DATA" /Library/Logs/bwf >"$LOGS/account-files.txt" 2>&1
		# An upgrade (the same package again) keeps the account.
		if sudo installer -pkg "$SYSPKG" -target / >"$LOGS/installer-upgrade.txt" 2>&1 && wait_state upgrade running 60; then
			pid=$(sed -n 's/^	pid = //p' "$LOGS/print-upgrade.txt")
			who=$(ps -o user= -p "$pid")
			got=$(mode_owner "$PLIST")
			if [ "$who" = "$USER_NAME" ] && [ "$(sudo "$BWF" service account)" = "$USER_NAME" ] && [ "$got" = "644 root:wheel" ] && plutil -lint "$PLIST" >/dev/null; then
				pass "an upgrade keeps the account $USER_NAME"
			else
				fail "after an upgrade: bwfd runs as $who, the plist is $got"
			fi
			status_ok upgrade || fail "bwf status after an upgrade"
		else
			cat "$LOGS/installer-upgrade.txt"
			fail "the upgrade with bwfd as $USER_NAME"
		fi
	else
		cat "$LOGS/account-set.txt"
		fail "bwf service account $USER_NAME"
	fi
	sudo "$BWF" service account root >"$LOGS/account-root.txt" 2>&1 || fail "bwf service account root"
	if wait_state root running 30; then
		pid=$(sed -n 's/^	pid = //p' "$LOGS/print-root.txt")
		[ "$(ps -o user= -p "$pid")" = root ] || fail "bwfd does not run as root again"
	else
		fail "bwfd not running after service account root"
	fi
	[ -e "$RUNDIR_PLIST" ] && fail "the run directory's daemon is still there with root"
fi

# 8. Stop and start as the tray does (launchctl kill 15, kickstart): a
#    clean stop is exit 0 and is not restarted.
sudo launchctl kill 15 "system/$LABEL"
if wait_state stopped "not running" 30; then
	pass "stopped by SIGTERM"
	grep -q '^	last exit code = 0$' "$LOGS/print-stopped.txt" || fail "exit code after SIGTERM: $(grep 'last exit code' "$LOGS/print-stopped.txt")"
	sleep 12 # past ThrottleInterval: KeepAlive must not restart it
	s=$(state stopped-later)
	[ "$s" = "not running" ] || fail "bwfd was started again after a clean stop: $s"
else
	fail "bwfd did not stop within 30 s of SIGTERM"
fi
sudo launchctl kickstart "system/$LABEL"
if wait_state started running 30 && status_ok started; then pass "started again"; else fail "kickstart"; fi

# launchd's log, rotated by bwfd at a start once it has 10 MiB.
sudo launchctl kill 15 "system/$LABEL"
wait_state rotate-stop "not running" 30 || fail "bwfd did not stop for the rotation"
sudo sh -c "head -c 10485760 /dev/zero >>/Library/Logs/bwf/bwfd.log"
sudo launchctl kickstart "system/$LABEL"
if wait_state rotate running 30 && status_ok rotate; then
	big=$(sudo stat -f %z /Library/Logs/bwf/bwfd.log.1 2>/dev/null || echo 0)
	small=$(sudo stat -f %z /Library/Logs/bwf/bwfd.log)
	if [ "$big" -ge 10485760 ] && [ "$small" -lt 1048576 ] && sudo grep -q 'bwfd started' /Library/Logs/bwf/bwfd.log; then
		pass "the log rotated at the start ($small bytes, .1 $big)"
	else
		fail "the log did not rotate: bwfd.log $small bytes, bwfd.log.1 $big"
	fi
	sudo ls -l /Library/Logs/bwf >"$LOGS/rotate-files.txt" 2>&1
else
	fail "bwfd did not start again for the rotation"
fi
# What launchd's own default exit timeout is (informational: the plist sets 30).
sudo launchctl print system/com.apple.cfprefsd.xpc.daemon 2>/dev/null | grep 'exit timeout' | head -n 1 | tee "$LOGS/launchd-default-exit-timeout.txt"

# 9. The user package refuses to install next to the system install.
if sudo installer -pkg "$USERPKG" -target / >"$LOGS/installer-user.txt" 2>&1; then
	fail "the user package installed next to the system install"
elif sudo grep -q 'bwf is already installed for all users' /var/log/install.log; then
	pass "the user package refused"
else
	fail "the user package failed, but not with the refusal"
fi
[ -e /Applications/bwf.app/Contents/MacOS/bwfd ] && fail "the user package changed the app"

# 10. launchctl bootout stops it.
sudo launchctl bootout "system/$LABEL"
s=$(state bootout)
if [ -z "$s" ]; then pass "bootout"; else fail "after bootout: $s"; fi
sudo launchctl bootstrap system "$PLIST" || fail "bootstrap again"
wait_state again running 30 || fail "not running after bootstrap"

# bwfd's log, before the uninstall (it stays).
sudo cp /Library/Logs/bwf/bwfd.log "$LOGS/bwfd.log"

# 11. Uninstall: the daemon, its files and the firewall entry go, the
#     data stays.
if sudo sh "$HELPER/uninstall.sh" >"$LOGS/uninstall.txt" 2>&1; then pass "uninstall script"; else cat "$LOGS/uninstall.txt"; fail "uninstall script failed"; fi
s=$(state uninstalled)
[ -z "$s" ] || fail "the daemon is still loaded: $s"
for p in "$PLIST" "$RUNDIR_PLIST" "$HELPER" /Applications/bwf.app "$BWF" /Library/LaunchAgents/com.backupwithfriends.bwf-tray.plist; do
	[ -e "$p" ] || [ -L "$p" ] && fail "$p is still there"
done
pkgutil --pkg-info com.backupwithfriends.bwf.system >/dev/null 2>&1 && fail "the package receipt is still there"
if sudo test -f "$DATA/state.json"; then pass "$DATA kept"; else fail "$DATA/state.json is gone"; fi
if [ -s "$LOGS/firewall-apps.txt" ]; then
	sudo "$FW" --listapps >"$LOGS/firewall-apps-after.txt" 2>&1
	grep -q "$HELPER/bwfd" "$LOGS/firewall-apps-after.txt" && fail "the firewall entry is still there"
fi
pgrep -fl bwf-tray && fail "a tray still runs"

# 12. The other direction: a user install, then the system package
#     refused, then the user install's uninstaller.
if sudo installer -pkg "$USERPKG" -target / >"$LOGS/installer-user-alone.txt" 2>&1; then
	pass "the user package installed"
	if sudo installer -pkg "$SYSPKG" -target / >"$LOGS/installer-system-refused.txt" 2>&1; then
		fail "the system package installed next to a user install"
	elif sudo grep -q 'bwf is already installed for a user' /var/log/install.log; then
		pass "the system package refused"
	else
		fail "the system package failed, but not with the refusal"
	fi
	[ -e "$PLIST" ] && fail "the refused system package left its LaunchDaemon"
	[ -e /Applications/bwf.app/Contents/MacOS/bwfd ] || fail "the user install's app lost bwfd"
	if sudo sh /Applications/bwf.app/Contents/Resources/uninstall.sh >"$LOGS/uninstall-user.txt" 2>&1; then
		pass "the user install's uninstaller"
	else
		cat "$LOGS/uninstall-user.txt"
		fail "the user install's uninstaller failed"
	fi
	[ -e /Applications/bwf.app ] && fail "the user install's app is still there"
	pkgutil --pkg-info com.backupwithfriends.bwf >/dev/null 2>&1 && fail "the user package's receipt is still there"
else
	cat "$LOGS/installer-user-alone.txt"
	fail "the user package did not install alone"
fi

finish
