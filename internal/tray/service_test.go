package tray

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// fakeService is a ServiceControl: Control fails with controlErr, then
// the states in after are read by Query one by one (the last repeats).
type fakeService struct {
	mu         sync.Mutex
	calls      []string
	controlErr error
	elevErr    error
	after      []ServiceState
	queryErr   error
}

func (f *fakeService) Control(start bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, verb("control", start))
	return f.controlErr
}

func (f *fakeService) Elevated(start bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, verb("elevated", start))
	return f.elevErr
}

func (f *fakeService) Query() (ServiceState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.queryErr != nil {
		return ServiceState{}, f.queryErr
	}
	st := f.after[0]
	if len(f.after) > 1 {
		f.after = f.after[1:]
	}
	return st, nil
}

func (f *fakeService) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func verb(what string, start bool) string {
	if start {
		return what + " start"
	}
	return what + " stop"
}

var (
	svcRunning = ServiceState{Running: true}
	svcPending = ServiceState{}
	svcStopped = ServiceState{Stopped: true}
)

func testUnit(f *fakeService, logPath string) *ServiceUnit {
	u := NewServiceUnit(f, logPath)
	u.poll, u.wait = time.Millisecond, time.Second
	return u
}

// TestServiceUnit: "Stop bwf" and "Start bwf" through the service manager
// (contracts §35.9): with the tray's own rights, else with an
// administrator's consent; each waits for the state.
func TestServiceUnit(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		start bool
		f     *fakeService
		calls string
		err   string
	}{
		{"stop", false, &fakeService{after: []ServiceState{svcRunning, svcPending, svcStopped}}, "control stop", ""},
		{"start", true, &fakeService{after: []ServiceState{svcPending, svcRunning}}, "control start", ""},
		{"stop elevated", false, &fakeService{controlErr: ErrAccessDenied, after: []ServiceState{svcRunning, svcStopped}}, "control stop,elevated stop", ""},
		{"start elevated, sc not yet run", true, &fakeService{controlErr: ErrAccessDenied, after: []ServiceState{{Stopped: true, ExitCode: 1}, svcPending, svcRunning}}, "control start,elevated start", ""},
		{"consent refused", false, &fakeService{controlErr: ErrAccessDenied, elevErr: errors.New("an administrator's consent is needed")}, "control stop,elevated stop", "an administrator's consent is needed"},
		{"control fails", true, &fakeService{controlErr: errors.New("The service cannot be started")}, "control start", "The service cannot be started"},
		{"start fails at once", true, &fakeService{after: []ServiceState{svcPending, {Stopped: true, ExitCode: 3}}}, "control start", "bwfd stopped at once with status 3"},
		{"start ends at once", true, &fakeService{after: []ServiceState{svcStopped}}, "control start", "bwfd stopped at once"},
		{"query fails", false, &fakeService{queryErr: errors.New("boom")}, "control stop", "boom"},
		{"never stops", false, &fakeService{after: []ServiceState{svcRunning}}, "control stop", "the service did not stop in time"},
	} {
		u := testUnit(tc.f, "")
		var err error
		if tc.start {
			err = u.Start(ctx)
		} else {
			err = u.Stop(ctx)
		}
		if got := tc.f.called(); got != tc.calls {
			t.Errorf("%s: calls %q, want %q", tc.name, got, tc.calls)
		}
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || err.Error() != tc.err) {
			t.Errorf("%s: err %v, want %q", tc.name, err, tc.err)
		}
	}
}

