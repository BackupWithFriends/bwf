package daemon

import "strings"

// The protection of a system install's data directory and socket
// (contracts §35.5). The Windows security descriptors are built here, on
// every system, and tested as strings; protect_windows.go applies them.

// ProtectDataDir makes a system install's data directory if it is
// missing and protects it, as New does with SystemInstall (contracts
// §35.5): a Windows service calls it before it opens its log inside
// (§35.2.1), so that the log never has the looser DACL of ProgramData.
// Linux: nothing.
func ProtectDataDir(dir string) error { return protectDataDir(dir) }

// dataDirSDDL is the data directory's DACL in SDDL: protected (no
// inheritance from ProgramData, which lets Users read and create),
// SYSTEM and Administrators full control, and the service account when
// it is neither; inherited by everything inside (OICI), the logs
// included.
func dataDirSDDL(serviceSID string) string {
	return "D:P" + aces("OICI", "FA", serviceSID)
}

// socketSDDL is the socket file's own DACL in SDDL: the same accounts,
// plus Authenticated Users with read and write of the socket file (FRFW,
// the access the spike verified to be enough to connect) and nothing on
// the directory, which they cannot list.
func socketSDDL(serviceSID string) string {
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
	if s := strings.ToUpper(strings.TrimSpace(serviceSID)); s != "" && s != sidLocalSystem && s != sidAdministrators && s != "SY" && s != "BA" {
		ace(s)
	}
	return b.String()
}
