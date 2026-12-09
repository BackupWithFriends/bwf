package tray

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// Notifications (contracts §28.6).

// notifyDev is an active device with folders and a box key, last backed
// up an hour before now.
func notifyDev() *localapi.Status {
	st := devStatus()
	st.Device.Sources = []string{"/home/u/Documents"}
	st.Device.Box.PublicKey = "K1"
	return st
}

// checkTexts: the limits and the first letter of §28.6.1.
func checkTexts(t *testing.T, what string, notes []Notification) {
	t.Helper()
	for _, n := range notes {
		if utf8.RuneCountInString(n.Title) > maxNotifyTitle || utf8.RuneCountInString(n.Body) > maxNotifyBody {
			t.Errorf("%s: too long: %q / %q", what, n.Title, n.Body)
		}
		for _, s := range []string{n.Title, n.Body} {
			if r, _ := utf8.DecodeRuneInString(s); !unicode.IsLetter(r) {
				t.Errorf("%s: %q does not start with a letter", what, s)
			}
		}
	}
}

func TestDecide(t *testing.T) {
	day := 24 * time.Hour
	on := DefaultNotifySettings()
	off := NotifySettings{On: false, AfterDays: 3}
	type step struct {
		after time.Duration // since the previous step
		mut   func(d *localapi.DeviceSelf, now time.Time)
		set   *NotifySettings // nil: the case's
		want  []NotifyKind
		title string // of the first notification, when not ""
		body  string // of the first notification, when not ""
		check func(t *testing.T, m NotifyMemory)
	}
	noBackup := func(d *localapi.DeviceSelf, _ time.Time) { d.Run.LastSuccessAt = time.Time{} }
	failing := func(msg string) func(*localapi.DeviceSelf, time.Time) {
		return func(d *localapi.DeviceSelf, now time.Time) {
			d.Run.LastError = msg
			d.Run.LastSuccessAt = now.Add(-time.Hour)
		}
	}
	fresh := func(d *localapi.DeviceSelf, now time.Time) { d.Run.LastSuccessAt = now.Add(-time.Hour) }
	since := func(t0 time.Time) func(*localapi.DeviceSelf, time.Time) {
		return func(d *localapi.DeviceSelf, _ time.Time) { d.Run.LastSuccessAt = t0 }
	}
	revoked := func(key string) func(*localapi.DeviceSelf, time.Time) {
		return func(d *localapi.DeviceSelf, now time.Time) {
			d.Link.State, d.Box.PublicKey, d.Run.LastSuccessAt = "revoked", key, now.Add(-time.Hour)
		}
	}
	active := func(key string) func(*localapi.DeviceSelf, time.Time) {
		return func(d *localapi.DeviceSelf, now time.Time) {
			d.Box.PublicKey, d.Run.LastSuccessAt = key, now.Add(-time.Hour)
		}
	}
	told := NotifyMemory{FirstBackupDone: true}
	t0 := now.Add(-day)
	for _, c := range []struct {
		name     string
		set      NotifySettings
		mem      NotifyMemory
		baseline bool
		steps    []step
	}{
		{"first backup once", on, NotifyMemory{}, false, []step{
			{mut: noBackup},
			{after: time.Hour, mut: fresh, want: []NotifyKind{NotifyFirstBackup},
				title: "First backup done", body: "Your files are now backed up to Home Box."},
			{after: time.Hour, mut: fresh},
		}},
		{"failure streak once, cleared, again", on, told, false, []step{
			{mut: failing("disk full"), want: []NotifyKind{NotifyFailed}, title: "Backup failed",
				body: "The backup to Home Box failed: disk full. Open bwf to see why."},
			{after: time.Hour, mut: failing("disk still full")},
			{after: time.Hour, mut: fresh, check: func(t *testing.T, m NotifyMemory) {
				if m.InFailure {
					t.Error("the streak is not cleared")
				}
			}},
			{after: time.Hour, mut: failing("disk full\nagain"), want: []NotifyKind{NotifyFailed},
				body: "The backup to Home Box failed: disk full again. Open bwf to see why."},
		}},
		{"unavailable", on, told, false, []step{
			{mut: func(d *localapi.DeviceSelf, _ time.Time) {
				d.Run.State, d.Run.LastError = "unavailable", "restic is missing"
			}, want: []NotifyKind{NotifyFailed}, body: "bwf cannot back up: restic is missing. Open bwf to see why."},
		}},
		{"old after 3 days, once per base, again after a new backup", on, told, false, []step{
			{mut: since(t0)},
			{after: 2*day - time.Minute, mut: since(t0)},
			{after: time.Minute, mut: since(t0), want: []NotifyKind{NotifyOld}, title: "No backup for 3 days",
				body: "Nothing was backed up to Home Box since Tuesday at 15:04. Open bwf to check."},
			{after: day, mut: since(t0)},
			{after: time.Hour, mut: since(t0.Add(4*day + time.Hour))},
			{after: 3 * day, mut: since(t0.Add(4*day + time.Hour)), want: []NotifyKind{NotifyOld}, title: "No backup for 3 days"},
			{after: 30 * day, mut: since(t0.Add(4*day + time.Hour))},
		}},
		{"never backed up: the base is ActiveSince", on, NotifyMemory{}, false, []step{
			{mut: noBackup, check: func(t *testing.T, m NotifyMemory) {
				if !m.ActiveSince.Equal(now) {
					t.Errorf("active since %v", m.ActiveSince)
				}
			}},
			{after: 3 * day, mut: noBackup, want: []NotifyKind{NotifyOld}, title: "No backup for 3 days",
				body: "Nothing has been backed up to Home Box yet. Open bwf to check."},
			{after: day, mut: noBackup},
		}},
		{"no folders yet: not old", on, NotifyMemory{}, false, []step{
			{mut: func(d *localapi.DeviceSelf, _ time.Time) { d.Sources = nil; d.Run.LastSuccessAt = time.Time{} }},
			{after: 10 * day, mut: func(d *localapi.DeviceSelf, _ time.Time) { d.Sources = nil; d.Run.LastSuccessAt = time.Time{} }},
		}},
		{"paused: none", on, told, false, []step{
			{mut: func(d *localapi.DeviceSelf, _ time.Time) { d.Paused = true; d.Run.LastSuccessAt = now.Add(-10 * day) },
				check: func(t *testing.T, m NotifyMemory) {
					if !m.ActiveSince.IsZero() {
						t.Error("ActiveSince set while paused")
					}
				}},
			{after: 10 * day, mut: func(d *localapi.DeviceSelf, _ time.Time) { d.Paused = true }},
		}},
		{"revoked once, then a new server's", on, told, false, []step{
			{mut: revoked("K1"), want: []NotifyKind{NotifyRevoked}, title: "Removed from Home Box",
				body: "This computer no longer backs up to Home Box. Open bwf to see what to do."},
			{after: time.Hour, mut: revoked("K1")},
			{after: time.Hour, mut: active("K2")},
			{after: time.Hour, mut: revoked("K2"), want: []NotifyKind{NotifyRevoked}},
			{after: time.Hour, mut: revoked("K2")},
		}},
		{"revoked without a key: once", on, told, false, []step{
			{mut: revoked(""), want: []NotifyKind{NotifyRevoked}},
			{after: time.Hour, mut: revoked("")},
		}},
		{"off: memory updated, nothing returned", off, NotifyMemory{}, false, []step{
			{mut: failing("disk full"), check: func(t *testing.T, m NotifyMemory) {
				if !m.FirstBackupDone || !m.InFailure {
					t.Errorf("memory not updated: %+v", m)
				}
			}},
			{after: time.Hour, mut: failing("disk full"), set: &on}, // turned on: no replay
		}},
		{"baseline: memory from the status, nothing returned", on, NotifyMemory{}, true, []step{
			{mut: func(d *localapi.DeviceSelf, _ time.Time) {
				d.Run.LastSuccessAt, d.Run.LastError = now.Add(-10*day), "disk full"
			}, check: func(t *testing.T, m NotifyMemory) {
				if !m.FirstBackupDone || !m.InFailure || !m.OldNotifiedFor.Equal(now.Add(-10*day)) {
					t.Errorf("memory %+v", m)
				}
			}},
			{after: time.Hour, mut: func(d *localapi.DeviceSelf, _ time.Time) {
				d.Run.LastSuccessAt, d.Run.LastError = now.Add(-10*day), "disk full"
			}},
		}},
	} {
		mem, at := c.mem, now
		for i, s := range c.steps {
			at = at.Add(s.after)
			st := notifyDev()
			if s.mut != nil {
				s.mut(st.Device, at)
			}
			set := c.set
			if s.set != nil {
				set = *s.set
			}
			var got []Notification
			got, mem = Decide(st, at, zone, set, mem, c.baseline && i == 0)
			var kinds []NotifyKind
			for _, n := range got {
				kinds = append(kinds, n.Kind)
			}
			if strings.Join(kindStrings(kinds), ",") != strings.Join(kindStrings(s.want), ",") {
				t.Errorf("%s, step %d: %v, want %v", c.name, i, kinds, s.want)
				continue
			}
			checkTexts(t, c.name, got)
			if len(got) > 0 && s.title != "" && got[0].Title != s.title {
				t.Errorf("%s, step %d: title %q, want %q", c.name, i, got[0].Title, s.title)
			}
			if len(got) > 0 && s.body != "" && got[0].Body != s.body {
				t.Errorf("%s, step %d: body %q, want %q", c.name, i, got[0].Body, s.body)
			}
			if s.check != nil {
				s.check(t, mem)
			}
		}
	}

	// Not a device: nothing, the memory unchanged.
	mem := NotifyMemory{InFailure: true}
	if got, m := Decide(&localapi.Status{Role: "box"}, now, zone, on, mem, false); got != nil || !m.Equal(mem) {
		t.Errorf("server: %v %+v", got, m)
	}
	// Long texts from the daemon are cleaned and cut.
	st := notifyDev()
	st.Device.Link.BoxName = strings.Repeat("‮Very long server name ", 5)
	st.Device.Run.LastError = "-" + strings.Repeat("restic said\tno ", 30)
	got, _ := Decide(st, now, zone, on, told, false)
	checkTexts(t, "long", got)
	if len(got) != 1 || !strings.HasSuffix(got[0].Body, "…") || strings.ContainsAny(got[0].Body, "\t‮") {
		t.Errorf("long: %+v", got)
	}
	st.Device.Link.State = "revoked"
	got, _ = Decide(st, now, zone, on, told, false)
	checkTexts(t, "long revoked", got)
	if len(got) != 2 || got[1].Kind != NotifyRevoked || !strings.HasSuffix(got[1].Title, "…") {
		t.Errorf("long revoked: %+v", got)
	}
}

