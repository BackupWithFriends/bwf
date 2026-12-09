package web

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// The one-time sign-in link (contracts §26.8, §26.14.2).

// mint waits until the server listens, then makes a link.
func mint(t *testing.T, e *env) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(e.srv.Info().Addresses) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the web server does not listen")
		}
		time.Sleep(10 * time.Millisecond)
	}
	u, exp, setup, err := e.srv.NewSignInLink()
	if err != nil {
		t.Fatalf("NewSignInLink: %v", err)
	}
	if setup != e.srv.firstRun() {
		t.Errorf("setup %v in first run %v", setup, e.srv.firstRun())
	}
	if want := e.clock.Now().Add(SignInLinkLifetime); !exp.Equal(want) {
		t.Errorf("expires %s, want %s", exp, want)
	}
	return u
}

// tokenOf is the token of a link URL.
func tokenOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("token")
}

// open sends GET link with the browser's cookies, not following
// redirects, with extra headers (and "Host" to send another Host).
func open(t *testing.T, b *webtest.Browser, link string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, link, nil)
	if err != nil {
		t.Fatal(err)
	}
	// One connection per request: many browsers would otherwise hit the
	// per-source connection bound.
	req.Close = true
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	hc := &http.Client{
		Transport:     b.HTTPClient().Transport,
		Jar:           b.HTTPClient().Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

// checkDone checks a successful exchange: 200, the §20.4 headers but
// Referrer-Policy no-referrer, no-store, an immediate refresh to next and
// the Continue link.
func checkDone(t *testing.T, resp *http.Response, body, next string) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exchange: %d, want 200\n%s", resp.StatusCode, body)
	}
	for k, v := range wantHeaders {
		if k == "Referrer-Policy" {
			v = "no-referrer"
		}
		if got := resp.Header.Get(k); got != v {
			t.Errorf("exchange: %s = %q, want %q", k, got, v)
		}
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q", cc)
	}
	if !strings.Contains(body, `<meta http-equiv="refresh" content="0; url=`+next+`">`) {
		t.Errorf("no refresh to %s:\n%s", next, body)
	}
	if !strings.Contains(body, `id="signin-continue" href="`+next+`"`) {
		t.Errorf("no Continue link to %s", next)
	}
}

// sessionCookieOf returns the Set-Cookie of name, or nil.
func sessionCookieOf(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestSignInLinkPlain(t *testing.T) {
	e := plainEnv(t)
	link := mint(t, e)
	if !strings.HasPrefix(link, e.base+"/signin?token=") || len(tokenOf(t, link)) != 43 {
		t.Fatalf("link %q, base %s", strings.Replace(link, tokenOf(t, link), "TOKEN", 1), e.base)
	}
	b := e.browser()
	resp, body := open(t, b, link, nil)
	checkDone(t, resp, body, "/")
	c := sessionCookieOf(resp, plainCookieName)
	if c == nil || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatalf("cookie %+v", c)
	}
	// Signed in: the sign-in page sends the browser to Home.
	if r := e.raw(b, "GET", "/login", nil, nil); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/" {
		t.Fatalf("/login after the link: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if n := e.srv.sessions.signedIn(); n != 1 {
		t.Fatalf("%d signed-in sessions", n)
	}
	// Single use: the same URL again, from another browser, is refused
	// with the one text; from the signed-in browser it is a 303 to Home.
	b2 := e.browser()
	resp, body = open(t, b2, link, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "expired or was already used") ||
		sessionCookieOf(resp, plainCookieName) == nil {
		t.Fatalf("second use: %d\n%s", resp.StatusCode, body)
	}
	if c := sessionCookieOf(resp, plainCookieName); strings.HasPrefix(c.Value, anonPrefix) == false {
		t.Errorf("the refusal page made a signed-in cookie")
	}
	resp, _ = open(t, b, link, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("second use while signed in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if strings.Contains(e.logs.String(), tokenOf(t, link)) || strings.Contains(e.logs.String(), "token=") {
		t.Errorf("the token is in the log")
	}
	if !strings.Contains(e.logs.String(), "a one-time sign-in link was made") ||
		!strings.Contains(e.logs.String(), "web UI sign-in with a one-time link") {
		t.Errorf("log lines missing:\n%s", e.logs.String())
	}
}

// TestSignInLinkHTTPSWizard: over HTTPS the cookie is __Host- and Secure;
// in the wizard the page goes to /welcome; the session has no "password
// just entered" credit, so the wizard's sheet step and the sheet from
// /recovery still ask for the password.
func TestSignInLinkHTTPSWizard(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.admin.UpdateAdmin(func(a *AdminRecord) error { a.WizardDoneAt = time.Time{}; return nil })
	e.api.setConfirmed(false)
	e.api.mu.Lock()
	e.api.status.Partners = nil
	e.api.mu.Unlock()
	link := mint(t, e)
	if !strings.HasPrefix(link, "https://127.0.0.1:") {
		t.Fatalf("link scheme: %s", strings.Replace(link, tokenOf(t, link), "TOKEN", 1))
	}
	b := e.browser()
	resp, body := open(t, b, link, nil)
	checkDone(t, resp, body, "/welcome")
	c := sessionCookieOf(resp, cookieName)
	if c == nil || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie %+v", c)
	}
	p := b.Get("/welcome/sheet")
	if p.Status != http.StatusOK {
		t.Fatalf("/welcome/sheet: %d", p.Status)
	}
	if _, ok := p.Forms()["sheet-form"].Fields["password"]; !ok {
		t.Fatal("the wizard's sheet step does not ask for the password after a link sign-in")
	}
	e.api.Calls()
	r := e.raw(b, "POST", "/recovery/sheet", url.Values{"csrf": {csrfOf(t, p, "sheet-form")}, "from": {"welcome"}}, nil)
	if r.StatusCode != http.StatusForbidden || apiCalled(e, "POST", "/v1/recovery/sheet") {
		t.Errorf("the sheet without the password after a link sign-in: %d", r.StatusCode)
	}
}

