package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/localapi/localapitest"
	"github.com/bwf/bwf/internal/tray"
)

func TestEscapeTitle(t *testing.T) {
	const s = "Bob & Carol_s box"
	for goos, want := range map[string]string{
		"windows": "Bob && Carol_s box",
		"linux":   "Bob & Carol__s box",
		"freebsd": "Bob & Carol__s box",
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
	cache := t.TempDir()
	return system{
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
		t.Fatal(err)
	}
	be := &quitBackend{clicks: make(chan tray.ItemID), quit: make(chan struct{})}
	sys, _, errb := testSystem(t, map[string]string{"BWF_SOCKET": rel}, be)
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
	if len(be.models) == 0 || be.models[0].Items[tray.ItemHeadline].Title != "Not connected to a box yet" {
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
	if fi, _ := os.Stat(logf); fi.Mode().Perm() != 0o600 {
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