// slogTo is a text logger writing to w.
func slogTo(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }

func kindStrings(k []NotifyKind) []string {
	var out []string
	for _, x := range k {
		out = append(out, string(x))
	}
	return out
}

// ---- the App with a notifier

// fakeNotifier records notifications; with block set, Notify signals
// entered and waits until block is closed.
type fakeNotifier struct {
	mu      sync.Mutex
	got     []string // "title|body"
	err     error
	shown   chan string
	entered chan struct{}
	block   chan struct{}
}

func newFakeNotifier() *fakeNotifier {
	return &fakeNotifier{shown: make(chan string, 16), entered: make(chan struct{}, 16)}
}

func (f *fakeNotifier) Notify(title, body string) error {
	if f.block != nil {
		f.entered <- struct{}{}
		<-f.block
	}
	f.mu.Lock()
	f.got = append(f.got, title+"|"+body)
	err := f.err
	f.mu.Unlock()
	f.shown <- title + "|" + body
	return err
}

func (f *fakeNotifier) wait(t *testing.T) string {
	t.Helper()
	select {
	case s := <-f.shown:
		return s
	case <-time.After(10 * time.Second):
		t.Fatal("no notification shown")
	}
	return ""
}

// notifyApp starts an App with a notifier and a settings file.
func notifyApp(t *testing.T, api *localapitest.Server, n Notifier, path string, appMod func(*App)) *harness {
	t.Helper()
	return startWith(t, api, func(c *Config) { c.Notifier, c.SettingsPath = n, path }, appMod)
}

