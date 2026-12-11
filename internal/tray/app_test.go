package tray

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// ---- a fake clock: time moves only when the test says

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
	resets chan time.Duration // each Reset, so the test knows the loop is idle
}

type fakeTimer struct {
	clk      *fakeClock
	c        chan time.Time
	deadline time.Time
	active   bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: now, resets: make(chan time.Duration, 100)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clk: c, c: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	t.arm(d)
	return t
}

// arm: called with the clock's lock held.
func (t *fakeTimer) arm(d time.Duration) {
	t.deadline, t.active = t.clk.now.Add(d), true
	if d <= 0 {
		t.fire()
	}
}

func (t *fakeTimer) fire() {
	t.active = false
	select {
	case t.c <- t.clk.now:
	default:
	}
}

func (t *fakeTimer) C() <-chan time.Time { return t.c }

// Stop drops a pending value too (Go 1.23 timer semantics).
func (t *fakeTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.active = false
	select {
	case <-t.c:
	default:
	}
	return was
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	was := t.Stop()
	t.clk.mu.Lock()
	t.arm(d)
	t.clk.mu.Unlock()
	t.clk.resets <- d
	return was
}

// Advance moves time on and fires the timers that are due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if t.active && !t.deadline.After(c.now) {
			t.fire()
		}
	}
}

// ---- a fake backend

type fakeBackend struct {
	mu     sync.Mutex
	models []Model
	clicks chan ItemID
	quits  int
}

func newFakeBackend() *fakeBackend { return &fakeBackend{clicks: make(chan ItemID)} }

func (b *fakeBackend) Run(ready func()) { go ready() }
func (b *fakeBackend) Apply(m Model) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.models = append(b.models, m)
}
func (b *fakeBackend) Clicks() <-chan ItemID { return b.clicks }
func (b *fakeBackend) Quit() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.quits++
}

func (b *fakeBackend) last() Model {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.models) == 0 {
		return Model{}
	}
	return b.models[len(b.models)-1]
}

func (b *fakeBackend) applied() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.models)
}

// ---- a fake autostart

type fakeAutostart struct {
	on  bool
	err error
}

func (f *fakeAutostart) Enabled() (bool, error) { return f.on, nil }
func (f *fakeAutostart) Enable() error {
	if f.err != nil {
		return f.err
	}
	f.on = true
	return nil
}
func (f *fakeAutostart) Disable() error { f.on = false; return f.err }

// ---- the harness

type harness struct {
	t       *testing.T
	api     *localapitest.Server
	clk     *fakeClock
	be      *fakeBackend
	auto    *fakeAutostart
	opened  []string
	openErr error
	logs    *bytes.Buffer
	done    chan struct{}
	cancel  context.CancelFunc
}

func deviceAPI(t *testing.T) *localapitest.Server {
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, devStatus())
	return api
}

// start runs the loop and waits for its first poll.
func start(t *testing.T, api *localapitest.Server) *harness {
	t.Helper()
	return startWith(t, api, nil, nil)
}

