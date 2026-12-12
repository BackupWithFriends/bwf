package daemon

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// tccDir is readable only by a process with Full Disk Access (macOS).
const tccDir = "/Library/Application Support/com.apple.TCC"

// doctorSystem are the checks bwfd adds on a system install (contracts
// §35.8): its data folder's protection, and on macOS Full Disk Access.
// bwf adds the service, the firewall and sleep.
func (d *Daemon) doctorSystem(sources []string) []localapi.DoctorCheck {
	goos := d.doctorGOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if !d.cfg.SystemInstall || (goos != "windows" && goos != "darwin") {
		return nil
	}
	prot := d.doctorProtection
	if prot == nil {
		prot = dataDirProtection
	}
	out := []localapi.DoctorCheck{protectionCheck(d.cfg.DataDir, prot)}
	if goos == "darwin" {
		fda := d.doctorFDA
		if fda == nil {
			fda = func() error { _, err := os.ReadDir(tccDir); return err }
		}
		out = append(out, fdaCheck(fda(), sources))
	}
	return out
}

func protectionCheck(dir string, prot func(string) (string, error)) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorProtection}
	issue, err := prot(dir)
	switch {
	case err != nil:
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not read the protection of the data folder: "+err.Error()
	case issue != "":
		ck.Status, ck.Message = localapi.DoctorFail, "The data folder is not protected: "+issue
		ck.Fix = "Restart bwfd: it protects its data folder when it starts"
	default:
		ck.Status, ck.Message = localapi.DoctorOK, "The data folder is open only to bwfd and administrators"
	}
	return ck
}

// fdaCheck reads the Full Disk Access probe: listing the TCC folder works
// only with it. A permission error is a failure when a backed-up folder
// is under /Users (macOS keeps Documents, Desktop and Pictures from bwfd
// without it); any other error says nothing either way.
func fdaCheck(err error, sources []string) localapi.DoctorCheck {
	ck := localapi.DoctorCheck{ID: localapi.DoctorFullDiskAccess}
	switch {
	case err == nil:
		ck.Status, ck.Message = localapi.DoctorOK, "bwfd has Full Disk Access"
	case errors.Is(err, fs.ErrPermission):
		ck.Status, ck.Message = localapi.DoctorWarn, "bwfd does not have Full Disk Access: it cannot read Documents, Desktop or Pictures in any account"
		if slices.ContainsFunc(sources, func(s string) bool { return s == "/Users" || strings.HasPrefix(s, "/Users/") }) {
			ck.Status = localapi.DoctorFail
		}
		ck.Fix = "Open System Settings, Privacy & Security, Full Disk Access and switch on bwfd (macOS lists it once a backup was refused); if it is not listed, \"+\", then Shift-Command-G and /Library/PrivilegedHelperTools/com.backupwithfriends.bwf/bwfd"
	default:
		ck.Status, ck.Message = localapi.DoctorWarn, "Could not tell whether bwfd has Full Disk Access: "+err.Error()
	}
	return ck
}