// notified counts the notifications the log says were queued.
func notified(h *harness) int { return strings.Count(h.logs.String(), `msg="tray: notification"`) }

func TestNotifyMemoryAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bwf", "tray-x.json")
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, notifyDev())
	fn := newFakeNotifier()
	h := notifyApp(t, api, fn, path, nil)
	if notified(h) != 0 {
		t.Fatalf("the baseline notified:\n%s", h.logs)
	}
	failing := notifyDev()
	failing.Device.Run.LastError = "disk full"
	api.Set("GET /v1/status", 200, failing)
	h.tick(devicePoll)
	if got := fn.wait(t); got != "Backup failed|The backup to Home Box failed: disk full. Open bwf to see why." {
		t.Errorf("shown %q", got)
	}
	h.cancel()
	<-h.done
	s, err := ReadSettings(path)
	if err != nil || s.Memory == nil || !s.Memory.InFailure || !s.Memory.FirstBackupDone {
		t.Fatalf("saved %+v %v", s, err)
	}

	// A second tray on the same file does not tell it again, and tells
	// the next streak.
	fn2 := newFakeNotifier()
	h2 := notifyApp(t, api, fn2, path, nil)
	h2.tick(devicePoll)
	if notified(h2) != 0 {
		t.Fatalf("the second tray repeated it:\n%s", h2.logs)
	}
	api.Set("GET /v1/status", 200, notifyDev())
	h2.tick(devicePoll)
	api.Set("GET /v1/status", 200, failing)
	h2.tick(devicePoll)
	if got := fn2.wait(t); !strings.HasPrefix(got, "Backup failed|") {
		t.Errorf("the next streak: %q", got)
	}
}

func TestNotifyFlagsKeepBaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bwf", "tray-x.json")
	if err := UpdateSettings(path, func(n *NotifySettings) { n.AfterDays = 5 }); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadSettings(path); err != nil || s.Memory != nil || s.Notify.AfterDays != 5 || !s.Notify.On {
		t.Fatalf("flags wrote %+v %v", s, err)
	}
	old := notifyDev()
	old.Device.Run.LastSuccessAt = now.Add(-30 * 24 * time.Hour)
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, old)
	h := notifyApp(t, api, newFakeNotifier(), path, nil)
	h.tick(devicePoll)
	if notified(h) != 0 {
		t.Fatalf("a tray after the flags notified old news:\n%s", h.logs)
	}
	s, err := ReadSettings(path)
	if err != nil || s.Memory == nil || s.Notify.AfterDays != 5 || !s.Memory.FirstBackupDone {
		t.Errorf("after the tray: %+v %v", s, err)
	}
}

func TestNotifyQueueFull(t *testing.T) {
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, notifyDev())
	fn := newFakeNotifier()
	fn.block = make(chan struct{})
	var app *App
	h := notifyApp(t, api, fn, "", func(a *App) { app = a })
	t.Cleanup(func() { close(fn.block) })
	failing := notifyDev()
	failing.Device.Run.LastError = "disk full"
	api.Set("GET /v1/status", 200, failing)
	h.tick(devicePoll)
	select {
	case <-fn.entered: // the notifier holds the first one
	case <-time.After(10 * time.Second):
		t.Fatal("the notifier was not called")
	}
	for i := 0; i < notifyQueue+1; i++ {
		app.enqueue(Notification{Kind: NotifyOld, Title: "No backup", Body: "secret body"})
	}
	if c := strings.Count(h.logs.String(), "a notification was dropped"); c != 1 || !strings.Contains(h.logs.String(), "kind=backup_old") {
		t.Errorf("%d dropped:\n%s", c, h.logs)
	}
	// The loop goes on.
	if d := h.tick(devicePoll); d != devicePoll {
		t.Errorf("next poll in %s", d)
	}
	if strings.Contains(h.logs.String(), "secret body") {
		t.Error("a body was logged")
	}
}

func TestNotifyFailureLogged(t *testing.T) {
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, notifyDev())
	fn := newFakeNotifier()
	fn.err = errors.New("no notification service")
	var app *App
	h := notifyApp(t, api, fn, "", func(a *App) { app = a })
	for i := 0; i < 3; i++ {
		app.enqueue(Notification{Kind: NotifyFailed, Title: "Backup failed", Body: "the body"})
		fn.wait(t)
	}
	// The Warn line is written after Notify returns.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(h.logs.String(), "cannot show a notification") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	logs := h.logs.String()
	if c := strings.Count(logs, "cannot show a notification"); c != 1 || !strings.Contains(logs, "no notification service") ||
		strings.Contains(logs, "the body") {
		t.Errorf("%d lines:\n%s", c, logs)
	}
}