func TestSignInLinkExpiry(t *testing.T) {
	e := plainEnv(t)
	link := mint(t, e)
	e.clock.Advance(59 * time.Second)
	if resp, body := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("at 59 s: %d\n%s", resp.StatusCode, body)
	}
	link = mint(t, e)
	e.clock.Advance(61 * time.Second)
	if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("at 61 s: %d", resp.StatusCode)
	}
	// The janitor's sweep removes expired links too.
	mint(t, e)
	e.clock.Advance(2 * time.Minute)
	e.srv.sessions.sweep()
	e.srv.sessions.mu.Lock()
	n := len(e.srv.sessions.links)
	e.srv.sessions.mu.Unlock()
	if n != 0 {
		t.Errorf("%d links after the sweep", n)
	}
}

func TestSignInLinkFifthDropsOldest(t *testing.T) {
	e := plainEnv(t)
	var links []string
	for range 5 {
		links = append(links, mint(t, e))
	}
	if resp, _ := open(t, e.browser(), links[0], nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the oldest of five links: %d", resp.StatusCode)
	}
	for i, l := range links[1:] {
		if resp, _ := open(t, e.browser(), l, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("link %d of five: %d", i+2, resp.StatusCode)
		}
	}
}

// TestSignInLinkVoided: a password change (socket and web), logout-all
// and the end of the server void the links.
func TestSignInLinkVoided(t *testing.T) {
	e := newEnv(t, envOpts{})
	for _, tc := range []struct {
		name string
		void func()
	}{
		{"bwf web password", func() {
			if err := e.srv.SetPassword(testPassword); err != nil {
				t.Fatal(err)
			}
		}},
		{"logout-all", func() { e.srv.LogoutAll() }},
		{"web password change", func() {
			b := e.browser()
			e.login(b)
			p := b.Get("/settings")
			p = b.Submit(p, "password-form", url.Values{"current": {testPassword}, "password": {testPassword}, "password2": {testPassword}})
			if p.Status != http.StatusOK {
				t.Fatalf("password change: %d", p.Status)
			}
		}},
	} {
		link := mint(t, e)
		tc.void()
		if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: the link still works (%d)", tc.name, resp.StatusCode)
		}
	}
	mint(t, e)
	e.stop()
	e.srv.sessions.mu.Lock()
	n := len(e.srv.sessions.links)
	e.srv.sessions.mu.Unlock()
	if n != 0 {
		t.Errorf("%d links after the server stopped", n)
	}
}

