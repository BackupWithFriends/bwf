package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
	"github.com/backupwithfriends/bwf/internal/tray"
	"github.com/backupwithfriends/bwf/internal/version"
)

func TestEscapeTitle(t *testing.T) {
	const s = "Bob & Carol_s server"
	for goos, want := range map[string]string{
		"windows": "Bob && Carol_s server",
		"linux":   "Bob & Carol__s server",
		"freebsd": "Bob & Carol__s server",
		"darwin":  s,
	} {
		if got := escapeTitle(goos, s); got != want {
			t.Errorf("%s: %q, want %q", goos, got, want)
		}
	}
}

// quitBackend answers the first model with a Quit click, as a person
// who opens the menu and chooses "Quit tray".
type quitBackend struct {
	mu     sync.Mutex
	models []tray.Model
	clicks chan tray.ItemID
	quit   chan struct{}
	once   sync.Once
}

func (b *quitBackend) Run(ready func()) { go ready(); <-b.quit }
func (b *quitBackend) Apply(m tray.Model) {
	b.mu.Lock()
	b.models = append(b.models, m)
	first := len(b.models) == 1
	b.mu.Unlock()
	if first {
		go func() { b.clicks <- tray.ItemQuit }()
	}
}
func (b *quitBackend) Clicks() <-chan tray.ItemID { return b.clicks }
func (b *quitBackend) Quit()                      { b.once.Do(func() { close(b.quit) }) }

// testSystem is a system with a fake backend, a temporary cache
// directory and no signals.
func testSystem(t *testing.T, env map[string]string, be tray.Backend) (system, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	cache, config := t.TempDir(), t.TempDir()
	return system{
		configDir:  func() (string, error) { return config, nil },
		getenv:     func(k string) string { return env[k] },
		stdout:     &out,
		stderr:     &errb,
		cacheDir:   func() (string, error) { return cache, nil },
		executable: func() (string, error) { return "/opt/bwf/bwf-tray", nil },
		newBackend: func(*slog.Logger) (tray.Backend, error) {
			if be == nil {
				return nil, errors.New("no backend in this test")
			}
			return be, nil
		},
	}, &out, &errb
}

func TestFlags(t *testing.T) {
	sys, out, errb := testSystem(t, nil, nil)
	if code := run([]string{"--version"}, sys); code != 0 || !strings.HasPrefix(out.String(), "bwf-tray ") {
		t.Errorf("--version: %d %q", code, out)
	}
	for _, bad := range [][]string{{"--nope"}, {"extra"}, {"--data"}, {"--socket", "/x", "arg"}} {
		errb.Reset()
		if code := run(bad, sys); code != 2 || !strings.Contains(errb.String(), "usage: bwf-tray") {
			t.Errorf("%v: %d %q", bad, code, errb)
		}
	}
	if code := run([]string{"--help"}, sys); code != 0 {
		t.Errorf("--help: %d", code)
	}
	o, err := parseFlags([]string{"--data", "d", "--socket", "s", "--log-file", "l"}, &bytes.Buffer{})
	if err != nil || o != (options{data: "d", socket: "s", logFile: "l"}) {
		t.Errorf("%+v %v", o, err)
	}
	o, err = parseFlags([]string{"--start-bwfd", "--open-setup"}, &bytes.Buffer{})
	if err != nil || o != (options{startBwfd: true, startBwfdSet: true, openSetup: true}) {
		t.Errorf("--open-setup: %+v %v", o, err)
	}
	// The start-at-login entry never carries --open-setup.
	if got := autostartArgs("", "", true); slices.Contains(got, "--open-setup") {
		t.Errorf("autostart args %v", got)
	}
}

