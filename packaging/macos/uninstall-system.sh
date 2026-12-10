#!/bin/sh
# uninstall-system.sh: removes the system install of bwf (the bwfd
# LaunchDaemon for all users, contracts §35.1) from this Mac. Installed
# as /Library/PrivilegedHelperTools/com.backupwithfriends.bwf/uninstall.sh
# (root's, so that no account can change what it runs). Run it with sudo:
#
#	sudo sh /Library/PrivilegedHelperTools/com.backupwithfriends.bwf/uninstall.sh
#
# It stops and removes bwfd's LaunchDaemon (and the one that makes its
# socket directory for a service account), bwfd's firewall entry, every
# account's tray and its LaunchAgent, the programs and the link, and
# makes the installer forget the package. It keeps the data (/Library/
# Application Support/bwf: the keys, the friends, the backups kept for
# them) and the logs (/Library/Logs/bwf).
set -eu

[ "$(id -u)" -eq 0 ] || { echo "run it with sudo: sudo sh $0" >&2; exit 1; }

LABEL=com.backupwithfriends.bwfd
RUNDIR_LABEL=com.backupwithfriends.bwfd-rundir
TRAY_LABEL=com.backupwithfriends.bwf-tray
HELPER=/Library/PrivilegedHelperTools/com.backupwithfriends.bwf
TRAY=/Applications/bwf.app/Contents/MacOS/bwf-tray

# bwfd: bootout waits for it to stop (SIGTERM; it finishes cleanly).
launchctl bootout "system/$LABEL" 2>/dev/null || true
launchctl bootout "system/$RUNDIR_LABEL" 2>/dev/null || true
rm -f "/Library/LaunchDaemons/$LABEL.plist" "/Library/LaunchDaemons/$RUNDIR_LABEL.plist"
FW=/usr/libexec/ApplicationFirewall/socketfilterfw
if [ -x "$FW" ]; then
	"$FW" --remove "$HELPER/bwfd" >/dev/null 2>&1 || true
fi

# The trays of every account that runs one, then their LaunchAgent.
for uid in $(ps -axo uid=,command= | awk -v t="$TRAY" '$2 == t {print $1}' | sort -u); do
	launchctl bootout "gui/$uid/$TRAY_LABEL" 2>/dev/null || true
done
pkill -f "^$TRAY( |\$)" 2>/dev/null || true
rm -f "/Library/LaunchAgents/$TRAY_LABEL.plist"

# Only our link into the app, never a file someone else put there.
case "$(readlink /usr/local/bin/bwf 2>/dev/null || true)" in
/Applications/bwf.app/*) rm -f /usr/local/bin/bwf ;;
esac
rm -rf /Applications/bwf.app /var/run/bwf
pkgutil --forget com.backupwithfriends.bwf.system >/dev/null 2>&1 || true
# Last: this script is in it (the shell has it open).
rm -rf "$HELPER"
echo "bwf removed. The data stays in /Library/Application Support/bwf and the logs in /Library/Logs/bwf; delete them to remove them too."
