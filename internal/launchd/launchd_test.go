package launchd

import (
	"strings"
	"testing"
)

// TestDaemonPlist: the LaunchDaemon of contracts §35.2.2, with UserName
// only for an account other than root.
func TestDaemonPlist(t *testing.T) {
	root := DaemonPlist("root")
	if root != DaemonPlist("") {
		t.Error(`"" and "root" differ`)
	}
	for _, want := range []string{"<string>com.backupwithfriends.bwfd</string>",
		"<string>/Library/PrivilegedHelperTools/com.backupwithfriends.bwf/bwfd</string>\n\t\t<string>--service</string>\n\t</array>",
		"<key>RunAtLoad</key>\n\t<true/>", "<key>SuccessfulExit</key>\n\t\t<false/>", "<key>ThrottleInterval</key>\n\t<integer>10</integer>",
		"<key>ExitTimeOut</key>\n\t<integer>30</integer>", "<string>Standard</string>",
		"<key>StandardErrorPath</key>\n\t<string>/Library/Logs/bwf/bwfd.log</string>"} {
		if !strings.Contains(root, want) {
			t.Errorf("plist lacks %q:\n%s", want, root)
		}
	}
	if strings.Contains(root, "UserName") {
		t.Error("root's plist has a UserName")
	}
	if got := Account(root); got != "root" {
		t.Errorf("Account = %q", got)
	}
	other := DaemonPlist("_bwf&x")
	if !strings.Contains(other, "<key>UserName</key>\n\t<string>_bwf&amp;x</string>\n\t<key>RunAtLoad</key>") {
		t.Errorf("UserName missing:\n%s", other)
	}
	if got := Account(other); got != "_bwf&x" {
		t.Errorf("Account = %q", got)
	}
}

// TestRunDirPlist: install -d with the account as one argument.
func TestRunDirPlist(t *testing.T) {
	p := RunDirPlist("bwfsvc")
	if !strings.Contains(p, "<string>/usr/bin/install</string>\n\t\t<string>-d</string>\n\t\t<string>-o</string>\n\t\t<string>bwfsvc</string>\n\t\t<string>-m</string>\n\t\t<string>0755</string>\n\t\t<string>/var/run/bwf</string>") {
		t.Errorf("run dir plist:\n%s", p)
	}
	if !strings.Contains(p, "<string>"+RunDirLabel+"</string>") {
		t.Error("no label")
	}
}

func TestValidAccount(t *testing.T) {
	for _, ok := range []string{"root", "_bwf", "jane.doe", "a-b", "x1"} {
		if !ValidAccount(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-x", ".x", "a b", "a/b", "a:b", "a\nb", strings.Repeat("a", 256)} {
		if ValidAccount(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
