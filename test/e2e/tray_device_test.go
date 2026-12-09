package e2e

// bwf-tray's logic against real daemons (contracts §26.14.2, E2E):
// internal/tray with a fake backend (no real tray can be driven
// headless) and a fake browser opener, talking to a device's or a box's
// real local API socket with the real clock.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray"
	"github.com/backupwithfriends/bwf/internal/tray/icons"
)

// trayRun is a running tray.App with a fake backend.
type trayRun struct {
	t      *testing.T
	mu     sync.Mutex
	models []tray.Model
	clicks chan tray.ItemID
	opened []string
	logs   *syncBuffer
	done   chan struct{}
}

func (r *trayRun) Run(ready func()) { go ready() }
func (r *trayRun) Apply(m tray.Model) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.models = append(r.models, m)
}
func (r *trayRun) Clicks() <-chan tray.ItemID { return r.clicks }
func (r *trayRun) Quit()                      {}

// noAutostart keeps the tests away from the real start-at-login entry.
type noAutostart struct{}

func (noAutostart) Enabled() (bool, error) { return false, nil }
func (noAutostart) Enable() error          { return fmt.Errorf("not in tests") }
func (noAutostart) Disable() error         { return nil }

// startTray runs the tray's loop against b's socket until the test ends.
func startTray(t *testing.T, b *box) *trayRun {
	t.Helper()
	r := &trayRun{t: t, clicks: make(chan tray.ItemID), logs: &syncBuffer{}, done: make(chan struct{})}
	app := tray.NewApp(tray.Config{
		API:       localapi.NewClient(b.socket),
		Backend:   r,
		Autostart: noAutostart{},
		Open: func(u string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.opened = append(r.opened, u)
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(r.logs, nil)),
	})
	c, cancel := context.WithCancel(context.Background())
	go func() { defer close(r.done); app.Loop(c) }()
	t.Cleanup(func() { cancel(); <-r.done })
	return r
}

func (r *trayRun) last() tray.Model {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.models) == 0 {
		return tray.Model{}
	}
	return r.models[len(r.models)-1]
}

// wait waits until the shown model satisfies cond ("" when it does).
func (r *trayRun) wait(budget time.Duration, what string, cond func(m tray.Model) string) tray.Model {
	r.t.Helper()
	var m tray.Model
	waitFor(r.t, budget, what, func() string {
		m = r.last()
		if why := cond(m); why != "" {
			return fmt.Sprintf("%s; model %s", why, describe(m))
		}
		return ""
	})
	return m
}

// click chooses an item, as a person does from the menu.
func (r *trayRun) click(id tray.ItemID) {
	r.t.Helper()
	select {
	case r.clicks <- id:
	case <-time.After(30 * time.Second):
		r.t.Fatalf("the tray did not take a click")
	}
}

func (r *trayRun) openedURLs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.opened...)
}

// describe is a model as text, for failure messages.
func describe(m tray.Model) string {
	var parts []string
	for i, it := range m.Items {
		if it.Visible {
			parts = append(parts, fmt.Sprintf("%d:%q(enabled=%v)", i, it.Title, it.Enabled))
		}
	}
	return fmt.Sprintf("icon=%s %s", m.Icon, strings.Join(parts, " "))
}

func title(m tray.Model, id tray.ItemID) string {
	if !m.Items[id].Visible {
		return ""
	}
	return m.Items[id].Title
}

