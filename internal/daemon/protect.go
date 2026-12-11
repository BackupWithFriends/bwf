package daemon

import (
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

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

// daclIssue says what is wrong with a data directory's DACL in SDDL (as
// GetNamedSecurityInfo writes it) for a service running as serviceSID:
// it must be protected (no entries inherited from ProgramData) and allow
// only SYSTEM, Administrators and the service account. "" when right.
func daclIssue(sddl, serviceSID string) string {
	i := strings.Index(sddl, "D:")
	if i < 0 {
		return "it has no access list"
	}
	d := sddl[i+2:]
	flags := d
	if j := strings.IndexByte(d, '('); j >= 0 {
		flags = d[:j]
	}
	if !strings.Contains(flags, "P") {
		return "it inherits the permissions of the folder it is in"
	}
	allowed := map[string]bool{"SY": true, "BA": true, localapi.SIDLocalSystem: true, localapi.SIDAdministrators: true,
		strings.ToUpper(serviceSID): true}
	for _, ace := range strings.Split(d[len(flags):], ")") {
		f := strings.Split(strings.TrimPrefix(ace, "("), ";")
		if len(f) < 6 || f[0] != "A" {
			continue
		}
		if sid := strings.ToUpper(f[5]); !allowed[sid] {
			return "it also lets " + f[5] + " in"
		}
	}
	return ""
}