// TestRun: the program finds the socket from a variable (made
// absolute), polls it, quits on "Quit tray" without a request, and a
// second tray for the same socket exits 0 at once.
func TestRun(t *testing.T) {
	// The start-at-login entry is only read, but never the real one.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	api := localapitest.New(t)
	st := localapi.Status{Role: "device", Device: &localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: "none"}}}
	api.Set("GET /v1/status", 200, st)

	// A relative BWF_SOCKET is made absolute against the working directory.
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, api.Socket)
	if err != nil {
		// On another Windows drive than the checkout: from the socket's
		// own folder.
		t.Chdir(filepath.Dir(api.Socket))
		rel = filepath.Base(api.Socket)
	}
	be := &quitBackend{clicks: make(chan tray.ItemID), quit: make(chan struct{})}
	sys, _, errb := testSystem(t, map[string]string{"BWF_SOCKET": rel}, be)
	// Another socket than the per-user default: no "Stop bwf" through
	// the user unit (it runs the default one only).
	sys.userUnit = func() tray.Unit { t.Error("the user unit was looked up for another socket"); return nil }
	done := make(chan int)
	go func() { done <- run(nil, sys) }()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errb)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("bwf-tray did not quit")
	}
	if len(be.models) == 0 || be.models[0].Items[tray.ItemHeadline].Title != "Not connected to a server yet" {
		t.Errorf("models %+v", be.models)
	}
	calls := api.Calls()
	if len(calls) != 1 || calls[0].Path != "/v1/status" {
		t.Errorf("calls %+v", calls)
	}
	logs := errb.String()
	if !strings.Contains(logs, "bwf-tray starting") || !strings.Contains(logs, "socket="+api.Socket) {
		t.Errorf("log:\n%s", logs)
	}

	// The system install's socket for an account that is not an
	// administrator (contracts §35.9): the status only, and "Start at
	// login" is the installer's.
	be = &quitBackend{clicks: make(chan tray.ItemID), quit: make(chan struct{})}
	sys.newBackend = func(*slog.Logger) (tray.Backend, error) { return be, nil }
	sys.systemSvc = func(socket string) (tray.Unit, bool, bool) { return nil, true, socket == api.Socket }
	if code := run(nil, sys); code != 0 {
		t.Fatalf("system socket: exit %d: %s", code, errb)
	}
	m := be.models[0]
	if m.Items[tray.ItemOpen].Visible || !strings.HasPrefix(m.Items[tray.ItemHelp].Title, "Status only") || !m.Items[tray.ItemAutostart].Checked {
		t.Errorf("system socket, status only: %+v", m)
	}
	sys.systemSvc = nil

	// While the lock is held, a second tray exits 0 at once.
	cache, _ := sys.cacheDir()
	release, err := tray.Lock(tray.LockPath(cache, api.Socket))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	errb.Reset()
	if code := run(nil, sys); code != 0 || !strings.Contains(errb.String(), "bwf-tray is already running for this bwfd") {
		t.Errorf("second tray: %d %s", code, errb)
	}
}

// TestRunLogFile: --log-file takes the log; no backend exits 1.
func TestRunLogFile(t *testing.T) {
	api := localapitest.New(t)
	sys, _, errb := testSystem(t, nil, nil)
	logf := filepath.Join(t.TempDir(), "tray.log")
	if code := run([]string{"--socket", api.Socket, "--log-file", logf}, sys); code != 1 || !strings.Contains(errb.String(), "no backend in this test") {
		t.Errorf("no backend: %d %q", code, errb)
	}
	b, _ := os.ReadFile(logf)
	if !strings.Contains(string(b), "bwf-tray starting") || strings.Contains(errb.String(), "bwf-tray starting") {
		t.Errorf("log file %q, stderr %q", b, errb)
	}
	if fi, _ := os.Stat(logf); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("log file mode %v", fi.Mode().Perm())
	}
}