// startWith is start with changes to the Config (cfgMod) and to the App
// before its loop runs (appMod); either may be nil.
func startWith(t *testing.T, api *localapitest.Server, cfgMod func(*Config), appMod func(*App)) *harness {
	t.Helper()
	h := &harness{t: t, api: api, clk: newFakeClock(), be: newFakeBackend(), auto: &fakeAutostart{},
		logs: &bytes.Buffer{}, done: make(chan struct{})}
	var logMu sync.Mutex
	cfg := Config{API: api.Client(), Backend: h.be, Autostart: h.auto, Clock: h.clk, Location: zone,
		Logger: slog.New(slog.NewTextHandler(lockedWriter{&logMu, h.logs}, nil)),
		Open: func(u string) error {
			h.opened = append(h.opened, u)
			return h.openErr
		}}
	if cfgMod != nil {
		cfgMod(&cfg)
	}
	app := NewApp(cfg)
	if appMod != nil {
		appMod(app)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { app.Loop(ctx); close(h.done) }()
	t.Cleanup(func() { cancel(); <-h.done })
	h.next() // the first poll
	return h
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// next waits until the loop re-arms its timer and returns the wait.
func (h *harness) next() time.Duration {
	h.t.Helper()
	select {
	case d := <-h.clk.resets:
		return d
	case <-time.After(10 * time.Second):
		h.t.Fatal("the loop did not re-arm its timer")
	}
	return 0
}

// tick moves time by d and waits for the poll it causes.
func (h *harness) tick(d time.Duration) time.Duration {
	h.t.Helper()
	h.clk.Advance(d)
	return h.next()
}

// click chooses an item; when it acts the loop polls at once (a reset
// of 0, then the next wait).
func (h *harness) click(id ItemID) time.Duration {
	h.t.Helper()
	h.be.clicks <- id
	if d := h.next(); d != 0 {
		h.t.Fatalf("after a click the next poll is in %s, not at once", d)
	}
	return h.next()
}

// clickIgnored sends a click that must do nothing, then proves the loop
// went on by a poll.
func (h *harness) clickIgnored(id ItemID, poll time.Duration) time.Duration {
	h.t.Helper()
	h.api.ResetCalls()
	h.be.clicks <- id
	next := h.tick(poll)
	if next == 0 {
		h.t.Errorf("a click on item %d made the loop poll at once", id)
	}
	for _, c := range h.api.Calls() {
		if c.Path != "/v1/status" && c.Path != "/v1/alerts" {
			h.t.Errorf("a click on item %d sent %s %s", id, c.Method, c.Path)
		}
	}
	return next
}

// actions lists the calls that are not polls.
func (h *harness) actions() []localapitest.Call {
	var out []localapitest.Call
	for _, c := range h.api.Calls() {
		if c.Path != "/v1/status" && c.Path != "/v1/alerts" {
			out = append(out, c)
		}
	}
	return out
}

func (h *harness) notice() string {
	it := h.be.last().Items[ItemNotice]
	if !it.Visible {
		return ""
	}
	return it.Title
}

// ---- polling

func TestPollIntervals(t *testing.T) {
	api := deviceAPI(t)
	h := start(t, api)
	if m := h.be.last(); m.Items[ItemHeadline].Title != "Backups are up to date" || m.Icon != icons.OK {
		t.Fatalf("first model %+v", m.Items[ItemHeadline])
	}
	if d := h.tick(5 * time.Second); d != 5*time.Second {
		t.Errorf("client interval %s", d)
	}
	// The daemon stops: back-off 1, 2, 4, 8, 16, 30, 30.
	api.Down()
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	d := h.tick(5 * time.Second)
	for i, w := range want {
		if d != w*time.Second {
			t.Fatalf("failure %d: wait %s, want %ds", i+1, d, w)
		}
		if i == 0 {
			if m := h.be.last(); m.Icon != icons.Error || m.Items[ItemHeadline].Title != "bwfd is not running" || m.Items[ItemLast].Visible {
				t.Errorf("down: %+v", m.Items)
			}
		}
		if i < len(want)-1 {
			d = h.tick(d)
		}
	}
	// It comes back: the delay resets.
	api.Up()
	if d := h.tick(30 * time.Second); d != 5*time.Second || h.be.last().Icon != icons.OK {
		t.Errorf("after recovery: %s %v", d, h.be.last().Icon)
	}
	api.Down()
	if d := h.tick(5 * time.Second); d != time.Second {
		t.Errorf("the back-off did not reset: %s", d)
	}
	if !strings.Contains(h.logs.String(), "tray: bwfd does not answer") || strings.Count(h.logs.String(), "tray: bwfd answers") != 2 {
		t.Errorf("reachability changes not logged once each:\n%s", h.logs)
	}
}

func TestPollBox(t *testing.T) {
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, boxStatus())
	api.Set("GET /v1/alerts", 200, localapi.AlertList{Active: []localapi.Alert{{Message: "a"}}})
	h := start(t, api)
	if d := h.tick(15 * time.Second); d != 15*time.Second {
		t.Errorf("server interval %s", d)
	}
	if m := h.be.last(); m.Items[ItemHeadline].Title != "1 alert" || m.Items[ItemBackupNow].Visible || m.Items[ItemPause].Visible {
		t.Errorf("server model %+v", m.Items)
	}
	// An older daemon without alerts: unknown, the poll does not fail.
	api.SetError("GET /v1/alerts", 404, localapi.CodeUnknownAPI, "no")
	if d := h.tick(15 * time.Second); d != 15*time.Second || !strings.HasSuffix(h.be.last().Items[ItemWarnings].Title, "(alerts unknown)") {
		t.Errorf("alerts unknown: %s %q", d, h.be.last().Items[ItemWarnings].Title)
	}
	// No run or pause request is ever sent on a box, whatever is clicked.
	for _, id := range []ItemID{ItemBackupNow, ItemPause, ItemHeadline, ItemNotice} {
		h.clickIgnored(id, 15*time.Second)
	}
	// A failed status is a failed poll even if alerts answer.
	api.SetError("GET /v1/status", 500, "internal", "boom")
	if d := h.tick(15 * time.Second); d != time.Second || h.be.last().Items[ItemHeadline].Title != "bwfd does not answer" {
		t.Errorf("status 500: %s %q", d, h.be.last().Items[ItemHeadline].Title)
	}
}

// TestDownTenMinutes: a daemon that answers errors for ten simulated
// minutes gets at most 25 requests, one at a time.
func TestDownTenMinutes(t *testing.T) {
	api := deviceAPI(t)
	api.SetError("GET /v1/status", 500, "internal", "down")
	h := start(t, api)
	elapsed := time.Duration(0)
	d := time.Second
	for elapsed+d <= 10*time.Minute {
		elapsed += d
		d = h.tick(d)
	}
	if n := len(api.Calls()); n > 25 || n < 20 {
		t.Errorf("%d requests in ten minutes", n)
	}
	if api.MaxInFlight() != 1 {
		t.Errorf("%d requests at once", api.MaxInFlight())
	}
}

// TestApplyOnlyChanges: the backend gets a model only when it changed.
func TestApplyOnlyChanges(t *testing.T) {
	api := deviceAPI(t)
	h := start(t, api)
	for range 5 {
		h.tick(5 * time.Second)
	}
	if n := h.be.applied(); n != 1 {
		t.Errorf("%d models applied for one unchanged status", n)
	}
	st := devStatus()
	st.Device.Paused = true
	api.Set("GET /v1/status", 200, st)
	h.tick(5 * time.Second)
	h.tick(5 * time.Second)
	if n := h.be.applied(); n != 2 {
		t.Errorf("%d models applied after one change", n)
	}
}

// ---- actions

func TestBackupNow(t *testing.T) {
	api := deviceAPI(t)
	h := start(t, api)
	for _, c := range []struct {
		status int
		body   any
		want   string
	}{
		{200, localapi.DeviceRunInfo{State: "running"}, "Backup started."},
		{202, localapi.DeviceRunInfo{State: "waiting"}, "Home Box is not reachable now: the backup starts when it is."},
		{409, localapi.ErrorBody{Error: "conflict", Message: "a backup is already running"}, "a backup is already running"},
		{500, localapi.ErrorBody{Error: "internal", Message: "disk full"}, "Could not start the backup: disk full"},
	} {
		api.ResetCalls()
		api.Set("POST /v1/device/run", c.status, c.body)
		h.click(ItemBackupNow)
		acts := h.actions()
		if len(acts) != 1 || acts[0].Method != "POST" || acts[0].Path != "/v1/device/run" || acts[0].Body != "{}" {
			t.Errorf("%d: requests %+v", c.status, acts)
		}
		if h.notice() != c.want {
			t.Errorf("%d: notice %q", c.status, h.notice())
		}
	}
	// The daemon gone during the action.
	api.Handle("POST /v1/device/run", func(w http.ResponseWriter, r *http.Request, _ []byte) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
	})
	h.click(ItemBackupNow)
	if h.notice() != "bwfd does not answer" {
		t.Errorf("transport error: %q", h.notice())
	}
}