// TestSignInLinkS0Refused: in S0 an unknown link is refused with the
// setup page (the token form and the refusal text), not the sign-in page
// (contracts §28.2.3).
func TestSignInLinkS0Refused(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	mint(t, e) // waits for the listener
	resp, body := open(t, e.browser(), e.base+"/signin?token="+strings.Repeat("A", 43), nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `name="token"`) || !strings.Contains(body, "enter the setup token") {
		t.Fatalf("/signin in S0: %d\n%s", resp.StatusCode, body)
	}
}

func TestLoopbackHost(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:8420":       "127.0.0.1:8420",
		"[::1]:8420":           "[::1]:8420",
		":8420":                "127.0.0.1:8420",
		"0.0.0.0:8420":         "127.0.0.1:8420",
		"[::]:8420":            "127.0.0.1:8420",
		"[::ffff:127.0.0.1]:1": "127.0.0.1:1",
		"192.168.1.5:8420":     "",
		"[fe80::1%eth0]:8420":  "",
		"[2001:db8::1]:8420":   "",
		"nonsense":             "",
	} {
		got, err := loopbackHost(addr)
		if want == "" {
			if !errors.Is(err, ErrNotLocal) {
				t.Errorf("loopbackHost(%q) = %q, %v; want ErrNotLocal", addr, got, err)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("loopbackHost(%q) = %q, %v; want %q", addr, got, err, want)
		}
	}
}

// TestSignInLinkRefusedNotConsumed: a wrong Host or port, a subresource
// load and HEAD are refused without using the link up; the right request
// then works. Any Sec-Fetch-Site is accepted.
func TestSignInLinkRefusedNotConsumed(t *testing.T) {
	e := plainEnv(t)
	link := mint(t, e)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(e.base, "http://"))
	for _, tc := range []struct {
		name string
		hdr  map[string]string
	}{
		{"another host name", map[string]string{"Host": "localhost:" + port}},
		{"another port", map[string]string{"Host": "127.0.0.1:1"}},
		{"another loopback address", map[string]string{"Host": "127.0.0.2:" + port}},
		{"a subresource", map[string]string{"Sec-Fetch-Mode": "no-cors"}},
		{"a fetch", map[string]string{"Sec-Fetch-Mode": "cors"}},
	} {
		if resp, body := open(t, e.browser(), link, tc.hdr); resp.StatusCode != http.StatusForbidden ||
			!strings.Contains(body, "expired or was already used") {
			t.Errorf("%s: %d", tc.name, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodHead, link, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("HEAD: %v %v", resp, err)
	}
	if resp, body := open(t, e.browser(), link, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Site": "cross-site"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("the right request after the refusals: %d\n%s", resp.StatusCode, body)
	}
	// No Sec-Fetch-Mode at all is accepted too (an older browser).
	if resp, _ := open(t, e.browser(), mint(t, e), nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("no Sec-Fetch-Mode: %d", resp.StatusCode)
	}
}

func TestSignInLinkBadShapes(t *testing.T) {
	e := plainEnv(t)
	good := tokenOf(t, mint(t, e))
	for _, q := range []string{
		"",
		"token=",
		"token=" + good[:42],
		"token=" + good + "A",
		"token=" + good[:42] + "!",
		"token=" + good[:42] + "+",
		"token=" + good + "&token=" + good,
		"token=" + good + "&x=1",
		"x=" + good,
	} {
		resp, _ := open(t, e.browser(), e.base+"/signin?"+q, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%q: %d", strings.ReplaceAll(q, good, "TOKEN"), resp.StatusCode)
		}
	}
	if resp, _ := open(t, e.browser(), e.base+"/signin?token="+good, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("the good token after the bad shapes: %d", resp.StatusCode)
	}
}

// TestSignInLinkNoBucket: refused links charge no rate-limit bucket, so
// the password sign-in is not delayed.
func TestSignInLinkNoBucket(t *testing.T) {
	e := plainEnv(t)
	for range 40 {
		if resp, _ := open(t, e.browser(), e.base+"/signin?token="+strings.Repeat("A", 43), nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("an unknown token: %d", resp.StatusCode)
		}
	}
	b := e.browser()
	for i := range sourceCapacity {
		p := b.Get("/login")
		p = b.Submit(p, "login-form", url.Values{"password": {"wrong password!!"}})
		if p.Status == http.StatusTooManyRequests {
			t.Fatalf("login attempt %d after refused links: 429", i+1)
		}
	}
}

// TestSignInLinkPeerHook: a refusing peer check gives 403, does not use
// the link up, logs one Warn line per reason and records one event.
func TestSignInLinkPeerHook(t *testing.T) {
	var refuse atomic.Bool
	var events atomic.Int32
	e := newEnv(t, envOpts{configure: func(c *Config) {
		c.Role, c.PlainHTTP = RoleDevice, true
		c.SignInPeerCheck = func(remote, local netip.AddrPort, uid int) error {
			if !remote.Addr().IsLoopback() || !local.Addr().IsLoopback() {
				t.Errorf("hook called with %s %s", remote, local)
			}
			if refuse.Load() {
				return errOtherAccount
			}
			return nil
		}
		c.Event = func(msg string) {
			if strings.Contains(msg, "another account") {
				events.Add(1)
			}
		}
	}})
	link := mint(t, e)
	refuse.Store(true)
	for range 3 {
		if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("refused by the hook: %d", resp.StatusCode)
		}
	}
	if n := strings.Count(e.logs.String(), "reason=other_account"); n != 1 {
		t.Errorf("%d Warn lines for three refusals\n%s", n, e.logs.String())
	}
	if events.Load() != 1 {
		t.Errorf("%d events for three refusals", events.Load())
	}
	refuse.Store(false)
	if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("after the hook accepts: %d", resp.StatusCode)
	}
	if strings.Contains(e.logs.String(), tokenOf(t, link)) {
		t.Error("the token is in the log")
	}
}

