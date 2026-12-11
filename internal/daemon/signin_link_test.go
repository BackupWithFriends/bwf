package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// POST /v1/web/signin-link (contracts §26.8.1).

// errCode is the code of a local API error, or "".
func errCode(err error) string {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// waitListening waits until the UI listens and returns its first URL.
func waitListening(t *testing.T, b *testBox) localapi.WebStatus {
	t.Helper()
	var ws localapi.WebStatus
	waitFor(t, 10*time.Second, "the web UI listens", func() bool {
		var err error
		ws, err = b.api.Web(context.Background())
		return err == nil && len(ws.URLs) > 0
	})
	return ws
}

// TestWebSignInLinkDevice: on a device, in process from end to end: no
// link before a password; then mint over the socket, open it in a
// browser, follow Continue, Home answers; a second use is refused; the
// daemon's log holds no token.
func TestWebSignInLinkDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logs := &syncBuffer{}
	w := newEchoWorld(t)
	dev := w.newBox("laptop-a", func(c *Config) {
		deviceConfig(c)
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
		c.WebKDF = &webTestKDF
		c.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ws := waitListening(t, dev)
	if l, err := dev.api.WebSignInLink(ctx); err != nil || !l.Setup {
		t.Fatalf("before a password: %v, setup %v", err, l.Setup)
	}
	if _, err := dev.api.WebSetPassword(ctx, "a good password here"); err != nil {
		t.Fatal(err)
	}
	// Unknown keys are refused.
	if code, out := dev.rawCall("POST", "/v1/web/signin-link", `{"x":1}`); code != 400 || !strings.Contains(out, "unknown field") {
		t.Errorf("unknown key: %d %s", code, out)
	}
	link, err := dev.api.WebSignInLink(ctx)
	if err != nil || link.Setup {
		t.Fatalf("after a password: %v, setup %v", err, link.Setup)
	}
	base := strings.TrimSuffix(ws.URLs[0], "/")
	if !regexp.MustCompile(`^` + regexp.QuoteMeta(base) + `/signin\?token=[A-Za-z0-9_-]{43}$`).MatchString(link.URL) {
		t.Fatalf("link does not have the expected form (base %s)", base)
	}
	if d := time.Until(link.ExpiresAt); d < 50*time.Second || d > 61*time.Second {
		t.Errorf("expires in %s", d)
	}
	br := webtest.NewBrowser(t, base, "")
	p := br.Get(link.URL)
	if p.Status != http.StatusOK || p.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("the link: %d", p.Status)
	}
	next := p.Attr("signin-continue", "href")
	if next != "/" && next != "/welcome" {
		t.Fatalf("continue link %q", next)
	}
	p = br.Get(next)
	if p.Status != http.StatusOK || strings.Contains(p.URL, "/login") {
		t.Fatalf("after the link: %d at %s", p.Status, p.URL)
	}
	// The same link again, in a fresh browser: refused.
	if p := webtest.NewBrowser(t, base, "").Get(link.URL); p.Status != http.StatusForbidden {
		t.Fatalf("the link a second time: %d", p.Status)
	}
	tok := link.URL[strings.Index(link.URL, "token=")+len("token="):]
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, tok) || strings.Contains(l, "signin?") {
			t.Errorf("the daemon's log holds the token: %.100s", strings.ReplaceAll(l, tok, "TOKEN"))
		}
	}
	if !strings.Contains(logs.String(), "a one-time sign-in link was made") {
		t.Error("no log line for the minting")
	}
}

// TestWebSignInLinkBox: a box's link is http://127.0.0.1:PORT, served on
// the HTTPS port's loopback plain HTTP (DECISIONS.md "Plain HTTP on
// loopback for servers"): refused over HTTPS without being used up,
// accepted over plain HTTP with the plain cookie; the UI off is web_off.
func TestWebSignInLinkBox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newTestWorld(t)
	b := w.newBox("Kitchen", withWeb("127.0.0.1:0"))
	ws := b.waitWeb()
	if _, err := b.api.WebSetPassword(ctx, "a good password here"); err != nil {
		t.Fatal(err)
	}
	link, err := b.api.WebSignInLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plainBase := "http://" + strings.TrimPrefix(ws.URLs[0], "https://")
	if !strings.HasPrefix(ws.URLs[0], "https://127.0.0.1:") || !strings.HasPrefix(link.URL, strings.TrimSuffix(plainBase, "/")+"/signin?token=") {
		t.Fatal("a server's link is not http://127.0.0.1:PORT/signin")
	}
	br := webtest.NewBrowser(t, ws.URLs[0], ws.CertSHA256)
	if p := br.Get("https://" + strings.TrimPrefix(link.URL, "http://")); p.Status != http.StatusForbidden {
		t.Fatalf("the link over HTTPS: %d", p.Status)
	}
	plain := webtest.NewBrowser(t, plainBase, "")
	if p := plain.Get(link.URL); p.Status != http.StatusOK {
		t.Fatalf("the server's link over loopback plain HTTP: %d", p.Status)
	}
	u, _ := url.Parse(plainBase)
	names := []string{}
	for _, c := range plain.HTTPClient().Jar.Cookies(u) {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"bwf_session"}) {
		t.Fatalf("cookies over loopback plain HTTP: %v", names)
	}
	if p := plain.Get("/"); p.Status != http.StatusOK || strings.Contains(p.URL, "/login") {
		t.Fatalf("signed in over plain HTTP: %d %s", p.Status, p.URL)
	}

	off := w.newBox("Off", func(c *Config) { c.WebKDF = &webTestKDF })
	if _, err := off.api.WebSignInLink(ctx); apiStatus(err) != 409 || errCode(err) != localapi.CodeWebOff ||
		!strings.Contains(err.Error(), "the web UI is off") {
		t.Fatalf("UI off: %v (%s)", err, errCode(err))
	}
}

