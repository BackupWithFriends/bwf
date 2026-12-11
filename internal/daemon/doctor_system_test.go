package daemon

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestDaclIssue: the data folder's DACL as GetNamedSecurityInfo writes it
// (aliases, inherited-flag "AI") is right only when protected and open to
// SYSTEM, Administrators and the service account alone.
func TestDaclIssue(t *testing.T) {
	const v = "S-1-5-80-1-2-3"
	for _, tc := range []struct{ sddl, sid, want string }{
		{"D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", "S-1-5-18", ""},
		{"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + v + ")", v, ""},
		{"D:AI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", "S-1-5-18", "inherits"},
		{"D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICIID;0x1200a9;;;BU)", "S-1-5-18", "lets BU in"},
		{"D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + v + ")", "S-1-5-18", "lets " + v},
		{"O:BA", "S-1-5-18", "no access list"},
	} {
		got := daclIssue(tc.sddl, tc.sid)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s as %s: %q, want %q", tc.sddl, tc.sid, got, tc.want)
		}
	}
}

// TestDoctorSystemDaemon: on a system install bwfd adds the data folder's
// protection, and on macOS Full Disk Access (a failure only when a
// backed-up folder is under /Users); none elsewhere.
func TestDoctorSystemDaemon(t *testing.T) {
	d := &Daemon{cfg: Config{SystemInstall: true, DataDir: "/data"}}
	d.doctorProtection = func(string) (string, error) { return "", nil }
	d.doctorFDA = func() error { return &fs.PathError{Op: "open", Path: tccDir, Err: fs.ErrPermission} }
	d.doctorGOOS = "darwin"
	got := d.doctorSystem([]string{"/Users/me/Documents"})
	if len(got) != 2 || got[0].Status != localapi.DoctorOK || got[1].ID != localapi.DoctorFullDiskAccess || got[1].Status != localapi.DoctorFail {
		t.Fatalf("darwin: %+v", got)
	}
	if got := d.doctorSystem([]string{"/Volumes/Photos"}); got[1].Status != localapi.DoctorWarn {
		t.Errorf("not under /Users: %+v", got[1])
	}
	d.doctorFDA = func() error { return errors.New("odd") }
	if got := d.doctorSystem(nil); got[1].Status != localapi.DoctorWarn || !strings.Contains(got[1].Message, "Could not tell") {
		t.Errorf("unknown: %+v", got[1])
	}
	d.doctorGOOS = "windows"
	d.doctorProtection = func(string) (string, error) { return "it also lets BU in", nil }
	if got := d.doctorSystem(nil); len(got) != 1 || got[0].Status != localapi.DoctorFail || !strings.Contains(got[0].Message, "BU") {
		t.Errorf("windows: %+v", got)
	}
	d.doctorGOOS = "linux"
	if got := d.doctorSystem(nil); got != nil {
		t.Errorf("linux: %+v", got)
	}
	d.doctorGOOS, d.cfg.SystemInstall = "windows", false
	if got := d.doctorSystem(nil); got != nil {
		t.Errorf("per-user: %+v", got)
	}
}