// serveDirect runs a request through the handler with chosen addresses
// and TLS state (what a real connection cannot fake here).
func serveDirect(e *env, link, remote, local string, tlsOn bool) *httptest.ResponseRecorder {
	u, _ := url.Parse(link)
	req := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
	req.Host = u.Host
	req.RemoteAddr = remote
	if tlsOn {
		req.TLS = &tls.ConnectionState{}
	}
	if local != "" {
		la, _ := net.ResolveTCPAddr("tcp", local)
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, la))
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// TestSignInLinkNotFromNetwork: a box listens on every address; a LAN
// client that presents the loopback Host, or a non-loopback local
// address, or the wrong scheme, is refused without using the link up.
func TestSignInLinkNotFromNetwork(t *testing.T) {
	// The system's peer check is replaced by one that accepts every
	// caller, so that only the loopback rule can refuse here.
	var hookCalls atomic.Int32
	e := newEnv(t, envOpts{configure: func(c *Config) {
		c.Role, c.PlainHTTP = RoleDevice, true
		c.SignInPeerCheck = func(remote, local netip.AddrPort, uid int) error {
			hookCalls.Add(1)
			return nil
		}
	}})
	link := mint(t, e)
	host := strings.TrimPrefix(e.base, "http://")
	for _, tc := range []struct {
		name, remote, local string
		tls                 bool
	}{
		{"LAN client", "192.168.1.5:40000", host, false},
		{"IPv6 LAN client", "[2001:db8::5]:40000", host, false},
		{"non-loopback local address", "127.0.0.1:40000", "192.168.1.2:8420", false},
		{"no local address", "127.0.0.1:40000", "", false},
		{"wrong scheme", "127.0.0.1:40000", host, true},
	} {
		if rec := serveDirect(e, link, tc.remote, tc.local, tc.tls); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", tc.name, rec.Code)
		}
	}
	if n := hookCalls.Load(); n != 0 {
		t.Errorf("the peer check was asked %d times for a non-loopback connection", n)
	}
	if !strings.Contains(e.logs.String(), "reason=not_loopback") {
		t.Errorf("no not_loopback refusal logged:\n%s", e.logs)
	}
	if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("the real loopback request after the refusals: %d", resp.StatusCode)
	}
}

