package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/launchd"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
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
	if code, _, errs := runSvc(&win, "service", "account", "LocalSystem"); code != 1 || !strings.Contains(errs, "no bwfd service") {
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

// fakeSCM is a Windows service manager for bwf service account: it keeps
// the account and the data folder's DACL, and logs each call.
type fakeSCM struct {
	acct, dacl string
	elevated   bool
	fail       string // the step that fails: "dacl", "account", "start"
	failed     bool   // fail only once (the undo then works)
	calls      []string
}

func (f *fakeSCM) ops() *winOps {
	step := func(name string) error {
		f.calls = append(f.calls, name)
		if f.fail == name && !f.failed {
			f.failed = true
			return errors.New(name + " broke")
		}
		return nil
	}
	return &winOps{
		installed: func() bool { return true },
		elevated:  func() bool { return f.elevated },
		account:   func() (string, error) { return f.acct, nil },
		sid: func(name string) (string, error) {
			if winAccountName(name) == winLocalSystem {
				return "S-1-5-18", nil
			}
			return "S-1-5-80-1-2-3-4-5", nil
		},
		stop:  func() error { return step("stop") },
		start: func() error { return step("start") },
		setAccount: func(name string) error {
			if err := step("account"); err != nil {
				return err
			}
			f.acct = name
			return nil
		},
		setDACL: func(_, sddl string) error {
			if err := step("dacl"); err != nil {
				return err
			}
			f.dacl = sddl
			return nil
		},
	}
}

// TestServiceAccountWindows: bwf service account on Windows (contracts
// §35.3) prints the account; moves bwfd back to LocalSystem from another
// account, giving LocalSystem the data folder before bwfd runs as it;
// refuses any other name (the virtual account too) and a terminal that
// is not elevated; and on any failure puts the old account and DACL back
// and starts bwfd.
func TestServiceAccountWindows(t *testing.T) {
	newHost := func(f *fakeSCM) *svcHost {
		return &svcHost{goos: "windows", dataDir: t.TempDir(), win: f.ops()}
	}
	f := &fakeSCM{acct: `NT SERVICE\bwfd`, elevated: true}
	h := newHost(f)
	if code, out, _ := runSvc(h, "service", "account"); code != 0 || out != "NT SERVICE\\bwfd\n" {
		t.Fatalf("show: %d %q", code, out)
	}
	for _, name := range []string{`DOMAIN\someone`, `nt service\BWFD`} {
		if code, _, errs := runSvc(h, "service", "account", name); code != 2 || !strings.Contains(errs, "LocalSystem only") || len(f.calls) != 0 {
			t.Errorf("%s: %d %q %v", name, code, errs, f.calls)
		}
	}
	code, out, errs := runSvc(h, "service", "account", "localsystem")
	if code != 0 || f.acct != "LocalSystem" || !strings.Contains(out, "now runs as LocalSystem") {
		t.Fatalf("switch: %d %q %q %+v", code, out, errs, f)
	}
	if got := strings.Join(f.calls, ","); got != "stop,dacl,account,start" {
		t.Errorf("steps %s", got)
	}
	if f.dacl != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" {
		t.Errorf("DACL %s", f.dacl)
	}
	if code, out, _ := runSvc(h, "service", "account", "LocalSystem"); code != 0 || !strings.Contains(out, "already") {
		t.Errorf("again: %d %q", code, out)
	}
	f.elevated = false
	f.acct = `NT SERVICE\bwfd`
	if code, _, errs := runSvc(h, "service", "account", "LocalSystem"); code != 1 || !strings.Contains(errs, "administrator") {
		t.Errorf("not elevated: %d %q", code, errs)
	}

	for _, step := range []string{"dacl", "account", "start"} {
		f := &fakeSCM{acct: `NT SERVICE\bwfd`, elevated: true, fail: step}
		code, _, errs := runSvc(newHost(f), "service", "account", "LocalSystem")
		if code != 1 || f.acct != `NT SERVICE\bwfd` || f.dacl != "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;S-1-5-80-1-2-3-4-5)" ||
			!strings.Contains(errs, `left on NT SERVICE\bwfd`) || f.calls[len(f.calls)-1] != "start" {
			t.Errorf("%s fails: %d %q %+v", step, code, errs, f)
		}
	}
}

// TestServiceRole: bwf service role prints the role and whether it may
// still change; bwf service role client asks for it (contracts §35.7)
// and passes a refusal on.
func TestServiceRole(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("GET /v1/status", 200, localapi.Status{Role: "box", RoleChoice: true})
	code, out, errs := runCLI(t, env, "", "service", "role")
	if code != 0 || !strings.HasPrefix(out, "server\n") || !strings.Contains(out, "bwf service role client") {
		t.Errorf("role: %d %q %q", code, out, errs)
	}
	f.Set("GET /v1/status", 200, localapi.Status{Role: "device"})
	if code, out, _ := runCLI(t, env, "", "service", "role"); code != 0 || out != "client\n" {
		t.Errorf("role of a client: %d %q", code, out)
	}

	f.Set("POST /v1/role", 200, localapi.RoleResponse{Role: "device", Restarting: true})
	code, out, errs = runCLI(t, env, "", "service", "role", "client")
	if code != 0 || !strings.Contains(out, "now a client") || !strings.Contains(out, "bwf connect CODE") {
		t.Errorf("role client: %d %q %q", code, out, errs)
	}
	if c := f.Calls(); len(c) == 0 || c[len(c)-1].Body == "" || !strings.Contains(c[len(c)-1].Body, `"role":"device"`) {
		t.Errorf("the request: %+v", c)
	}
	f.Set("POST /v1/role", 200, localapi.RoleResponse{Role: "device"})
	if code, out, _ := runCLI(t, env, "", "service", "role", "client"); code != 0 || out != "This computer is already a client.\n" {
		t.Errorf("client again: %d %q", code, out)
	}
	f.Set("POST /v1/role", 409, localapi.ErrorBody{Error: localapi.CodeConflict, Message: "This server already holds 1 friend: only an empty server can become a client."})
	if code, _, errs := runCLI(t, env, "", "service", "role", "client"); code != 1 || !strings.Contains(errs, "only an empty server") {
		t.Errorf("refused: %d %q", code, errs)
	}
	for _, args := range [][]string{{"service", "role", "laptop"}, {"service", "role", "client", "now"}} {
		if code, _, _ := runCLI(t, env, "", args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
