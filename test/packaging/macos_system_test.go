package packaging

import (
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/launchd"
	"github.com/backupwithfriends/bwf/internal/tray"
)

// TestMacOSSystemPackage: the system package's files agree with the code
// (contracts §35.1, §35.2.2, §35.9): the LaunchDaemon template is
// launchd.DaemonPlist for root, byte for byte (bwf service account writes
// the same file); the tray's LaunchAgent starts it on the system socket
// without --start-bwfd; the scripts name the same places; and the two
// packages refuse each other.
func TestMacOSSystemPackage(t *testing.T) {
	if got := read(t, "packaging/macos/com.backupwithfriends.bwfd.plist"); got != launchd.DaemonPlist("root") {
		t.Errorf("the LaunchDaemon template differs from launchd.DaemonPlist(\"root\"):\n%s\nwant:\n%s", got, launchd.DaemonPlist("root"))
	}
	want, err := tray.LaunchAgentPlist("/Applications/bwf.app/Contents/MacOS/bwf-tray", []string{"--socket", launchd.RunDir + "/bwfd.sock"})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, "packaging/macos/com.backupwithfriends.bwf-tray.system.plist"); got != want {
		t.Errorf("the system tray's LaunchAgent:\n%s\nwant:\n%s", got, want)
	}
	if tray.SystemDaemonLabel != launchd.Label || tray.SystemDaemonLog != launchd.LogPath {
		t.Error("internal/tray and internal/launchd name another daemon or log")
	}

	post := read(t, "packaging/macos/system-postinstall")
	for _, s := range []string{"LABEL=" + launchd.Label, "PLIST=/Library/LaunchDaemons/$LABEL.plist", "BWFD=" + launchd.Bwfd, "LOGS=" + launchd.LogDir,
		`DATA="/Library/Application Support/bwf"`, `TEMPLATE="$(dirname "$0")/$LABEL.plist"`, "Print :UserName",
		"launchctl bootstrap system", `"$FW" --add "$BWFD"`, `"$FW" --unblockapp "$BWFD"`, "TRAY_PLIST=/Library/LaunchAgents/$TRAY_LABEL.plist"} {
		if !strings.Contains(post, s) {
			t.Errorf("system-postinstall lacks %q", s)
		}
	}
	pre := read(t, "packaging/macos/system-preinstall")
	for _, s := range []string{"pkgutil --pkg-info com.backupwithfriends.bwf ", "Library/LaunchAgents/$TRAY_LABEL.plist", `launchctl bootout "system/$LABEL"`} {
		if !strings.Contains(pre, s) {
			t.Errorf("system-preinstall lacks %q", s)
		}
	}
	userPre := read(t, "packaging/macos/preinstall")
	for _, s := range []string{launchd.PlistPath, "pkgutil --pkg-info com.backupwithfriends.bwf.system", "exit 1"} {
		if !strings.Contains(userPre, s) {
			t.Errorf("preinstall lacks %q", s)
		}
	}
	un := read(t, "packaging/macos/uninstall-system.sh")
	for _, s := range []string{"HELPER=" + launchd.HelperDir, "LABEL=" + launchd.Label, "RUNDIR_LABEL=" + launchd.RunDirLabel,
		`"$FW" --remove "$HELPER/bwfd"`, "pkgutil --forget com.backupwithfriends.bwf.system", "rm -rf /Applications/bwf.app"} {
		if !strings.Contains(un, s) {
			t.Errorf("uninstall-system.sh lacks %q", s)
		}
	}
	if strings.Contains(un, `rm -rf "/Library/Application Support`) {
		t.Error("uninstall-system.sh removes the data")
	}
	build := read(t, "packaging/macos/build-pkg.sh")
	for _, s := range []string{"pkg user com.backupwithfriends.bwf bwf", `pkg system com.backupwithfriends.bwf.system "bwf (all users)"`,
		"plutil -remove LSEnvironment", `packaging/macos/system-preinstall "$SCRIPTS/preinstall"`,
		`packaging/macos/uninstall-system.sh "$HELPER/uninstall.sh"`, `"$OUT/bwf-$VERSION-macos-$1.pkg"`} {
		if !strings.Contains(build, s) {
			t.Errorf("build-pkg.sh lacks %q", s)
		}
	}
}