// TestSignInLinkConcurrent: of many requests with one token, exactly one
// signs in.
func TestSignInLinkConcurrent(t *testing.T) {
	e := plainEnv(t)
	link := mint(t, e)
	const n = 8
	codes := make(chan int, n)
	for range n {
		go func() {
			resp, _ := open(t, e.browser(), link, nil)
			codes <- resp.StatusCode
		}()
	}
	ok := 0
	for range n {
		if <-codes == http.StatusOK {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("%d of %d concurrent requests signed in", ok, n)
	}
}

// TestRequestOrigin: a Host without a port means the scheme's default
// port, as browsers and curl send it for a UI on port 80 or 443.
func TestRequestOrigin(t *testing.T) {
	for _, tc := range []struct{ scheme, host, want string }{
		{"http", "127.0.0.1:8420", "http://127.0.0.1:8420"},
		{"http", "127.0.0.1", "http://127.0.0.1:80"},
		{"https", "127.0.0.1", "https://127.0.0.1:443"},
		{"https", "127.0.0.1:443", "https://127.0.0.1:443"},
		{"https", "[::1]", "https://[::1]:443"},
		{"http", "[::1]:8420", "http://[::1]:8420"},
		{"http", "LocalHost:8420", "http://localhost:8420"},
		{"http", "127.0.0.1:", ""},
		{"http", "", ""},
		{"http", "[::1", ""},
		{"http", "::1", ""},
	} {
		if got := requestOrigin(tc.scheme, tc.host); got != tc.want {
			t.Errorf("requestOrigin(%q, %q) = %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
}

// TestSignInLinkDefaultPort: a UI listening on its scheme's default port
// (a box on :443 for tls-alpn-01, a device on 127.0.0.1:80) accepts its
// link from a browser that leaves the port out of Host; another port is
// still refused.
func TestSignInLinkDefaultPort(t *testing.T) {
	for _, tc := range []struct {
		name, listen, host, other string
		tls                       bool
	}{
		{"http on 80", "127.0.0.1:80", "127.0.0.1", "127.0.0.1:8080", false},
		{"https on 443", ":443", "127.0.0.1", "127.0.0.1:8443", true},
		{"https on [::1]:443", "[::1]:443", "[::1]", "[::1]:444", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, envOpts{configure: func(c *Config) {
				c.Role, c.PlainHTTP = RoleDevice, !tc.tls
				c.SignInPeerCheck = func(remote, local netip.AddrPort, uid int) error { return nil }
			}})
			mint(t, e) // waits until the server listens
			// Pretend the UI listens on the default port (binding it
			// needs privileges a test does not have).
			e.srv.listenMu.Lock()
			e.srv.addresses = []string{tc.listen}
			e.srv.listenMu.Unlock()
			link, _, _, err := e.srv.NewSignInLink()
			if err != nil {
				t.Fatal(err)
			}
			remote, local := "127.0.0.1:40000", "127.0.0.1:443"
			if strings.HasPrefix(tc.host, "[") {
				remote, local = "[::1]:40000", "[::1]:443"
			}
			send := func(host string) int {
				u, _ := url.Parse(link)
				u.Host = host
				return serveDirect(e, u.String(), remote, local, tc.tls).Code
			}
			if code := send(tc.other); code != http.StatusForbidden {
				t.Errorf("Host %s: %d, want 403", tc.other, code)
			}
			if code := send(tc.host); code != http.StatusOK {
				t.Fatalf("Host %s for link %s: %d, want 200\n%s", tc.host, strings.Split(link, "?")[0], code, e.logs)
			}
		})
	}
}

// TestSignInLinkBoundToRequester: the account a link was made for reaches
// the peer check of its exchange, and a link made by NewSignInLink stands
// for bwfd's own account (-1).
func TestSignInLinkBoundToRequester(t *testing.T) {
	var got atomic.Int64
	e := newEnv(t, envOpts{configure: func(c *Config) {
		c.Role, c.PlainHTTP = RoleDevice, true
		c.SignInPeerCheck = func(remote, local netip.AddrPort, uid int) error {
			got.Store(int64(uid))
			return nil
		}
	}})
	mint(t, e) // waits for the listener
	link, _, _, err := e.srv.NewSignInLinkFor(4242, "")
	if err != nil {
		t.Fatal(err)
	}
	if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("exchange: %d", resp.StatusCode)
	}
	if got.Load() != 4242 {
		t.Fatalf("peer check saw account %d, want 4242", got.Load())
	}
	link = mint(t, e)
	if resp, _ := open(t, e.browser(), link, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("exchange: %d", resp.StatusCode)
	}
	if got.Load() != -1 {
		t.Fatalf("peer check saw account %d for NewSignInLink, want -1", got.Load())
	}
}