func TestPauseResume(t *testing.T) {
	api := deviceAPI(t)
	api.Set("PUT /v1/device", 200, localapi.DeviceSelf{})
	h := start(t, api)
	h.click(ItemPause)
	acts := h.actions()
	if len(acts) != 1 || acts[0].Method != "PUT" || acts[0].Path != "/v1/device" || acts[0].Body != `{"paused":true}` ||
		h.notice() != "Backups paused. Back up now still works." {
		t.Errorf("pause: %+v %q", acts, h.notice())
	}
	st := devStatus()
	st.Device.Paused = true
	api.Set("GET /v1/status", 200, st)
	h.tick(5 * time.Second)
	if h.be.last().Items[ItemPause].Title != "Resume backups" {
		t.Fatalf("paused: %+v", h.be.last().Items[ItemPause])
	}
	api.ResetCalls()
	h.click(ItemPause)
	acts = h.actions()
	if len(acts) != 1 || acts[0].Body != `{"paused":false}` || h.notice() != "Backups resumed." {
		t.Errorf("resume: %+v %q", acts, h.notice())
	}
	api.SetError("PUT /v1/device", 409, "conflict", "not connected")
	h.click(ItemPause)
	if h.notice() != "Could not change it: not connected" {
		t.Errorf("error: %q", h.notice())
	}
}

