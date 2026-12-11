package localapi

import "strings"

// The Windows security descriptors of a system install's data directory
// and socket (contracts §35.5), in SDDL: bwfd applies them at each start
// (internal/daemon/protect_windows.go), and bwf service account sets the
// directory's for the account it switches to (§35.3). Built on every
// system and tested as strings.

// The SIDs that always have full control.
const (
	SIDLocalSystem    = "S-1-5-18"
	SIDAdministrators = "S-1-5-32-544"
)

// DataDirSDDL is the data directory's DACL: protected (no inheritance
// from ProgramData, which lets Users read and create), SYSTEM and
// Administrators full control, and the service account when it is
// neither; inherited by everything inside (OICI), the logs included.
func DataDirSDDL(serviceSID string) string {
	return "D:P" + aces("OICI", "FA", serviceSID)
}

// SocketSDDL is the socket file's own DACL: the same accounts, plus
// Authenticated Users with read and write of the socket file (FRFW, the
// access the spike verified to be enough to connect) and nothing on the
// directory, which they cannot list.
func SocketSDDL(serviceSID string) string {
	return "D:P" + aces("", "FA", serviceSID) + "(A;;FRFW;;;AU)"
}

// aces are the allow entries for SYSTEM, Administrators and the service
// account (when it is not one of those two), with the given inheritance
// flags and rights.
func aces(flags, rights, serviceSID string) string {
	var b strings.Builder
	ace := func(sid string) { b.WriteString("(A;" + flags + ";" + rights + ";;;" + sid + ")") }
	ace("SY")
	ace("BA")
	if s := strings.ToUpper(strings.TrimSpace(serviceSID)); s != "" && s != SIDLocalSystem && s != SIDAdministrators && s != "SY" && s != "BA" {
		ace(s)
	}
	return b.String()
}