func TestNotifyItem(t *testing.T) {
	// The model: only with a notifier and a device role.
	nr := &localapi.NotRunningError{SocketPath: "/run/bwfd.sock"}
	for _, c := range []struct {
		name string
		in   Input
		want bool
	}{
		{"device", Input{Status: notifyDev(), Role: roleDevice, Notifier: true, NotifyOn: true}, true},
		{"client, no notifier", Input{Status: notifyDev(), Role: roleDevice}, false},
		{"client unreachable", Input{Err: nr, Role: roleDevice, Notifier: true}, true},
		{"box", Input{Status: &localapi.Status{Role: "box"}, Role: "box", Notifier: true}, false},
		{"no role yet", Input{Err: nr, Notifier: true}, false},
	} {
		c.in.Now, c.in.Loc = now, zone
		it := Derive(c.in).Items[ItemNotify]
		if it.Visible != c.want || (c.want && (!it.Enabled || it.Title != "Notifications" || it.Checked != c.in.NotifyOn)) {
			t.Errorf("%s: %+v", c.name, it)
		}
	}

	// Without a notifier the item is hidden and clicks do nothing.
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, notifyDev())
	h := start(t, api)
	if h.be.last().Items[ItemNotify].Visible {
		t.Error("shown without a notifier")
	}
	h.clickIgnored(ItemNotify, devicePoll)
	h.cancel()
	<-h.done

	// With one: checked by default; a click toggles and saves.
	path := filepath.Join(t.TempDir(), "bwf", "tray-x.json")
	h = notifyApp(t, api, newFakeNotifier(), path, nil)
	if it := h.be.last().Items[ItemNotify]; !it.Visible || !it.Enabled || !it.Checked {
		t.Fatalf("item %+v", it)
	}
	h.click(ItemNotify)
	if h.be.last().Items[ItemNotify].Checked || h.notice() != "Notifications off." {
		t.Errorf("off: %q", h.notice())
	}
	if s, err := ReadSettings(path); err != nil || s.Notify.On {
		t.Errorf("saved %+v %v", s, err)
	}
	h.click(ItemNotify)
	if !h.be.last().Items[ItemNotify].Checked || h.notice() != "Notifications on." {
		t.Errorf("on: %q", h.notice())
	}
	if s, err := ReadSettings(path); err != nil || !s.Notify.On || s.Memory == nil {
		t.Errorf("saved %+v %v", s, err)
	}
	if !strings.Contains(h.logs.String(), `item=notifications`) {
		t.Errorf("the action is not logged:\n%s", h.logs)
	}
	// A file the tray may not write: the click fails, nothing changes.
	if err := os.WriteFile(path, []byte(`{"version": 2, "notifications": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.click(ItemNotify)
	if !h.be.last().Items[ItemNotify].Checked || !strings.HasPrefix(h.notice(), "Could not change it: ") {
		t.Errorf("unusable: %q %+v", h.notice(), h.be.last().Items[ItemNotify])
	}
	if b, _ := os.ReadFile(path); string(b) != `{"version": 2, "notifications": false}` {
		t.Errorf("a newer file was overwritten: %s", b)
	}
	if len(h.actions()) != 0 {
		t.Errorf("the checkbox called the daemon: %+v", h.actions())
	}
}

// TestNotifyReloadWhileDown: the flags' change shows at the next poll,
// also while bwfd does not answer.
func TestNotifyReloadWhileDown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bwf", "tray-x.json")
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, notifyDev())
	h := notifyApp(t, api, newFakeNotifier(), path, nil)
	if !h.be.last().Items[ItemNotify].Checked {
		t.Fatal("not checked")
	}
	api.Down()
	h.tick(devicePoll)
	if err := UpdateSettings(path, func(n *NotifySettings) { n.On = false }); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	os.Chtimes(path, later, later)
	h.tick(time.Minute)
	if it := h.be.last().Items[ItemNotify]; !it.Visible || it.Checked {
		t.Errorf("while down: %+v", it)
	}
}

func TestSettingsFile(t *testing.T) {
	cfg := t.TempDir()
	p := SettingsPath(cfg, "/run/user/1000/bwf/bwfd.sock")
	lock := LockPath(cfg, "/run/user/1000/bwf/bwfd.sock")
	if filepath.Dir(p) != filepath.Join(cfg, "bwf") || strings.TrimSuffix(filepath.Base(p), ".json") != strings.TrimSuffix(filepath.Base(lock), ".lock") {
		t.Errorf("path %s (lock %s)", p, lock)
	}

	// Missing: the defaults, no memory.
	if s, err := ReadSettings(p); err != nil || s.Notify != DefaultNotifySettings() || s.Memory != nil {
		t.Errorf("missing: %+v %v", s, err)
	}

	// Written by the store: modes, atomic (no temporary file left), only
	// when changed.
	var logs strings.Builder
	st := newSettingsStore(p, slogTo(&logs))
	st.load()
	st.setMemory(NotifyMemory{}) // a baseline with nothing in it still writes "memory"
	if s, err := ReadSettings(p); err != nil || s.Memory == nil {
		t.Fatalf("empty memory: %+v %v", s, err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Dir(p)); fi.Mode().Perm() != 0o700 {
			t.Errorf("directory mode %v", fi.Mode())
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("file mode %v", fi.Mode())
		}
	}
	if ents, _ := os.ReadDir(filepath.Dir(p)); len(ents) != 1 {
		t.Errorf("files left: %v", ents)
	}
	oldTime := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(p, oldTime, oldTime)
	st.stamp = stampOf(p)
	st.setMemory(NotifyMemory{})
	if err := st.setNotify(st.cur.Notify); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(oldTime) {
		t.Error("the same content was written again")
	}
	mem := NotifyMemory{FirstBackupDone: true, ActiveSince: time.Date(2025, 12, 3, 15, 4, 0, 0, zone), RevokedNotifiedKey: "K1"}
	st.setMemory(mem)
	if s, err := ReadSettings(p); err != nil || s.Memory == nil || !s.Memory.Equal(mem) {
		t.Errorf("memory round trip: %+v %v", s, err)
	}

	// Reload on change: the flags' settings, the tray's own memory.
	if err := UpdateSettings(p, func(n *NotifySettings) { n.On, n.AfterDays = false, 7 }); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, oldTime.Add(time.Minute), oldTime.Add(time.Minute))
	st.reload()
	if st.cur.Notify != (NotifySettings{On: false, AfterDays: 7}) || st.cur.Memory == nil || !st.cur.Memory.Equal(mem) {
		t.Errorf("reload: %+v", st.cur)
	}

	// Unknown keys and values out of range.
	for _, c := range []struct {
		text string
		want NotifySettings
		mem  bool
	}{
		{`{"version":1,"notifications":false,"notify_after_days":10,"future":[1],"memory":{"in_failure":true,"x":1}}`, NotifySettings{false, 10}, true},
		{`{"version":1,"notify_after_days":0}`, NotifySettings{true, 3}, false},
		{`{"version":1,"notify_after_days":366}`, NotifySettings{true, 3}, false},
		{`{"version":1,"notify_after_days":"5","notifications":"no"}`, NotifySettings{true, 3}, false},
		{`{"version":1,"notify_after_days":365,"memory":null}`, NotifySettings{true, 365}, false},
	} {
		s, err := decodeSettings([]byte(c.text))
		if err != nil || s.Notify != c.want || (s.Memory != nil) != c.mem {
			t.Errorf("%s: %+v %v", c.text, s, err)
		}
	}

	// Bad JSON and another version: the defaults, one Warn line, never
	// written (by the store or the flags).
	for _, text := range []string{`{"version":1,`, `[1]`, `{"version":2,"notifications":false}`, `{"notifications":false}`} {
		os.WriteFile(p, []byte(text), 0o600)
		logs.Reset()
		st := newSettingsStore(p, slogTo(&logs))
		st.load()
		if st.cur.Notify != DefaultNotifySettings() || st.cur.Memory != nil || strings.Count(logs.String(), "level=WARN") != 1 {
			t.Errorf("%s: %+v\n%s", text, st.cur, logs.String())
		}
		st.setMemory(NotifyMemory{InFailure: true})
		if err := st.setNotify(NotifySettings{On: false, AfterDays: 3}); err == nil {
			t.Errorf("%s: the checkbox wrote it", text)
		}
		if err := UpdateSettings(p, func(n *NotifySettings) { n.On = false }); !errors.Is(err, ErrSettingsUnusable) {
			t.Errorf("%s: the flags: %v", text, err)
		}
		if b, _ := os.ReadFile(p); string(b) != text {
			t.Errorf("%s: overwritten with %s", text, b)
		}
		if strings.Count(logs.String(), "level=WARN") != 1 {
			t.Errorf("%s: more Warn lines:\n%s", text, logs.String())
		}
	}
}