// TestRunNoBackendNoLock: a tray that cannot show (no desktop session)
// is refused before the single-instance lock is taken, so that a later
// start in the desktop session is not turned away as "already running".
func TestRunNoBackendNoLock(t *testing.T) {
	api := localapitest.New(t)
	sys, _, errb := testSystem(t, nil, nil)
	cache, _ := sys.cacheDir()
	var lockFree bool
	sys.newBackend = func(*slog.Logger) (tray.Backend, error) {
		release, err := tray.Lock(tray.LockPath(cache, api.Socket))
		if err == nil {
			lockFree = true
			release()
		}
		return nil, errors.New("bwf-tray needs a desktop session (no D-Bus session bus)")
	}
	if code := run([]string{"--socket", api.Socket}, sys); code != 1 || !strings.Contains(errb.String(), "needs a desktop session") {
		t.Errorf("no desktop: %d %q", code, errb)
	}
	if !lockFree {
		t.Error("the lock was held while the backend was made")
	}
}

// TestVersionCommit: --version prints "bwf-tray VERSION" and, when
// stamped, the commit's first 12 characters (contracts §27.4.6). Serial:
// it sets the version package's variables.
func TestVersionCommit(t *testing.T) {
	oldV, oldC := version.Version, version.Commit
	t.Cleanup(func() { version.Version, version.Commit = oldV, oldC })
	for _, c := range []struct{ commit, want string }{
		{"", "bwf-tray 9.8.7\n"},
		{"fedcba9876543210fedcba9876543210fedcba98", "bwf-tray 9.8.7 (commit fedcba987654)\n"},
	} {
		version.Version, version.Commit = "9.8.7", c.commit
		sys, out, _ := testSystem(t, nil, nil)
		if code := run([]string{"--version"}, sys); code != 0 || out.String() != c.want {
			t.Errorf("commit %q: %d %q", c.commit, code, out)
		}
	}
}

// TestStartBwfd: --start-bwfd and BWF_TRAY_START_BWFD (contracts
// §27.4.5): refused with another socket (exit 2, before anything else);
// accepted with none given or one that resolves to the default; the
// variable's values; the start-at-login entry gets --start-bwfd. Serial:
// it moves the default data directory.
func TestStartBwfd(t *testing.T) {
	def := tempDefaultData(t)
	const refusal = "--start-bwfd starts the per-user bwfd and needs the default socket: do not combine it with --socket, --data, BWF_SOCKET or BWF_DATA"
	for _, c := range []struct {
		args []string
		env  map[string]string
		code int
		err  string
	}{
		{[]string{"--start-bwfd", "--socket", "/tmp/other.sock"}, nil, 2, refusal},
		{[]string{"--start-bwfd", "--data", "/tmp/other"}, nil, 2, refusal},
		{nil, map[string]string{"BWF_TRAY_START_BWFD": "1", "BWF_SOCKET": "/tmp/other.sock"}, 2, refusal},
		{nil, map[string]string{"BWF_TRAY_START_BWFD": "1", "BWF_DATA": "/tmp/other"}, 2, refusal},
		{nil, map[string]string{"BWF_TRAY_START_BWFD": "yes"}, 2, `BWF_TRAY_START_BWFD="yes": give 1 or 0`},
		// Accepted: they reach the backend (none in this test: exit 1).
		{[]string{"--start-bwfd"}, nil, 1, "no backend in this test"},
		{[]string{"--start-bwfd", "--data", def}, nil, 1, "no backend in this test"},
		{nil, map[string]string{"BWF_TRAY_START_BWFD": "1", "BWF_SOCKET": filepath.Join(def, "bwfd.sock")}, 1, "no backend in this test"},
		// The flag wins over the variable.
		{[]string{"--start-bwfd=false", "--socket", "/tmp/other.sock"}, map[string]string{"BWF_TRAY_START_BWFD": "1"}, 1, "no backend in this test"},
		{nil, map[string]string{"BWF_TRAY_START_BWFD": "0", "BWF_SOCKET": "/tmp/other.sock"}, 1, "no backend in this test"},
	} {
		sys, _, errb := testSystem(t, c.env, nil)
		if code := run(c.args, sys); code != c.code || !strings.Contains(errb.String(), c.err) {
			t.Errorf("%v %v: %d %q", c.args, c.env, code, errb)
		}
	}
	// With the default socket, the entry holds --start-bwfd only.
	if got := autostartArgs(filepath.Join(def, "bwfd.sock"), "", true); !slices.Equal(got, []string{"--start-bwfd"}) {
		t.Errorf("entry args %q", got)
	}
	if got := autostartArgs(filepath.Join(def, "bwfd.sock"), "", false); len(got) != 0 {
		t.Errorf("entry args without --start-bwfd %q", got)
	}
}

