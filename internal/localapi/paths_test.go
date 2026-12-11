package localapi

import (
	"context"
	"errors"
	"github.com/backupwithfriends/bwf/internal/launchd"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestResolveSocket checks the order of contracts §11.4 and §26.4: the
// socket flag, BWF_SOCKET, the data flag, BWF_DATA, the default
// directory.
func TestResolveSocket(t *testing.T) {
	def, derr := DefaultDataDir()
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	all := map[string]string{"BWF_SOCKET": "/env/s.sock", "BWF_DATA": "/env/data"}
	for _, tc := range []struct {
		name         string
		socket, data string
		env          map[string]string
		want         string
	}{
		{"flag first", "/flag/s.sock", "/flag/data", all, "/flag/s.sock"},
		{"variable second", "", "/flag/data", all, "/env/s.sock"},
		{"data flag third", "", "/flag/data", map[string]string{"BWF_DATA": "/env/data"}, filepath.Join("/flag/data", SocketName)},
		{"data variable fourth", "", "", map[string]string{"BWF_DATA": "/env/data"}, filepath.Join("/env/data", SocketName)},
		{"relative kept", "rel/s.sock", "", nil, "rel/s.sock"},
	} {
		got, err := ResolveSocket(tc.socket, tc.data, env(tc.env))
		if err != nil || got != tc.want {
			t.Errorf("%s: ResolveSocket = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if derr != nil {
		t.Skip("no default data directory here:", derr)
	}
	got, err := ResolveSocket("", "", env(nil))
	if err != nil || got != DefaultSocketPath(def) {
		t.Errorf("default: ResolveSocket = %q, %v; want %q", got, err, DefaultSocketPath(def))
	}
}

// TestResolveSystemSocket: with no flag or variable, the per-user socket
// wins when a file is there; else the system socket when a file is there
// (or cannot even be looked at: a non-member of the box's group); else
// the per-user path, so that errors name it. Without a home directory the
// system socket is still found (contracts §27.4.2).
func TestResolveSystemSocket(t *testing.T) {
	user := t.TempDir()
	sys := filepath.Join(t.TempDir(), "run", "bwfd.sock")
	perUser := DefaultSocketPath(user)
	none := func(string) string { return "" }
	home := func() (string, error) { return user, nil }
	noHome := func() (string, error) { return "", errors.New("no home") }
	touch := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, dd func() (string, error), system, want string, wantErr bool) {
		t.Helper()
		got, err := resolveSocket("", "", none, dd, system, false)
		if (err != nil) != wantErr || got != want {
			t.Errorf("%s: %q, %v; want %q (error %v)", name, got, err, want, wantErr)
		}
	}
	check("neither present", home, sys, perUser, false)
	check("no home, no system socket", noHome, sys, "", true)
	touch(sys)
	check("only the system socket", home, sys, sys, false)
	check("no home, system socket", noHome, sys, sys, false)
	check("no system socket on this OS", home, "", perUser, false)
	// Flags and variables still win over the fallback.
	if got, _ := resolveSocket("", "/d", none, home, sys, false); got != DefaultSocketPath("/d") {
		t.Errorf("--data: %q", got)
	}
	touch(perUser)
	check("per-user wins", home, sys, perUser, false)

	// A system socket in a directory the caller may not enter counts as
	// present (the caller is then told about the group).
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		os.Remove(perUser)
		dir := filepath.Dir(sys)
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)
		check("unreadable system directory", home, sys, sys, false)
	}
}

// TestPermissionError: a socket the caller may not open gives the
// contract's text, naming the group and the literal word USER (contracts
// §27.4.3).
func TestPermissionError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no socket file modes on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root opens any socket")
	}
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	_, err = NewClient(path).Status(context.Background())
	var pe *PermissionError
	if !errors.As(err, &pe) {
		t.Fatalf("Status = %v (%T), want a PermissionError", err, err)
	}
	want := "permission denied on " + path + ": your account may not use this bwfd. On a server installed from a package, " +
		"ask its administrator to add you to the group bwf (sudo usermod -aG bwf USER), then log in again."
	if err.Error() != want {
		t.Errorf("text:\n%s\nwant\n%s", err, want)
	}
}

// TestSystemPaths: the system install's data directory and socket on each
// system (contracts §35.1, §35.9), with GOOS and the environment given.
func TestSystemPaths(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	pd := map[string]string{"ProgramData": `C:\ProgramData`}
	for _, tc := range []struct {
		goos       string
		env        map[string]string
		data, sock string
		dataErr    bool
	}{
		{"linux", pd, "", SystemSocketPath, true},
		{"windows", pd, filepath.Join(`C:\ProgramData`, "bwf"), filepath.Join(`C:\ProgramData`, "bwf", SocketName), false},
		{"windows", nil, "", "", true},
		{"darwin", nil, "/Library/Application Support/bwf", "/var/run/bwf/bwfd.sock", false},
		{"freebsd", nil, "", "", true},
	} {
		d, err := systemDataDir(tc.goos, env(tc.env))
		if d != tc.data || (err != nil) != tc.dataErr {
			t.Errorf("%s %v: systemDataDir = %q, %v; want %q (error %v)", tc.goos, tc.env, d, err, tc.data, tc.dataErr)
		}
		if s := systemSocket(tc.goos, env(tc.env)); s != tc.sock {
			t.Errorf("%s %v: systemSocket = %q, want %q", tc.goos, tc.env, s, tc.sock)
		}
	}
}