// TestNoticeLifetime: a notice shows until the first model derived 30 s
// after it.
func TestNoticeLifetime(t *testing.T) {
	api := deviceAPI(t)
	api.Set("POST /v1/device/run", 200, localapi.DeviceRunInfo{State: "running"})
	h := start(t, api)
	h.click(ItemBackupNow)
	for i := 0; i < 5; i++ { // 25 s
		h.tick(5 * time.Second)
		if h.notice() != "Backup started." {
			t.Fatalf("after %ds: notice %q", 5*(i+1), h.notice())
		}
	}
	h.tick(5 * time.Second)
	if h.notice() != "" {
		t.Errorf("after 30 s: notice %q", h.notice())
	}
}

// TestDisabledClicks: clicks on disabled or hidden items send nothing.
func TestDisabledClicks(t *testing.T) {
	api := deviceAPI(t)
	st := devStatus()
	st.Device.Run.State = "running" // Back up now disabled
	st.Device.Link.State = "confirm_needed"
	api.Set("GET /v1/status", 200, st)
	h := start(t, api)
	for _, id := range []ItemID{ItemBackupNow, ItemPause, ItemHeadline, ItemNotice, ItemLast, NumItems, -1} {
		h.clickIgnored(id, 5*time.Second)
	}
	// While bwfd is down nothing but Quit and Start at login works.
	api.Down()
	d := h.tick(5 * time.Second)
	for _, id := range []ItemID{ItemBackupNow, ItemPause, ItemOpen} {
		d = h.clickIgnored(id, d)
	}
}

func TestOpenBWF(t *testing.T) {
	const link = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"
	api := deviceAPI(t)
	api.Set("GET /v1/web", 200, localapi.WebStatus{Enabled: true, PasswordSet: true, Scheme: "http", Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}})
	api.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: now.Add(time.Minute)})
	h := start(t, api)
	h.click(ItemOpen)
	if len(h.opened) != 1 || h.opened[0] != link || h.notice() != "Opening bwf in your browser." {
		t.Fatalf("open: %v %q", len(h.opened), h.notice())
	}
	// The browser cannot be opened.
	h.openErr = errors.New("no desktop session")
	h.click(ItemOpen)
	if h.notice() != "Could not open a browser: no desktop session" {
		t.Errorf("no browser: %q", h.notice())
	}
	h.openErr = nil

	for _, c := range []struct {
		status    int
		code, msg string
		notice    string
	}{
		{409, localapi.CodeWebSetupNeeded, "x", "Finish setting up bwf in your browser: it asks for the setup token (bwf web token)."},
		{409, localapi.CodeWebNotLocal, "x", "Sign in with your password."},
		{404, localapi.CodeUnknownAPI, "x", "Sign in with your password (bwfd is an older version)."},
	} {
		h.opened = nil
		api.SetError("POST /v1/web/signin-link", c.status, c.code, c.msg)
		h.click(ItemOpen)
		if len(h.opened) != 1 || h.opened[0] != "http://127.0.0.1:8420/" || h.notice() != c.notice {
			t.Errorf("%s: %v %q", c.code, h.opened, h.notice())
		}
	}
	h.opened = nil
	api.SetError("POST /v1/web/signin-link", 409, localapi.CodeWebOff, "off")
	h.click(ItemOpen)
	if len(h.opened) != 0 || h.notice() != `bwf's web pages are off: bwf settings --web-listen ""` {
		t.Errorf("web_off: %v %q", h.opened, h.notice())
	}
	// Nothing logged or shown holds the link.
	m := h.be.last()
	for _, s := range []string{h.logs.String(), m.Tooltip, m.Items[ItemNotice].Title} {
		if strings.Contains(s, "SECRET") || strings.Contains(s, "token=") {
			t.Errorf("the link leaked: %q", s)
		}
	}
	if !strings.Contains(h.logs.String(), "item=\"open bwf\"") {
		t.Errorf("the action is not logged:\n%s", h.logs)
	}
}

