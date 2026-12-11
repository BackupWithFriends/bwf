package daemon

import "github.com/backupwithfriends/bwf/internal/localapi"

// The protection of a system install's data directory and socket
// (contracts §35.5). The Windows security descriptors are built here, on
// every system, and tested as strings; protect_windows.go applies them.

// ProtectDataDir makes a system install's data directory if it is
// missing and protects it, as New does with SystemInstall (contracts
// §35.5): a Windows service calls it before it opens its log inside
// (§35.2.1), so that the log never has the looser DACL of ProgramData.
// Linux: nothing.
func ProtectDataDir(dir string) error { return protectDataDir(dir) }

// dataDirSDDL and socketSDDL are localapi's (bwf service account sets
// the directory's too, contracts §35.3).
func dataDirSDDL(serviceSID string) string { return localapi.DataDirSDDL(serviceSID) }
func socketSDDL(serviceSID string) string  { return localapi.SocketSDDL(serviceSID) }