// TestStopBwfdFlag: bwf-tray --stop-bwfd stops the bwfd its socket
// options name and exits without a tray: 0 when nothing runs, 0 after a
// stop, 1 when bwfd refuses (a box); refused (2) with --start-bwfd.
// Serial: it moves the default data directory.
func TestStopBwfdFlag(t *testing.T) {
	tempDefaultData(t)
	for _, c := range []struct {
		args []string
		env  map[string]string
		code int
		err  string
	}{
		{[]string{"--stop-bwfd"}, nil, 0, ""},
		{[]string{"--stop-bwfd", "--data", t.TempDir()}, nil, 0, ""},
		{[]string{"--stop-bwfd"}, map[string]string{"BWF_SOCKET": filepath.Join(t.TempDir(), "s.sock")}, 0, ""},
		{[]string{"--stop-bwfd", "--start-bwfd"}, nil, 2, "--stop-bwfd and --start-bwfd cannot be combined"},
	} {
		be := &quitBackend{clicks: make(chan tray.ItemID), quit: make(chan struct{})}
		sys, _, errb := testSystem(t, c.env, be)
		if code := run(c.args, sys); code != c.code || !strings.Contains(errb.String(), c.err) {
			t.Errorf("%v %v: %d %q", c.args, c.env, code, errb)
		}
		if len(be.models) != 0 {
			t.Errorf("%v: a tray was shown", c.args)
		}
		if c.code == 0 && !strings.Contains(errb.String(), "bwfd is not running") {
			t.Errorf("%v: log %q", c.args, errb)
		}
	}
}

// TestStopBwfdFlagAnswers: --stop-bwfd against a fake bwfd: a box's
// refusal exits 1 and is logged; a device's answer with a process id that
// is gone at once is a clean stop.
func TestStopBwfdFlagAnswers(t *testing.T) {
	box := localapitest.New(t)
	box.SetError("POST /v1/shutdown", 409, localapi.CodeWrongRole, "This is a server: stop it with what started it")
	sys, _, errb := testSystem(t, nil, nil)
	if code := run([]string{"--stop-bwfd", "--socket", box.Socket}, sys); code != 1 || !strings.Contains(errb.String(), "This is a server") {
		t.Errorf("server: %d %q", code, errb)
	}
	dev := localapitest.New(t)
	dev.Set("POST /v1/shutdown", 200, localapi.ShutdownResponse{PID: deadPID(t)})
	sys, _, errb = testSystem(t, nil, nil)
	if code := run([]string{"--stop-bwfd", "--socket", dev.Socket}, sys); code != 0 || !strings.Contains(errb.String(), "bwfd stopped") {
		t.Errorf("client: %d %q", code, errb)
	}
}

// deadPID is the id of a process that has exited (and been reaped).
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// tempDefaultData moves the per-user default data directory into a new
// temporary folder, through the variable each system takes it from, and
// returns it.
func tempDefaultData(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir()) // Linux and the BSDs
	t.Setenv("HOME", t.TempDir())          // macOS
	t.Setenv("LocalAppData", t.TempDir())  // Windows
	def, err := localapi.DefaultDataDir()
	if err != nil {
		t.Fatal(err)
	}
	return def
}
