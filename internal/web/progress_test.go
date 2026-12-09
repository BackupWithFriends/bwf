package web

import (
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// homeEnv is an enrolled device with folders, in the given run state.
func homeEnv(t *testing.T, mut func(*localapi.DeviceSelf)) string {
	t.Helper()
	e := pendingEnv(t, localapi.LinkActive)
	e.api.status.Device.Sources = []string{"/home/u/Documents"}
	mut(e.api.status.Device)
	b := e.browser()
	e.login(b)
	p := b.Get("/")
	if p.Status != 200 {
		t.Fatalf("home: %d\n%s", p.Status, p.Body)
	}
	return p.Body
}

// TestDeviceHomeProgress: a running backup's progress line and bar
// (contracts §28.5.5); none before the first progress.
func TestDeviceHomeProgress(t *testing.T) {
	body := homeEnv(t, func(d *localapi.DeviceSelf) {
		d.Run.State = localapi.DeviceRunRunning
		d.Run.Operation = "backup"
		d.Run.Progress = &localapi.RunProgress{FilesDone: 1234, FilesTotal: 5678, BytesDone: 2_100_000_000,
			BytesTotal: 8_400_000_000, SecondsLeft: 720, UpdatedAt: time.Now()}
	})
	for _, want := range []string{
		`<p id="run-progress">2.1 GB of 8.4 GB (25%), 1,234 of 5,678 files, about 12 minutes left</p>`,
		`<progress value="2100000000" max="8400000000">25%</progress>`,
		`http-equiv="refresh"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("home lacks %q:\n%s", want, body)
		}
	}
	// The total not known yet: the line, no bar.
	body = homeEnv(t, func(d *localapi.DeviceSelf) {
		d.Run.State = localapi.DeviceRunRunning
		d.Run.Progress = &localapi.RunProgress{FilesDone: 12, BytesDone: 5_000_000}
	})
	if !strings.Contains(body, `<p id="run-progress">5 MB so far, 12 files</p>`) || strings.Contains(body, "<progress") {
		t.Errorf("scanning:\n%s", body)
	}
	// Before the first progress, and when idle: neither.
	for _, st := range []string{localapi.DeviceRunRunning, localapi.DeviceRunIdle} {
		body = homeEnv(t, func(d *localapi.DeviceSelf) { d.Run.State = st })
		if strings.Contains(body, "run-progress") || strings.Contains(body, "<progress") || strings.Contains(body, "run-waiting") {
			t.Errorf("%s without progress:\n%s", st, body)
		}
	}
}

// TestDeviceHomeWaiting: waiting for the box says since when it was not
// reachable, and the page reloads by itself.
func TestDeviceHomeWaiting(t *testing.T) {
	seen := time.Now().Add(-3 * time.Hour)
	body := homeEnv(t, func(d *localapi.DeviceSelf) {
		d.Run.State = localapi.DeviceRunWaiting
		d.Run.WaitingSince = time.Now().Add(-time.Hour)
		d.Box.Connection = localapi.BoxConnecting
		d.Box.LastSeenAt = seen
	})
	for _, want := range []string{
		`<p id="run-waiting">Waiting for Home: not reachable since <time datetime="` + seen.UTC().Format(time.RFC3339),
		"The backup starts as soon as it is.</p>",
		`http-equiv="refresh"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("home lacks %q:\n%s", want, body)
		}
	}
	body = homeEnv(t, func(d *localapi.DeviceSelf) { d.Run.State = localapi.DeviceRunWaiting })
	if !strings.Contains(body, `<p id="run-waiting">Waiting for Home: it has not been reachable yet. The backup starts as soon as it is.</p>`) {
		t.Errorf("never seen:\n%s", body)
	}
}

// TestBoxSetPageProgress: a box set's page shows a running backup's
// progress line.
func TestBoxSetPageProgress(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	e.api.mu.Lock()
	e.api.status.Sets[0].Run.State = localapi.RunRunning
	e.api.status.Sets[0].Run.Operation = "backup"
	e.api.status.Sets[0].Run.Progress = &localapi.RunProgress{FilesDone: 3, FilesTotal: 4, BytesDone: 500, BytesTotal: 1000}
	e.api.mu.Unlock()
	p := b.Get("/sets/" + setID)
	if !strings.Contains(p.Body, `<p id="run-progress">500 B of 1 KB (50%), 3 of 4 files</p>`) || !strings.Contains(p.Body, `<progress value="500" max="1000">50%</progress>`) {
		t.Errorf("set page:\n%s", p.Body)
	}
}

// TestDeviceHomeAwaitingConfirm: a laptop whose box's owner has not
// confirmed it yet says so, not that the box is unreachable, with the
// warning as a banner (contracts §29.12).
func TestDeviceHomeAwaitingConfirm(t *testing.T) {
	body := homeEnv(t, func(d *localapi.DeviceSelf) {
		d.Run.State = localapi.DeviceRunWaiting
		d.Link.AwaitingConfirm = true
		d.Warnings = []localapi.Warning{{Code: "box_confirm", Message: "Waiting for Home to confirm this client. Its owner confirms it on the server."}}
	})
	if !strings.Contains(body, `<p id="run-awaiting">Waiting for Home to confirm this computer.`) || strings.Contains(body, "run-waiting") ||
		!strings.Contains(body, "<strong>Warning:</strong> Waiting for Home to confirm this client.") {
		t.Errorf("home:\n%s", body)
	}
}
