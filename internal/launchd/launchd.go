// Package launchd holds the names and the property lists of bwfd's
// LaunchDaemon in a macOS system install (contracts §35.2.2, §35.3). It
// links the standard library only and builds on every system, so that
// `bwf service account` and the packaging tests can use it anywhere.
package launchd

import (
	"regexp"
	"strconv"
	"strings"
)

// The system install's names and places (contracts §35.1, §35.2.2).
const (
	// Label is the LaunchDaemon's label: launchctl names it
	// system/com.backupwithfriends.bwfd.
	Label = "com.backupwithfriends.bwfd"
	// PlistPath is the LaunchDaemon's property list.
	PlistPath = "/Library/LaunchDaemons/" + Label + ".plist"
	// HelperDir holds the bwfd and restic the daemon runs (root:wheel,
	// not under /Applications, which an administrator can change
	// without a password).
	HelperDir = "/Library/PrivilegedHelperTools/com.backupwithfriends.bwf"
	// Bwfd is the program the daemon runs.
	Bwfd = HelperDir + "/bwfd"
	// LogDir is bwfd's log directory (0750, owner the service account,
	// group admin).
	LogDir = "/Library/Logs/bwf"
	// LogPath is where launchd sends bwfd's output.
	LogPath = LogDir + "/bwfd.log"
	// RunDir is the socket's directory, cleared at every boot.
	RunDir = "/var/run/bwf"
	// RunDirLabel is the LaunchDaemon that makes RunDir for a service
	// account other than root at boot (bwfd cannot make it then:
	// /var/run belongs to root). Absent while the account is root.
	RunDirLabel = "com.backupwithfriends.bwfd-rundir"
	// RunDirPlistPath is its property list.
	RunDirPlistPath = "/Library/LaunchDaemons/" + RunDirLabel + ".plist"
	// ExitTimeOut is how long launchd waits after SIGTERM before it
	// kills bwfd: bwfd's shutdown is bounded below 30 s (§35.2.1).
	ExitTimeOut = 30
)

// AdminGID is the macOS admin group.
const AdminGID = 80

// validName is a macOS short account name: letters, digits, '_', '.'
// and '-', not beginning with '-' or '.'.
var validName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)

// ValidAccount reports whether name can be a service account's name.
func ValidAccount(name string) bool { return validName.MatchString(name) }

// xmlEscape escapes text for a plist <string>.
var xmlEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

const header = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`

// DaemonPlist is bwfd's LaunchDaemon (contracts §35.2.2) running as
// account: no UserName for "root" or "" (launchd runs it as root).
// KeepAlive restarts bwfd after a failure, not after a clean stop
// (exit 0).
func DaemonPlist(account string) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(`	<key>Label</key>
	<string>` + Label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + Bwfd + `</string>
		<string>--service</string>
	</array>
`)
	if account != "" && account != "root" {
		b.WriteString("\t<key>UserName</key>\n\t<string>" + xmlEscape.Replace(account) + "</string>\n")
	}
	b.WriteString(`	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>ExitTimeOut</key>
	<integer>` + strconv.Itoa(ExitTimeOut) + `</integer>
	<key>ProcessType</key>
	<string>Standard</string>
	<key>StandardOutPath</key>
	<string>` + LogPath + `</string>
	<key>StandardErrorPath</key>
	<string>` + LogPath + `</string>
</dict>
</plist>
`)
	return b.String()
}

// RunDirPlist is the LaunchDaemon that makes RunDir at boot, owned by
// account, mode 0755 (install -d also sets both on a directory that
// exists). No shell: the account is one argument.
func RunDirPlist(account string) string {
	return header + `	<key>Label</key>
	<string>` + RunDirLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/bin/install</string>
		<string>-d</string>
		<string>-o</string>
		<string>` + xmlEscape.Replace(account) + `</string>
		<string>-m</string>
		<string>0755</string>
		<string>` + RunDir + `</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>LaunchOnlyOnce</key>
	<true/>
</dict>
</plist>
`
}

// userName finds UserName's value in a property list.
var userName = regexp.MustCompile(`<key>UserName</key>\s*<string>([^<]*)</string>`)

// Account is the account a LaunchDaemon property list runs as: its
// UserName, "root" when it has none.
func Account(plist string) string {
	m := userName.FindStringSubmatch(plist)
	if m == nil || m[1] == "" {
		return "root"
	}
	r := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'")
	return r.Replace(m[1])
}
