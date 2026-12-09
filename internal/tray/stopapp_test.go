package tray

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// "Stop bwf" and "Start bwf" (owner decision after M8).

// waitModel waits (in real time) until the last model satisfies ok.
func (h *harness) waitModel(what string, ok func(Model) bool) Model {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		m := h.be.last()
		if ok(m) {
			return m
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("waited for %s; last model %+v", what, m)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settle reads the timer resets of the loop's work until none comes for
// 100 ms, so that the harness's next, tick and click see only their own
// after a stop or start has finished on its own goroutine.
func (h *harness) settle() {
	for {
		select {
		case <-h.clk.resets:
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

func itemIs(id ItemID, title string, enabled bool) func(Model) bool {
	return func(m Model) bool {
		it := m.Items[id]
		return it.Visible && it.Title == title && it.Enabled == enabled
	}
}

// TestStopStartLauncher: where the tray starts bwfd (--start-bwfd), "Stop
// bwf" stops it, the tray then shows it stopped and does not start it
// again, and "Start bwf" starts it at once.
func TestStopStartLauncher(t *testing.T) {
	api := deviceAPI(t)
	exe, _ := install(t, true)
	rec := &recorder{}
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), Start: rec.start, GOOS: "linux"})
	release := make(chan StopResult)
	var stops int
	h := startWith(t, api, func(c *Config) { c.Launcher = l }, func(a *App) {
		a.stop = func(ctx context.Context) (StopResult, error) {
			stops++
			api.Down() // bwfd has gone
			return <-release, nil
		}
	})
	h.waitModel("Stop bwf", itemIs(ItemStartStop, "Stop bwf", true))

	h.click(ItemStartStop)
	h.waitModel("Stopping bwf…", itemIs(ItemStartStop, "Stopping bwf…", false))
	release <- StopClean
	m := h.waitModel("Start bwf", func(m Model) bool {
		return itemIs(ItemStartStop, "Start bwf", true)(m) && m.Items[ItemNotice].Title == "bwf is stopped."
	})
	h.waitModel("the stopped headline", func(m Model) bool { return m.Items[ItemHeadline].Title == headStopped })
	h.settle()
	m = h.be.last()
	if m.Icon != icons.Warning || stops != 1 {
		t.Errorf("icon %v, %d stops", m.Icon, stops)
	}
	// Polls find no bwfd, and the launcher starts nothing.
	for range 5 {
		h.tick(time.Minute)
	}
	if rec.count() != 0 {
		t.Fatalf("started %d times after Stop bwf", rec.count())
	}

	// "Start bwf": the poll right after it starts bwfd.
	h.click(ItemStartStop)
	h.waitModel("Starting bwfd.", func(m Model) bool { return m.Items[ItemNotice].Title == "Starting bwfd." })
	h.settle()
	if rec.count() != 1 {
		t.Fatalf("%d starts after Start bwf", rec.count())
	}
	// It answers again: "Stop bwf", and the usual headline.
	api.Up()
	h.tick(time.Minute)
	m = h.waitModel("Stop bwf again", itemIs(ItemStartStop, "Stop bwf", true))
	if m.Items[ItemHeadline].Title == headStopped {
		t.Error("still shown as stopped")
	}
}

// TestStopFailedLauncher: a stop that fails leaves the launcher watching
// as before and says why.
func TestStopFailedLauncher(t *testing.T) {
	api := deviceAPI(t)
	exe, _ := install(t, true)
	rec := &recorder{}
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), Start: rec.start, GOOS: "linux"})
	h := startWith(t, api, func(c *Config) { c.Launcher = l }, func(a *App) {
		a.stop = func(context.Context) (StopResult, error) { return 0, ErrStopTooOld }
	})
	h.click(ItemStartStop)
	h.waitModel("the failure", func(m Model) bool {
		return m.Items[ItemNotice].Title == "Could not stop bwf: "+ErrStopTooOld.Error() && itemIs(ItemStartStop, "Stop bwf", true)(m)
	})
	h.settle()
	// bwfd goes away by itself later: the launcher starts it as usual.
	api.Down()
	h.tick(time.Minute)
	h.waitModel("a start", func(m Model) bool { return rec.count() == 1 })
}

// hang makes the fake's status poll wait until the client gives up: bwfd
// runs but does not answer.
func hang(api *localapitest.Server) {
	api.Handle("GET /v1/status", func(_ http.ResponseWriter, r *http.Request, _ []byte) { <-r.Context().Done() })
}