func TestAutostartToggle(t *testing.T) {
	api := deviceAPI(t)
	h := start(t, api)
	if h.be.last().Items[ItemAutostart].Checked {
		t.Fatal("checked by default")
	}
	h.click(ItemAutostart)
	if !h.auto.on || !h.be.last().Items[ItemAutostart].Checked || h.notice() != "bwf-tray will start when you log in." {
		t.Errorf("enable: %v %q", h.auto.on, h.notice())
	}
	h.click(ItemAutostart)
	if h.auto.on || h.be.last().Items[ItemAutostart].Checked || h.notice() != "bwf-tray will no longer start when you log in." {
		t.Errorf("disable: %v %q", h.auto.on, h.notice())
	}
	h.auto.err = errors.New("read-only home")
	h.click(ItemAutostart)
	if h.auto.on || h.notice() != "Could not change it: read-only home" {
		t.Errorf("error: %v %q", h.auto.on, h.notice())
	}
	if len(h.actions()) != 0 {
		t.Errorf("start at login called the daemon: %+v", h.actions())
	}
}

// TestQuit: Quit sends nothing, ends the loop and quits the backend.
func TestQuit(t *testing.T) {
	api := deviceAPI(t)
	h := start(t, api)
	api.ResetCalls()
	h.be.clicks <- ItemQuit
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not end")
	}
	if len(api.Calls()) != 0 || h.be.quits != 1 {
		t.Errorf("quit: %d calls, %d quits", len(api.Calls()), h.be.quits)
	}
}

// TestCancel: the context's end quits the backend too.
func TestCancel(t *testing.T) {
	h := start(t, deviceAPI(t))
	h.cancel()
	<-h.done
	if h.be.quits != 1 {
		t.Errorf("%d quits", h.be.quits)
	}
}

// TestOpenSetupNotice: before an admin password, bwfd answers with a
// setup link: the tray opens it and says to choose a password (contracts
// §28.2.5). A page is sent as next; without a link, the plain address
// gets the page.
func TestOpenSetupNotice(t *testing.T) {
	const link = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"
	api := deviceAPI(t)
	api.Set("GET /v1/web", 200, localapi.WebStatus{Enabled: true, Scheme: "http", Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}})
	api.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: now.Add(time.Minute), Setup: true})
	h := start(t, api)
	h.click(ItemOpen)
	if len(h.opened) != 1 || h.opened[0] != link || h.notice() != "Choose a password for bwf in your browser." {
		t.Fatalf("setup link: %v %q", len(h.opened), h.notice())
	}
	for _, c := range api.Calls() {
		if c.Path == "/v1/web/signin-link" && strings.TrimSpace(c.Body) != "{}" {
			t.Errorf("Open bwf sent %q, want {}", c.Body)
		}
	}
	if strings.Contains(h.logs.String(), "SECRET") {
		t.Error("the link leaked into the log")
	}

	// openPage (an App without its loop): next is sent; the fallback
	// opens the address plus the page.
	var opened []string
	app := NewApp(Config{API: api.Client(), Backend: newFakeBackend(), Autostart: &fakeAutostart{}, Clock: newFakeClock(), Location: zone,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Open:   func(u string) error { opened = append(opened, u); return nil }})
	api.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: now.Add(time.Minute)})
	if n := app.openPage(context.Background(), "/snapshots"); n != "Opening bwf in your browser." || len(opened) != 1 {
		t.Fatalf("openPage: %q %v", n, len(opened))
	}
	calls := api.Calls()
	if last := calls[len(calls)-1]; strings.TrimSpace(last.Body) != `{"next":"/snapshots"}` {
		t.Errorf("openPage sent %q", last.Body)
	}
	opened = nil
	api.SetError("POST /v1/web/signin-link", 409, localapi.CodeWebNotLocal, "x")
	n := app.openPage(context.Background(), "/snapshots")
	if len(opened) != 1 || opened[0] != "http://127.0.0.1:8420/snapshots" {
		t.Errorf("fallback with a page: %v", opened)
	}
	// web_not_local with no password yet: the page asks for the token.
	if n != "Finish setting up bwf in your browser: it asks for the setup token (bwf web token)." {
		t.Errorf("web_not_local in S0: %q", n)
	}
}

