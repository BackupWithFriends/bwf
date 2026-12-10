package daemon

import (
	"context"
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/web"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// webTestKDF keeps password hashing cheap in tests.
var webTestKDF = web.KDFParams{MemoryKiB: 64, Time: 1, Threads: 1}

func withWeb(addr string) func(*Config) {
	return func(c *Config) {
		c.WebUI = true
		c.WebAddr = addr
		c.WebHostname = "testbox"
		c.WebKDF = &webTestKDF
	}
}

func apiStatus(err error) int {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// waitWeb waits until the web UI listens.
func (b *testBox) waitWeb() localapi.WebStatus {
	b.t.Helper()
	for i := 0; ; i++ {
		ws, err := b.api.Web(context.Background())
		if err != nil {
			b.t.Fatal(err)
		}
		if len(ws.URLs) > 0 && ws.CertSHA256 != "" {
			return ws
		}
		if i > 250 {
			b.t.Fatalf("the web UI did not start: %+v", ws)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestWebAPI: the /v1/web calls of bwf web, and the UI itself served by a
// real daemon over its own socket.
func TestWebAPI(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	b := w.newBox("Kitchen", withWeb("127.0.0.1:0"))
	ctx := context.Background()
	ws := b.waitWeb()
	if !ws.Enabled || ws.ListenSource != "config" || ws.PasswordSet || ws.SetupComplete || ws.Error != "" ||
		!ws.CertSelfSigned || len(ws.Addresses) != 1 || !strings.HasPrefix(ws.URLs[0], "https://127.0.0.1:") {
		t.Fatalf("status %+v", ws)
	}
	if st := b.status(); st.Box.DataDir != b.cfg.DataDir {
		t.Errorf("data_dir %q", st.Box.DataDir)
	}
	tok, err := b.api.WebSetupToken(ctx)
	if err != nil || !regexp.MustCompile(`^([a-z2-7]{4}-){7}[a-z2-7]{4}$`).MatchString(tok) {
		t.Fatalf("token %q: %v", tok, err)
	}
	// The browser path: setup with the token.
	br := webtest.NewBrowser(t, ws.URLs[0], ws.CertSHA256)
	p := br.Submit(br.Get("/setup"), "setup-form", url.Values{"token": {tok}, "password": {"first good password"}, "password2": {"first good password"}})
	if !strings.HasSuffix(p.URL, "/welcome/name") {
		t.Fatalf("setup: %d at %s", p.Status, p.URL)
	}
	if b.d.store.Get().WebAdmin.PasswordHash.IsZero() {
		t.Fatal("the hash is not in state")
	}
	if _, err := b.api.WebSetupToken(ctx); apiStatus(err) != 409 {
		t.Errorf("token after setup: %v", err)
	}
	// The dashboard over the real local API.
	if p := br.Get("/settings"); p.Status != 200 || !strings.Contains(p.Body, "Kitchen") {
		t.Errorf("settings page: %d", p.Status)
	}
	// bwf web password: policy, then replace; every session is signed out.
	if _, err := b.api.WebSetPassword(ctx, "short"); apiStatus(err) != 400 {
		t.Errorf("short password: %v", err)
	}
	ws, err = b.api.WebSetPassword(ctx, "second good password")
	if err != nil || !ws.PasswordSet {
		t.Fatalf("set password: %v", err)
	}
	if p := br.Get("/settings"); !strings.HasSuffix(p.URL, "/login") {
		t.Errorf("a session survived bwf web password: %s", p.URL)
	}
	br2 := webtest.NewBrowser(t, ws.URLs[0], ws.CertSHA256)
	if p := br2.Submit(br2.Get("/login"), "login-form", url.Values{"password": {"second good password"}}); p.Status != 200 || strings.HasSuffix(p.URL, "/login") {
		t.Fatalf("login with the new password: %d %s", p.Status, p.URL)
	}
	if ws, _ := b.api.Web(ctx); ws.Sessions != 1 {
		t.Errorf("sessions %d", ws.Sessions)
	}
	n, err := b.api.WebLogoutAll(ctx)
	if err != nil || n != 1 {
		t.Errorf("logout-all: %d %v", n, err)
	}
	ev, _ := b.api.Events(ctx)
	web := 0
	for _, e := range ev.Events {
		if e.Kind == evWeb {
			web++
			if strings.Contains(e.Message, "good password") {
				t.Error("a password in an event")
			}
		}
	}
	if web < 3 {
		t.Errorf("%d web events", web)
	}
	// Stop: the listener closes.
	addr := strings.TrimPrefix(ws.URLs[0], "https://")
	b.stop()
	if c, err := net.DialTimeout("tcp", strings.TrimSuffix(addr, "/"), time.Second); err == nil {
		c.Close()
		t.Error("the web UI still listens after Run returned")
	}
}

func TestWebOff(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	ctx := context.Background()
	// A daemon built without the UI (tests, embedders).
	b := w.newBox("A", func(c *Config) { c.WebKDF = &webTestKDF })
	ws, err := b.api.Web(ctx)
	if err != nil || ws.Enabled || ws.Error != "this bwfd does not serve the web UI" || ws.ListenSource != "default" {
		t.Fatalf("WebUI false: %+v %v", ws, err)
	}
	if _, err := b.api.WebSetupToken(ctx); apiStatus(err) != 409 {
		t.Errorf("token: %v", err)
	}
	if _, err := b.api.WebLogoutAll(ctx); apiStatus(err) != 409 {
		t.Errorf("logout-all: %v", err)
	}
	// The password can be set with the UI off.
	if ws, err := b.api.WebSetPassword(ctx, "a good password here"); err != nil || !ws.PasswordSet {
		t.Errorf("password with the UI off: %v", err)
	}
	if h := b.d.store.Get().WebAdmin.PasswordHash.Reveal(); !strings.HasPrefix(h, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Errorf("stored hash %.30s", h)
	}
	// --web off.
	c := w.newBox("C", withWeb("off"))
	ws, _ = c.api.Web(ctx)
	if ws.Enabled || ws.Listen != "off" || ws.Error != "" {
		t.Errorf("off: %+v", ws)
	}
}

func TestWebBindFailure(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	w := newTestWorld(t)
	b := w.newBox("A", withWeb(ln.Addr().String()))
	ctx := context.Background()
	for i := 0; ; i++ {
		ws, _ := b.api.Web(ctx)
		if ws.Error != "" {
			if !ws.Enabled || len(ws.URLs) != 0 {
				t.Errorf("bind failure status %+v", ws)
			}
			break
		}
		if i > 250 {
			t.Fatal("no error for a busy port")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// bwfd itself keeps running.
	if st := b.status(); st.Box.DisplayName != "A" {
		t.Error("status")
	}
}

func TestWebListenPrecedence(t *testing.T) {
	t.Parallel()
	d := &Daemon{}
	st := &state.State{}
	if a, s := d.webListen(st); a != ":8420" || s != "default" {
		t.Errorf("default: %s %s", a, s)
	}
	st.Settings.Web.Listen = "127.0.0.1:9000"
	if a, s := d.webListen(st); a != "127.0.0.1:9000" || s != "state" {
		t.Errorf("state: %s %s", a, s)
	}
	d.cfg.WebAddr, d.cfg.WebAddrSource = "off", "env"
	if a, s := d.webListen(st); a != "off" || s != "env" {
		t.Errorf("env: %s %s", a, s)
	}
	for _, bad := range []string{"backup.example:8420", "1.2.3.4", ":99999", "on"} {
		if checkWebAddr(bad) == nil {
			t.Errorf("checkWebAddr(%q) accepted", bad)
		}
	}
	for _, good := range []string{"", "off", ":8420", "[::]:0", "127.0.0.1:0"} {
		if err := checkWebAddr(good); err != nil {
			t.Errorf("checkWebAddr(%q): %v", good, err)
		}
	}
	if _, err := New(Config{DataDir: t.TempDir(), SocketPath: filepath.Join(shortSocketDir(t), "s.sock"), WebAddr: "nonsense"}); err == nil {
		t.Error("New accepted a bad web address")
	}
}

func TestWebSettingsPut(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	b := w.newBox("A", nil)
	ctx := context.Background()
	put := func(ws localapi.WebSettings) (localapi.Settings, error) {
		return b.api.UpdateSettings(ctx, localapi.Settings{Web: &ws})
	}
	for _, bad := range []string{"backup.example:8420", "1.2.3.4", ":0", ":70000"} {
		if _, err := put(localapi.WebSettings{Listen: &bad}); apiStatus(err) != 400 {
			t.Errorf("listen %q: %v", bad, err)
		}
	}
	for _, bad := range [][]string{{"bad host!"}, {"192.168.1.10"}, make([]string, 17)} {
		if _, err := put(localapi.WebSettings{AllowedHosts: &bad}); apiStatus(err) != 400 {
			t.Errorf("hosts %q: %v", bad, err)
		}
	}
	l := "[::]:9000"
	hosts := []string{"Backup.Home.Arpa.", "backup.home.arpa", "nas"}
	s, err := put(localapi.WebSettings{Listen: &l, AllowedHosts: &hosts})
	if err != nil {
		t.Fatal(err)
	}
	if s.Web == nil || *s.Web.Listen != "[::]:9000" || strings.Join(*s.Web.AllowedHosts, ",") != "backup.home.arpa,nas" {
		t.Fatalf("stored %+v", s.Web)
	}
	got, _ := b.api.Settings(ctx)
	if *got.Web.Listen != "[::]:9000" {
		t.Error("GET settings")
	}
	ev, _ := b.api.Events(ctx)
	found := false
	for _, e := range ev.Events {
		found = found || strings.Contains(e.Message, "web UI address changes to [::]:9000")
	}
	if !found {
		t.Error("no event for the new listen address")
	}
	// The resolved address comes from state at the next start.
	if ws, _ := b.api.Web(ctx); ws.Listen != ":8420" {
		t.Errorf("the listen address changed before a restart: %s", ws.Listen)
	}
	b.stop()
	b.start()
	if ws, _ := b.api.Web(ctx); ws.Listen != "[::]:9000" || ws.ListenSource != "state" {
		t.Errorf("after restart: %s %s", ws.Listen, ws.ListenSource)
	}
	empty := []string{}
	if s, err := put(localapi.WebSettings{AllowedHosts: &empty}); err != nil || len(*s.Web.AllowedHosts) != 0 {
		t.Errorf("clear: %v", err)
	}
}