// TestTrayDevice: a real box and an enrolled device; the tray shows the
// device, backs up, pauses and resumes, opens the device's pages signed
// in with a one-time link, and follows the daemon going away and coming
// back.
func TestTrayDevice(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	home := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", true, nil)
	_, _ = w.uiSetup(d) // a password, so that "Open bwf" can sign in
	enrolDevice(t, home, d, "Laptop A", nil)
	src := filepath.Join(t.TempDir(), "docs")
	os.MkdirAll(src, 0o700)
	os.WriteFile(filepath.Join(src, "notes.txt"), bytes.Repeat([]byte("tray e2e "), 50000), 0o600)
	d.setDeviceSources(src)

	r := startTray(t, d)
	m := r.wait(60*time.Second, "the device's first model", func(m tray.Model) string {
		if c := title(m, tray.ItemConn); !strings.HasSuffix(c, ": connected") {
			return "not connected: " + c
		}
		if h := title(m, tray.ItemHeadline); h != "No backup yet" {
			return "headline " + h
		}
		return ""
	})
	if m.Icon != icons.OK || !m.Items[tray.ItemBackupNow].Enabled || title(m, tray.ItemPause) != "Pause backups" || title(m, tray.ItemLast) != "Last backup: never" {
		t.Errorf("first model: %s", describe(m))
	}
	// Enrolled, with folders (from the status's sources): Restore files…,
	// no Choose folders… or Connect to a server… (contracts §28.4.1).
	if title(m, tray.ItemRestore) != "Restore files…" || !m.Items[tray.ItemRestore].Enabled || m.Items[tray.ItemFolders].Visible || m.Items[tray.ItemConnect].Visible {
		t.Errorf("page items: %s", describe(m))
	}

	// --- Back up now: busy, then ok with today's backup.
	r.click(tray.ItemBackupNow)
	r.wait(3*time.Minute, "the backup to end", func(m tray.Model) string {
		if l := title(m, tray.ItemLast); !strings.HasPrefix(l, "Last backup: today at") || m.Icon != icons.OK {
			return "last " + l
		}
		return ""
	})
	// "Backing up now", or "Backing up: N of M" once restic reported
	// progress (contracts §28.5.5).
	sawBusy, sawNotice := false, false
	r.mu.Lock()
	for _, m := range r.models {
		sawBusy = sawBusy || (m.Icon == icons.Busy && strings.HasPrefix(m.Items[tray.ItemHeadline].Title, "Backing up"))
		sawNotice = sawNotice || m.Items[tray.ItemNotice].Title == "Backup started."
	}
	r.mu.Unlock()
	if !sawBusy || !sawNotice {
		t.Errorf("no busy model (%v) or no notice (%v) during the backup", sawBusy, sawNotice)
	}
	if got := jtime(d.deviceRun(), "last_success_at"); got.IsZero() {
		t.Error("the daemon has no successful run")
	}

	// --- Pause and resume, read back from the daemon.
	r.click(tray.ItemPause)
	r.wait(30*time.Second, "paused", func(m tray.Model) string {
		if title(m, tray.ItemPause) != "Resume backups" || title(m, tray.ItemHeadline) != "Backups paused" {
			return "not paused"
		}
		return ""
	})
	if p, _ := d.deviceSelf()["paused"].(bool); !p {
		t.Error("GET /v1/device: not paused")
	}
	r.click(tray.ItemPause)
	r.wait(30*time.Second, "resumed", func(m tray.Model) string {
		if title(m, tray.ItemPause) != "Pause backups" {
			return "still paused"
		}
		return ""
	})
	if p, _ := d.deviceSelf()["paused"].(bool); p {
		t.Error("GET /v1/device: still paused")
	}

	// --- Open bwf: a one-time link, opened by the browser once only.
	r.click(tray.ItemOpen)
	r.wait(30*time.Second, "the link opened", func(m tray.Model) string {
		if len(r.openedURLs()) != 1 {
			return "nothing opened"
		}
		return ""
	})
	link := r.openedURLs()[0]
	u, err := url.Parse(link)
	base, _ := d.webInfo()
	if err != nil || u.Scheme+"://"+u.Host != base || u.Path != "/signin" || len(u.Query().Get("token")) != 43 {
		t.Fatalf("the link is not the device's sign-in link (base %s)", base)
	}
	br := d.browser()
	p := br.getNoFollow(u.RequestURI())
	cont := p.attrOf("signin-continue", "href")
	if p.Status != 200 || cont == "" || br.cookie() == "" {
		t.Fatalf("the link: %d %s", p.Status, p.notice())
	}
	home2 := br.get(cont)
	if home2.Status != 200 || strings.HasSuffix(home2.URL, "/login") || strings.HasSuffix(home2.URL, "/setup") || !br.signedIn() {
		t.Errorf("after Continue: %s (%d)", home2.URL, home2.Status)
	}
	if again := d.browser().getNoFollow(u.RequestURI()); again.Status != 403 {
		t.Errorf("the link a second time: %d", again.Status)
	}
	if strings.Contains(r.logs.String(), "token") || strings.Contains(w.logs.String(), u.Query().Get("token")) {
		t.Error("the link's token is in a log")
	}

	// --- The daemon stops: error within the back-off; back again: ok.
	d.stop()
	r.wait(30*time.Second, "the daemon gone", func(m tray.Model) string {
		if m.Icon != icons.Error || title(m, tray.ItemHeadline) != "bwfd is not running" {
			return "still up"
		}
		return ""
	})
	d.start()
	r.wait(60*time.Second, "the daemon back", func(m tray.Model) string {
		if m.Icon == icons.Error {
			return "still down"
		}
		return ""
	})
}