// TestServiceUnitFailure: a stopped service's exit status 3 is fatal,
// and its log's last fatal line is the reason (when the tray may read
// the log).
func TestServiceUnitFailure(t *testing.T) {
	log := filepath.Join(t.TempDir(), "bwfd.log")
	if err := os.WriteFile(log, []byte("time=x level=INFO msg=hello\nbwfd: this data directory belongs to a server\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := testUnit(&fakeService{after: []ServiceState{{Stopped: true, ExitCode: 3}}}, log).Failure(context.Background())
	if err != nil || !f.Fatal || f.Text != "this data directory belongs to a server" {
		t.Errorf("failure %+v %v", f, err)
	}
	f, err = testUnit(&fakeService{after: []ServiceState{svcPending}}, log).Failure(context.Background())
	if err != nil || f != (UnitFailure{}) {
		t.Errorf("pending: %+v %v", f, err)
	}
	f, err = testUnit(&fakeService{after: []ServiceState{{Stopped: true, ExitCode: 1}}}, filepath.Join(t.TempDir(), "none")).Failure(context.Background())
	if err != nil || f != (UnitFailure{}) {
		t.Errorf("no log: %+v %v", f, err)
	}
}

// TestServiceUnitInTray: the tray stops and starts the service, and its
// lines name the service's log, not journalctl.
func TestServiceUnitInTray(t *testing.T) {
	api := deviceAPI(t)
	f := &fakeService{after: []ServiceState{svcStopped}}
	u := testUnit(f, `C:\ProgramData\bwf\logs\bwfd.log`)
	h := startWith(t, api, func(c *Config) { c.Unit = u }, func(a *App) {
		a.stop = func(context.Context) (StopResult, error) { t.Error("StopBwfd used with the service"); return 0, nil }
	})
	h.waitModel("Stop bwf", itemIs(ItemStartStop, "Stop bwf", true))
	api.Down()
	h.click(ItemStartStop)
	h.waitModel("stopped", func(m Model) bool {
		return itemIs(ItemStartStop, "Start bwf", true)(m) && m.Items[ItemNotice].Title == "bwf is stopped."
	})
	h.settle()
	if got := f.called(); got != "control stop" {
		t.Errorf("calls %q", got)
	}
	// bwfd still answers after the service stopped: another bwfd.
	api.Up()
	h.tick(time.Minute)
	h.waitModel("Stop bwf", itemIs(ItemStartStop, "Stop bwf", true))
	h.click(ItemStartStop)
	h.waitModel("the notice", func(m Model) bool { return m.Items[ItemNotice].Title == u.NotByUnit() })
	h.settle()
	// Not answering: the help line names the service's log.
	api.Down()
	h.tick(time.Minute)
	h.waitModel("the log", func(m Model) bool { return m.Items[ItemHelp].Title == `Log: C:\ProgramData\bwf\logs\bwfd.log` })
}

// TestStatusOnly: a tray whose user is not an administrator of a system
// install (contracts §35.4, §35.9) shows the status and hides every item
// that needs an administrator, "Stop bwf" included; one that learns it
// from a 403 admin_only does the same from then on.
func TestStatusOnly(t *testing.T) {
	hidden := []ItemID{ItemConnect, ItemFolders, ItemBackupNow, ItemPause, ItemRestore, ItemOpen, ItemStartStop}
	check := func(t *testing.T, m Model) {
		t.Helper()
		for _, id := range hidden {
			if m.Items[id].Visible {
				t.Errorf("item %s shown: %+v", itemName(id), m.Items[id])
			}
		}
		if m.Items[ItemHelp].Title != helpStatusOnly || !m.Items[ItemAutostart].Visible || !m.Items[ItemQuit].Visible {
			t.Errorf("model %+v", m)
		}
		if m.Items[ItemHeadline].Title == "" {
			t.Error("no headline")
		}
	}
	t.Run("config", func(t *testing.T) {
		api := deviceAPI(t)
		h := startWith(t, api, func(c *Config) {
			c.StatusOnly = true
			c.Unit = &fakeUnit{api: api}
		}, nil)
		check(t, h.be.last())
		h.clickIgnored(ItemStartStop, 5*time.Second)
	})
	t.Run("admin_only", func(t *testing.T) {
		api := deviceAPI(t)
		api.SetError("POST /v1/device/run", 403, localapi.CodeAdminOnly, localapi.AdminOnlyText)
		h := startWith(t, api, func(c *Config) { c.Unit = &fakeUnit{api: api} }, nil)
		h.waitModel("Back up now", itemIs(ItemBackupNow, titleBackupNow, true))
		h.click(ItemBackupNow)
		m := h.waitModel("the notice", func(m Model) bool { return m.Items[ItemNotice].Title == localapi.AdminOnlyText })
		check(t, m)
	})
}

// TestServiceUnitLogHint: the log line says when this account may not
// open the log (Windows hands-on finding 4).
func TestServiceUnitLogHint(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "bwfd.log")
	if err := os.WriteFile(log, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := NewServiceUnit(nil, log)
	if got := u.LogHint(); got != "Log: "+log {
		t.Errorf("readable: %q", got)
	}
	if got := NewServiceUnit(nil, filepath.Join(dir, "missing.log")).LogHint(); got != "Log: "+filepath.Join(dir, "missing.log") {
		t.Errorf("missing: %q", got)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a mode-0 file is readable here")
	}
	if err := os.Chmod(log, 0); err != nil {
		t.Fatal(err)
	}
	if got := u.LogHint(); got != "Log (for an administrator, elevated): "+log {
		t.Errorf("not readable: %q", got)
	}
}