// TestStopStuckLauncher: the bwfd the launcher started runs but does not
// answer. The menu offers "Stop bwf"; that bwfd does not answer the stop
// either, so it is ended. "Start bwf" then starts it again.
func TestStopStuckLauncher(t *testing.T) {
	t.Parallel()
	api := deviceAPI(t)
	exe, _ := install(t, true)
	rec := &recorder{}
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), Start: rec.start, GOOS: "linux"})
	h := startWith(t, api, func(c *Config) { c.Launcher = l }, func(a *App) {
		a.stop = func(context.Context) (StopResult, error) {
			api.Down() // once ended, nothing listens
			return 0, context.DeadlineExceeded
		}
	})
	// The first poll told the tray it is a device (the shorter status
	// timeout); then bwfd goes and the launcher starts its own.
	api.Down()
	h.tick(time.Minute)
	h.waitModel("a start", func(Model) bool { return rec.count() == 1 })
	h.settle()
	hang(api)
	api.Up()
	h.tick(time.Minute) // waits deviceStatusTimeout
	h.waitModel("Stop bwf while stuck", func(m Model) bool {
		return itemIs(ItemStartStop, "Stop bwf", true)(m) &&
			m.Items[ItemDetail].Title == "It may be busy or stuck: choose Stop bwf, then Start bwf"
	})
	h.click(ItemStartStop)
	h.waitModel("ended", func(m Model) bool {
		return itemIs(ItemStartStop, "Start bwf", true)(m) && m.Items[ItemHeadline].Title == headStopped &&
			m.Items[ItemNotice].Title == noticeEnded
	})
	h.settle()
	if rec.count() != 1 {
		t.Fatalf("%d starts before Start bwf", rec.count())
	}
	h.click(ItemStartStop)
	h.waitModel("started again", func(Model) bool { return rec.count() == 2 })
}

// TestStopStuckUnit: the unit's bwfd runs but does not answer: "Stop bwf"
// is offered and stops the unit (systemctl stops a stuck process too).
func TestStopStuckUnit(t *testing.T) {
	t.Parallel()
	api := deviceAPI(t)
	u := &fakeUnit{api: api}
	h := startWith(t, api, func(c *Config) { c.Unit = u }, nil)
	hang(api)
	h.tick(time.Minute) // waits deviceStatusTimeout
	h.waitModel("Stop bwf while stuck", itemIs(ItemStartStop, "Stop bwf", true))
	h.click(ItemStartStop)
	h.waitModel("stopped", func(m Model) bool {
		return itemIs(ItemStartStop, "Start bwf", true)(m) && m.Items[ItemNotice].Title == noticeStopped
	})
	if got := u.called(); got != "stop" {
		t.Errorf("unit calls %q", got)
	}
}

// fakeUnit is a systemd user unit whose stop and start act on the fake.
type fakeUnit struct {
	mu       sync.Mutex
	calls    []string
	api      *localapitest.Server
	stopErr  error
	keepUp   bool // Stop leaves bwfd answering (started by hand)
	startErr error
}

func (u *fakeUnit) Stop(context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, "stop")
	if u.stopErr == nil && !u.keepUp {
		u.api.Down()
	}
	return u.stopErr
}

func (u *fakeUnit) Start(context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, "start")
	if u.startErr == nil {
		u.api.Up()
	}
	return u.startErr
}

func (u *fakeUnit) Failure(context.Context) (UnitFailure, error) { return UnitFailure{}, nil }

func (u *fakeUnit) called() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.calls, ",")
}

