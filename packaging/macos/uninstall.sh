#!/bin/sh
# uninstall.sh: removes bwf from this Mac (contracts §27.11.1). Run with
# sudo from a Terminal of the user who used bwf:
#
#	sudo sh uninstall.sh
#
# It stops and removes that user's tray agent, stops that user's bwfd
# from the app, removes /Applications/bwf.app and the /usr/local/bin
# links, and makes the installer forget the package. It keeps the data
# (~/Library/Application Support/bwf: the link to the server, the keys, the local
# backups). The same script is in the app:
# /Applications/bwf.app/Contents/Resources/uninstall.sh.
set -eu

[ "$(id -u)" -eq 0 ] || { echo "run it with sudo: sudo sh $0" >&2; exit 1; }

LABEL=com.backupwithfriends.bwf-tray
BWFD=/Applications/bwf.app/Contents/MacOS/bwfd
TRAY=/Applications/bwf.app/Contents/MacOS/bwf-tray
user=${SUDO_USER:-}
if [ -n "$user" ] && [ "$user" != root ]; then
	uid=$(id -u "$user")
	home=$(dscacheutil -q user -a name "$user" | sed -n 's/^dir: //p')
	launchctl bootout "gui/$uid/$LABEL" 2>/dev/null || true
	rm -f "$home/Library/LaunchAgents/$LABEL.plist"
	# The bwfd the tray started runs in a session of its own: stop it
	# as the tray's "Stop bwf" does (bwf-tray --stop-bwfd, as the user:
	# asked over its socket, ended after 30 seconds). Whatever is left
	# (an older bwfd): SIGTERM, up to 60 seconds, then SIGKILL.
	sudo -H -u "$user" "$TRAY" --stop-bwfd >/dev/null 2>&1 || true
	if pkill -TERM -U "$uid" -f "^$BWFD( |\$)" 2>/dev/null; then
		i=0
		while pgrep -U "$uid" -f "^$BWFD( |\$)" >/dev/null 2>&1 && [ $i -lt 60 ]; do
			sleep 1
			i=$((i + 1))
		done
		pkill -KILL -U "$uid" -f "^$BWFD( |\$)" 2>/dev/null || true
	fi
fi

for link in /usr/local/bin/bwf /usr/local/bin/bwfd; do
	# Only our links into the app, never a file someone else put there.
	case "$(readlink "$link" 2>/dev/null || true)" in
	/Applications/bwf.app/*) rm -f "$link" ;;
	esac
done
rm -rf /Applications/bwf.app
pkgutil --forget com.backupwithfriends.bwf 2>/dev/null || true
echo "bwf removed. Your data stays in ~/Library/Application Support/bwf; delete that folder to remove it too."