// TestWebSignInLinkNotLocal: a UI that listens only on a non-loopback
// address answers web_not_local (skipped without such an address).
func TestWebSignInLinkNotLocal(t *testing.T) {
	t.Parallel()
	var ip net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			ip = n.IP
			break
		}
	}
	if ip == nil {
		t.Skip("no non-loopback IPv4 address on this host")
	}
	ctx := context.Background()
	w := newTestWorld(t)
	b := w.newBox("LAN", withWeb(net.JoinHostPort(ip.String(), "0")))
	b.waitWeb()
	if _, err := b.api.WebSetPassword(ctx, "a good password here"); err != nil {
		t.Fatal(err)
	}
	_, err := b.api.WebSignInLink(ctx)
	if apiStatus(err) != 409 || errCode(err) != localapi.CodeWebNotLocal || !strings.Contains(err.Error(), "sign in with the password") {
		t.Fatalf("non-loopback UI: %v (%s)", err, errCode(err))
	}
}

// TestSignInLinkS0: before an admin password, the daemon answers 200 with
// a setup link (no 409 web_setup_needed); the link leads to choosing the
// password without the setup token, then to the requested page, and GET
// /v1/web then reports a password (contracts §28.2.1).
func TestSignInLinkS0(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logs := &syncBuffer{}
	w := newEchoWorld(t)
	dev := w.newBox("laptop-s0", func(c *Config) {
		deviceConfig(c)
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
		c.WebKDF = &webTestKDF
		c.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ws := waitListening(t, dev)
	link, err := dev.api.WebSignInLinkTo(ctx, "/settings")
	if err != nil || !link.Setup {
		t.Fatalf("S0: %v (%s), setup %v", err, errCode(err), link.Setup)
	}
	base := strings.TrimSuffix(ws.URLs[0], "/")
	br := webtest.NewBrowser(t, base, "")
	p := br.Get(link.URL)
	if p.Status != http.StatusOK || p.Attr("signin-continue", "href") != "/setup" {
		t.Fatalf("the setup link: %d", p.Status)
	}
	p = br.Get("/setup")
	if _, ok := p.Forms()["setup-form"].Fields["token"]; ok || strings.Contains(p.Body, `name="token"`) {
		t.Fatal("the granted setup form asks for the token")
	}
	const pw = "a good password here"
	p = br.Submit(p, "setup-form", url.Values{"password": {pw}, "password2": {pw}})
	if p.Status != http.StatusOK || !strings.HasSuffix(p.URL, "/settings") {
		t.Fatalf("after the password: %d at %s", p.Status, p.URL)
	}
	st, err := dev.api.Web(ctx)
	if err != nil || !st.PasswordSet {
		t.Fatalf("GET /v1/web after the setup link: %v, password set %v", err, st.PasswordSet)
	}
	tok := link.URL[strings.Index(link.URL, "token=")+len("token="):]
	if strings.Contains(logs.String(), tok) || strings.Contains(logs.String(), pw) {
		t.Error("the daemon's log holds the link's token or the password")
	}
}

// TestSignInLinkNextValidated: a destination that is not a page of the
// web UI is a 400 with the contract's text; a good one is accepted.
func TestSignInLinkNextValidated(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	dev := w.newBox("laptop-next", func(c *Config) {
		deviceConfig(c)
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
		c.WebKDF = &webTestKDF
	})
	waitListening(t, dev)
	for _, next := range []string{"//evil.example", "https://evil.example/", "/x?y", "/X", "/x/../y"} {
		body, _ := json.Marshal(localapi.WebSignInLinkRequest{Next: next})
		code, out := dev.rawCall("POST", "/v1/web/signin-link", string(body))
		if code != 400 || !strings.Contains(out, localapi.BadLinkNextText) {
			t.Errorf("next %q: %d %s", next, code, out)
		}
	}
	code, out := dev.rawCall("POST", "/v1/web/signin-link", `{"next":"/welcome/folders"}`)
	var l localapi.WebSignInLink
	if err := json.Unmarshal([]byte(out), &l); code != 200 || err != nil || !l.Setup {
		t.Errorf("a good next: %d %v setup %v", code, err, l.Setup)
	}
}