// TestTrayFirstRunLink: a new device's daemon, no admin password yet. The
// tray's "Open bwf" opens a setup link (contracts §28.2); a browser that
// sends Sec-Fetch-Mode: navigate redeems it, chooses only a password (no
// setup token), lands on the wizard, and bwfd then reports a password.
func TestTrayFirstRunLink(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.startDevice("device-fr", true, nil)
	base, _ := d.webInfo()
	r := startTray(t, d)
	r.wait(60*time.Second, "Open bwf enabled", func(m tray.Model) string {
		if !m.Items[tray.ItemOpen].Enabled {
			return "Open bwf disabled"
		}
		return ""
	})
	r.click(tray.ItemOpen)
	r.wait(30*time.Second, "the setup link opened", func(m tray.Model) string {
		if len(r.openedURLs()) != 1 {
			return "nothing opened"
		}
		if n := title(m, tray.ItemNotice); n != "Choose a password for bwf in your browser." {
			return "notice " + n
		}
		return ""
	})
	link := r.openedURLs()[0]
	u, err := url.Parse(link)
	if err != nil || u.Scheme+"://"+u.Host != base || u.Path != "/signin" || len(u.Query()) != 1 {
		t.Fatalf("the setup link is not the device's /signin with one parameter (base %s)", base)
	}
	br := d.browser()
	p := br.send(http.MethodGet, u.RequestURI(), nil, reqOpt{noFollow: true, hdr: http.Header{"Sec-Fetch-Mode": {"navigate"}}})
	if p.Status != 200 || p.attrOf("signin-continue", "href") != "/setup" || br.cookie() == "" || br.signedIn() {
		t.Fatalf("the setup link: %d %s", p.Status, p.notice())
	}
	setup := br.get("/setup")
	f := setup.formOf("setup-form")
	if f == nil || f.has("token") {
		t.Fatalf("the setup page after the link asks for the token: %s", setup.URL)
	}
	done := setup.submit("setup-form", url.Values{"password": {webTestPassword}, "password2": {webTestPassword}})
	if done.Status != 200 || !strings.Contains(done.URL, "/welcome") || !br.signedIn() {
		t.Fatalf("after the password: %s (%d) %s", done.URL, done.Status, done.notice())
	}
	if code, m := d.call(http.MethodGet, "/v1/web", nil); code != 200 || m["password_set"] != true {
		t.Fatalf("GET /v1/web after the setup link: %d %v", code, m["password_set"])
	}
	tok := u.Query().Get("token")
	if strings.Contains(r.logs.String(), tok) || strings.Contains(w.logs.String(), tok) || strings.Contains(w.logs.String(), webTestPassword) {
		t.Error("the link's token or the password is in a log")
	}
	// The link is spent.
	if again := d.browser().getNoFollow(u.RequestURI()); again.Status != 403 {
		t.Errorf("the setup link a second time: %d", again.Status)
	}
}

// TestTrayConnect: a device's daemon not enrolled, no admin password yet
// (contracts §28.4). The tray's first action is "Connect to a server…"; its
// link sets the first password and ends on the enrol step.
func TestTrayConnect(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.startDevice("device-cn", true, nil)
	base, _ := d.webInfo()
	r := startTray(t, d)
	m := r.wait(60*time.Second, "Connect to a server…", func(m tray.Model) string {
		if it := m.Items[tray.ItemConnect]; !it.Visible || !it.Enabled || it.Title != "Connect to a server…" {
			return "no Connect to a server…"
		}
		return ""
	})
	if m.Items[tray.ItemFolders].Visible || m.Items[tray.ItemRestore].Visible {
		t.Errorf("an unenrolled device shows folders or restore: %s", describe(m))
	}
	r.click(tray.ItemConnect)
	r.wait(30*time.Second, "the link opened", func(m tray.Model) string {
		if len(r.openedURLs()) != 1 {
			return "nothing opened"
		}
		return ""
	})
	u, err := url.Parse(r.openedURLs()[0])
	if err != nil || u.Scheme+"://"+u.Host != base || u.Path != "/signin" {
		t.Fatalf("the link is not the device's /signin (base %s)", base)
	}
	br := d.browser()
	p := br.send(http.MethodGet, u.RequestURI(), nil, reqOpt{noFollow: true, hdr: http.Header{"Sec-Fetch-Mode": {"navigate"}}})
	if p.Status != 200 || p.attrOf("signin-continue", "href") != "/setup" {
		t.Fatalf("the setup link: %d %s", p.Status, p.notice())
	}
	done := br.get("/setup").submit("setup-form", url.Values{"password": {webTestPassword}, "password2": {webTestPassword}})
	if done.Status != 200 || !strings.HasSuffix(done.URL, "/welcome/connect") || !br.signedIn() {
		t.Fatalf("after the password: %s (%d) %s", done.URL, done.Status, done.notice())
	}
	if tok := u.Query().Get("token"); strings.Contains(r.logs.String(), tok) || strings.Contains(w.logs.String(), tok) {
		t.Error("the link's token is in a log")
	}
}
