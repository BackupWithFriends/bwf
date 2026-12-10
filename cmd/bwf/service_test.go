package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/launchd"
)

// fakeLaunchd records launchctl calls; a job is loaded after bootstrap
// and gone after bootout.
type fakeLaunchd struct {
	calls  []string
	loaded bool
}

func (f *fakeLaunchd) run(args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	switch args[0] {
	case "bootout":
		f.loaded = false
	case "bootstrap":
		f.loaded = true
	case "print":
		if !f.loaded {
			return []byte("Could not find service"), errors.New("exit status 113")
		}
	}
	return nil, nil
}

// svcTest is a macOS system install in a temporary directory.
func svcTest(t *testing.T, account string) (*svcHost, *fakeLaunchd) {
	t.Helper()
	dir := t.TempDir()
	h := &svcHost{
		goos: "darwin", euid: func() int { return 0 },
		lookupUID: func(name string) (int, error) {
			if name == "nobody-here" {
				return 0, errors.New(`no account "nobody-here" on this computer`)
			}
			return os.Getuid(), nil
		},
		plist: filepath.Join(dir, "bwfd.plist"), runDirPlist: filepath.Join(dir, "rundir.plist"),
		dataDir: filepath.Join(dir, "data"), logDir: filepath.Join(dir, "logs"), runDir: filepath.Join(dir, "run"),
		adminGID: os.Getgid(),
	}
	f := &fakeLaunchd{loaded: true}
	h.launchctl = f.run
	if err := os.WriteFile(h.plist, []byte(launchd.DaemonPlist(account)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.dataDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h, f
}

func runSvc(h *svcHost, args ...string) (int, string, string) {
	var out, errb strings.Builder
	c := &cli{getenv: func(string) string { return "" }, stdin: strings.NewReader(""), out: &out, errw: &errb, svc: h}
	code := c.exec(args)
	return code, out.String(), errb.String()
}

// TestServiceAccountArgs: the argument rules of contracts §35.3 (one
// account name, never a password) and the systems it is for.
func TestServiceAccountArgs(t *testing.T) {
	h, f := svcTest(t, "")
	for _, args := range [][]string{{"service"}, {"service", "list"}, {"service", "account", "bob", "secret"},
		{"service", "account", "-x"}, {"service", "account", "--password", "x", "bob"}, {"service", "account", "a b"}} {
		if code, _, errs := runSvc(h, args...); code != 2 {
			t.Errorf("%q: exit %d %q, want 2", args, code, errs)
		}
	}
	lin := *h
	lin.goos = "linux"
	if code, _, errs := runSvc(&lin, "service", "account"); code != 2 || !strings.Contains(errs, "User=") {
		t.Errorf("linux: %d %q", code, errs)
	}
	win := *h
	win.goos = "windows"
	if code, _, errs := runSvc(&win, "service", "account", "LocalSystem"); code != 1 || !strings.Contains(errs, "not built for Windows yet") {
		t.Errorf("windows: %d %q", code, errs)
	}
	// Not root: refused before anything changes.
	user := *h
	user.euid = func() int { return 501 }
	if code, _, errs := runSvc(&user, "service", "account", "bob"); code != 1 || !strings.Contains(errs, "sudo bwf service account bob") {
		t.Errorf("not root: %d %q", code, errs)
	}
	if code, _, errs := runSvc(h, "service", "account", "nobody-here"); code != 1 || !strings.Contains(errs, "no account") {
		t.Errorf("unknown account: %d %q", code, errs)
	}
	if len(f.calls) != 0 {
		t.Errorf("launchctl called: %q", f.calls)
	}
	// Not installed.
	none := *h
	none.plist = filepath.Join(t.TempDir(), "none.plist")
	if code, _, errs := runSvc(&none, "service", "account"); code != 1 || !strings.Contains(errs, "not installed for all users") {
		t.Errorf("not installed: %d %q", code, errs)
	}
}

// TestServiceAccountShow: with no name it prints the account.
func TestServiceAccountShow(t *testing.T) {
	for _, acct := range []string{"", "_bwf"} {
		h, _ := svcTest(t, acct)
		want := acct
		if want == "" {
			want = "root"
		}
		if code, out, errs := runSvc(h, "service", "account"); code != 0 || out != want+"\n" {
			t.Errorf("%q: %d %q %q", acct, code, out, errs)
		}
	}
}

// TestServiceAccountSet: the plist, the run directory's own daemon, the
// owners and modes, and launchd's bootout then bootstrap (§35.3).
func TestServiceAccountSet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("owners and modes are macOS's")
	}
	h, f := svcTest(t, "")
	code, out, errs := runSvc(h, "service", "account", "_bwf")
	if code != 0 || !strings.Contains(out, "bwfd now runs as _bwf") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	b, _ := os.ReadFile(h.plist)
	if string(b) != launchd.DaemonPlist("_bwf") {
		t.Errorf("plist:\n%s", b)
	}
	b, _ = os.ReadFile(h.runDirPlist)
	if string(b) != launchd.RunDirPlist("_bwf") {
		t.Errorf("run dir plist:\n%s", b)
	}
	for p, mode := range map[string]os.FileMode{h.plist: 0o644, h.runDirPlist: 0o644, h.dataDir: 0o700, h.logDir: 0o750, h.runDir: 0o755} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want %v", p, fi, err, mode)
		}
	}
	want := []string{"bootout system/" + launchd.Label, "print system/" + launchd.Label, "bootstrap system " + h.plist}
	if strings.Join(f.calls, "|") != strings.Join(want, "|") {
		t.Errorf("launchctl calls %q, want %q", f.calls, want)
	}
	// Back to root: the run directory's daemon goes.
	if code, _, errs := runSvc(h, "service", "account", "root"); code != 0 {
		t.Fatalf("root: %d %q", code, errs)
	}
	if _, err := os.Stat(h.runDirPlist); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("run dir plist kept: %v", err)
	}
	b, _ = os.ReadFile(h.plist)
	if string(b) != launchd.DaemonPlist("root") {
		t.Errorf("plist:\n%s", b)
	}
}