// TestResolveSocketEverySystem: step 4 of ResolveSocket applies on
// every system (contracts §35.9): each has a system socket
// (TestSystemPaths checks the paths), ResolveSocket passes
// SystemSocket() to resolveSocket, and there the per-user socket wins
// when it exists, else the system socket when it exists. The system
// path is rooted in a temporary directory so that the test can make it.
func TestResolveSocketEverySystem(t *testing.T) {
	none := func(string) string { return "" }
	for _, goos := range []string{"linux", "windows", "darwin"} {
		if systemSocket(goos, func(string) string { return `C:\ProgramData` }) == "" {
			t.Errorf("%s: no system socket", goos)
		}
		user := t.TempDir()
		home := func() (string, error) { return user, nil }
		// The system path of that system, rooted in a temporary
		// directory so that the test can make the file.
		sys := filepath.Join(t.TempDir(), filepath.Base(systemSocket(goos, func(string) string { return `C:\ProgramData` })))
		if got, _ := resolveSocket("", "", none, home, sys, false); got != DefaultSocketPath(user) {
			t.Errorf("%s, nothing there: %q", goos, got)
		}
		if err := os.WriteFile(sys, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, _ := resolveSocket("", "", none, home, sys, false); got != sys {
			t.Errorf("%s, system socket there: %q, want %q", goos, got, sys)
		}
		if err := os.WriteFile(DefaultSocketPath(user), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, _ := resolveSocket("", "", none, home, sys, false); got != DefaultSocketPath(user) {
			t.Errorf("%s, both there: %q, want the per-user socket", goos, got)
		}
	}
}

// TestResolveSocketStoppedService: with a system install on this computer
// (Windows, macOS) whose service is stopped, so that neither socket
// exists, the CLI names the system socket, not the per-user one.
func TestResolveSocketStoppedService(t *testing.T) {
	user := t.TempDir()
	sys := filepath.Join(t.TempDir(), "bwfd.sock")
	none := func(string) string { return "" }
	home := func() (string, error) { return user, nil }
	if got, _ := resolveSocket("", "", none, home, sys, true); got != sys {
		t.Errorf("stopped system service: %q, want %q", got, sys)
	}
	if got, _ := resolveSocket("", "", none, func() (string, error) { return "", errors.New("no home") }, sys, true); got != sys {
		t.Errorf("stopped system service, no home: %q", got)
	}
	if err := os.MkdirAll(user, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(DefaultSocketPath(user), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := resolveSocket("", "", none, home, sys, true); got != DefaultSocketPath(user) {
		t.Errorf("a per-user bwfd still wins: %q", got)
	}
}

// TestSystemInstalled: the markers of each system's system install.
func TestSystemInstalled(t *testing.T) {
	have := map[string]bool{}
	ex := func(p string) bool { return have[p] }
	env := func(k string) string {
		if k == "ProgramFiles" {
			return `C:\Program Files`
		}
		return ""
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		if systemInstalled(goos, env, ex) {
			t.Errorf("%s: installed with nothing there", goos)
		}
	}
	have[filepath.Join(`C:\Program Files`, "bwf", "bwfd.exe")] = true
	have[darwinLaunchDaemonPlist] = true
	have["/usr/lib/systemd/system/bwfd.service"] = true
	if !systemInstalled("windows", env, ex) || !systemInstalled("darwin", env, ex) || systemInstalled("linux", env, ex) {
		t.Error("markers: want Windows and macOS, never Linux")
	}
	if systemInstalled("windows", none0, ex) {
		t.Error("Windows without ProgramFiles")
	}
	for goos, want := range map[string]string{"windows": "sc start bwfd", "darwin": "launchctl kickstart system/com.backupwithfriends.bwfd"} {
		if m := notRunningSystem(goos, "S"); !strings.Contains(m, "service (bwfd) is stopped (no socket at S)") || !strings.Contains(m, want) {
			t.Errorf("%s: %q", goos, m)
		}
	}
}

func none0(string) string { return "" }

// TestLaunchDaemonPlistPath: the marker is the system package's plist.
func TestLaunchDaemonPlistPath(t *testing.T) {
	if darwinLaunchDaemonPlist != launchd.PlistPath {
		t.Errorf("%q, launchd.PlistPath %q", darwinLaunchDaemonPlist, launchd.PlistPath)
	}
}
