package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestSDDL: the DACLs of a system install's data directory and socket
// on Windows (contracts §35.5), for each service account.
func TestSDDL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		service, dir, sock string
	}{
		{sidLocalSystem,
			"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)",
			"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FRFW;;;AU)"},
		{"", // unknown: SYSTEM and Administrators only
			"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)",
			"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FRFW;;;AU)"},
		{sidAdministrators,
			"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)",
			"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FRFW;;;AU)"},
		{testVirtualSID, // NT SERVICE\bwfd
			"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + testVirtualSID + ")",
			"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + testVirtualSID + ")(A;;FRFW;;;AU)"},
	} {
		if got := dataDirSDDL(tc.service); got != tc.dir {
			t.Errorf("data directory, service %q:\n%s\nwant\n%s", tc.service, got, tc.dir)
		}
		if got := socketSDDL(tc.service); got != tc.sock {
			t.Errorf("socket, service %q:\n%s\nwant\n%s", tc.service, got, tc.sock)
		}
	}
}

// TestSystemSocketMode: a system install's socket mode is 0666 on macOS
// and stays 0600 elsewhere (Linux has no system install).
func TestSystemSocketMode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the DACL decides on Windows")
	}
	path := filepath.Join(shortSocketDir(t), "s.sock")
	ln, err := listenSocketFor(path, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	want := os.FileMode(0o600)
	if runtime.GOOS == "darwin" {
		want = 0o666
	}
	if fi.Mode().Perm() != want {
		t.Errorf("mode %v, want %v", fi.Mode().Perm(), want)
	}
}