// TestOpenSetupFlag: with Config.OpenSetup (bwf-tray --open-setup, run by
// the Windows installers) the tray opens bwf in the browser once, at the
// first answer from bwfd, and only while the first-run setup is not
// complete; a status-only account, a finished setup or an error opens
// nothing.
func TestOpenSetupFlag(t *testing.T) {
	const link = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"
	web := func(api *localapitest.Server, complete bool) {
		api.Set("GET /v1/web", 200, localapi.WebStatus{Enabled: true, Scheme: "http", SetupComplete: complete, PasswordSet: complete,
			Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}})
		api.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: now.Add(time.Minute), Setup: !complete})
	}
	on := func(c *Config) { c.OpenSetup = true }
	webCalls := func(api *localapitest.Server) (n int) {
		for _, c := range api.Calls() {
			if strings.HasPrefix(c.Path, "/v1/web") {
				n++
			}
		}
		return n
	}

	t.Run("first run", func(t *testing.T) {
		api := deviceAPI(t)
		web(api, false)
		api.SetError("GET /v1/status", 500, "internal", "not yet")
		h := startWith(t, api, on, nil)
		if len(h.opened) != 0 || webCalls(api) != 0 {
			t.Fatalf("opened %d, %d web calls before bwfd answered", len(h.opened), webCalls(api))
		}
		api.Set("GET /v1/status", 200, devStatus())
		h.tick(backoff[0])
		if len(h.opened) != 1 || h.opened[0] != link || h.notice() != "Choose a password for bwf in your browser." {
			t.Fatalf("opened %v, notice %q", len(h.opened), h.notice())
		}
		h.tick(devicePoll)
		h.tick(devicePoll)
		if len(h.opened) != 1 {
			t.Errorf("opened %d times", len(h.opened))
		}
		if strings.Contains(h.logs.String(), "SECRET") {
			t.Error("the link leaked into the log")
		}
	})
	t.Run("setup complete", func(t *testing.T) {
		api := deviceAPI(t)
		web(api, true)
		h := startWith(t, api, on, nil)
		h.tick(devicePoll)
		if len(h.opened) != 0 {
			t.Errorf("opened %d", len(h.opened))
		}
		for _, c := range api.Calls() {
			if c.Path == "/v1/web/signin-link" {
				t.Error("minted a link for a finished setup")
			}
		}
	})
	t.Run("not asked", func(t *testing.T) {
		api := deviceAPI(t)
		web(api, false)
		h := start(t, api)
		h.tick(devicePoll)
		if len(h.opened) != 0 || webCalls(api) != 0 {
			t.Errorf("opened %d, %d web calls", len(h.opened), webCalls(api))
		}
	})
	t.Run("status only", func(t *testing.T) {
		api := deviceAPI(t)
		web(api, false)
		h := startWith(t, api, func(c *Config) { c.OpenSetup, c.StatusOnly = true, true }, nil)
		h.tick(devicePoll)
		if len(h.opened) != 0 || webCalls(api) != 0 {
			t.Errorf("opened %d, %d web calls", len(h.opened), webCalls(api))
		}
	})
	t.Run("web error", func(t *testing.T) {
		api := deviceAPI(t)
		web(api, false)
		api.SetError("GET /v1/web", 403, localapi.CodeAdminOnly, localapi.AdminOnlyText)
		h := startWith(t, api, on, nil)
		h.tick(devicePoll)
		if len(h.opened) != 0 || h.notice() != "" {
			t.Errorf("opened %d, notice %q", len(h.opened), h.notice())
		}
	})
}