// TestStopStartUnit: on Linux the tray stops and starts the systemd user
// unit, never bwfd itself.
func TestStopStartUnit(t *testing.T) {
	api := deviceAPI(t)
	u := &fakeUnit{api: api}
	h := startWith(t, api, func(c *Config) { c.Unit = u }, func(a *App) {
		a.stop = func(context.Context) (StopResult, error) { t.Error("StopBwfd used with a unit"); return 0, nil }
	})
	h.click(ItemStartStop)
	h.waitModel("stopped", func(m Model) bool {
		return itemIs(ItemStartStop, "Start bwf", true)(m) && m.Items[ItemHeadline].Title == headStopped &&
			m.Items[ItemNotice].Title == "bwf is stopped."
	})
	h.settle()
	h.click(ItemStartStop)
	h.waitModel("running", func(m Model) bool {
		return itemIs(ItemStartStop, "Stop bwf", true)(m) && m.Items[ItemNotice].Title == "Starting bwf."
	})
	h.settle()
	if got := u.called(); got != "stop,start" {
		t.Errorf("unit calls %q", got)
	}

	// The unit stopped, yet bwfd answers: started by hand.
	u.keepUp = true
	h.click(ItemStartStop)
	h.waitModel("the notice", func(m Model) bool {
		return m.Items[ItemNotice].Title == noticeNotByUnit && itemIs(ItemStartStop, "Stop bwf", true)(m)
	})
	h.settle()
	// systemctl fails.
	u.keepUp, u.stopErr = false, errors.New("systemctl --user stop bwfd.service: Failed to connect to bus")
	h.click(ItemStartStop)
	h.waitModel("the error", func(m Model) bool {
		return m.Items[ItemNotice].Title == "Could not stop bwf: systemctl --user stop bwfd.service: Failed to connect to bus"
	})
}

// TestNoStopItem: a tray that manages no bwfd shows no "Stop bwf", and a
// click on it does nothing.
func TestNoStopItem(t *testing.T) {
	api := deviceAPI(t)
	h := start(t, api)
	if it := h.be.last().Items[ItemStartStop]; it.Visible {
		t.Fatalf("item shown: %+v", it)
	}
	h.clickIgnored(ItemStartStop, 5*time.Second)
}

// TestSystemdUserUnit: the systemctl calls and their errors.
func TestSystemdUserUnit(t *testing.T) {
	t.Parallel()
	var got [][]string
	out, fail := "loaded\n", error(nil)
	u := &SystemdUserUnit{Name: UserUnitName, run: func(_ context.Context, args ...string) ([]byte, error) {
		got = append(got, args)
		return []byte(out), fail
	}}
	if !u.Loaded(context.Background()) {
		t.Error("loaded unit not seen")
	}
	out = "not-found\n"
	if u.Loaded(context.Background()) {
		t.Error("missing unit seen as loaded")
	}
	out = ""
	if err := u.Stop(context.Background()); err != nil {
		t.Error(err)
	}
	if err := u.Start(context.Background()); err != nil {
		t.Error(err)
	}
	out, fail = "Failed to stop bwfd.service: Unit bwfd.service not loaded.\n", errors.New("exit status 5")
	if err := u.Stop(context.Background()); err == nil || err.Error() != "systemctl --user stop bwfd.service: Failed to stop bwfd.service: Unit bwfd.service not loaded." {
		t.Errorf("error %v", err)
	}
	want := []string{
		"show --property=LoadState --value bwfd.service", "show --property=LoadState --value bwfd.service",
		"stop bwfd.service", "start bwfd.service", "stop bwfd.service",
	}
	for i, w := range want {
		if i >= len(got) || strings.Join(got[i], " ") != w {
			t.Errorf("call %d: %v, want %s", i, got, w)
		}
	}
	// The real one runs "systemctl --user".
	if NewSystemdUserUnit(UserUnitName).run == nil {
		t.Error("no runner")
	}
}

// failUnit is a unit that reports a failed start.
type failUnit struct {
	fakeUnit
	f UnitFailure
}

func (u *failUnit) Failure(context.Context) (UnitFailure, error) { return u.f, nil }

// TestUnitFailureShown: bwfd is down, the unit failed with status 3: the
// menu says it cannot start, why, and where the log is (contracts §28.1.4).
func TestUnitFailureShown(t *testing.T) {
	api := deviceAPI(t)
	api.Down()
	u := &failUnit{f: UnitFailure{Text: "this data directory belongs to a server, not a client", Fatal: true}}
	u.api = api
	h := startWith(t, api, func(c *Config) { c.Unit = u }, nil)
	m := h.waitModel("the reason", func(m Model) bool { return m.Items[ItemHeadline].Title == "bwf cannot start" })
	if m.Items[ItemDetail].Title != "this data directory belongs to a server, not a client" ||
		m.Items[ItemHelp].Title != "Log: journalctl --user -u bwfd" || m.Icon != icons.Error {
		t.Errorf("model %+v", m)
	}
	// bwfd answers again: the reason goes.
	api.Up()
	h.settle()
	h.tick(time.Minute)
	h.waitModel("answers", func(m Model) bool {
		return m.Items[ItemHeadline].Title != "bwf cannot start" && !m.Items[ItemDetail].Visible
	})
}
