package web

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// wantHeaders are the headers of every answer (contracts §20.4).
var wantHeaders = map[string]string{
	"Content-Security-Policy":      "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
	"X-Frame-Options":              "DENY",
	"X-Content-Type-Options":       "nosniff",
	"Referrer-Policy":              "same-origin",
	"Cross-Origin-Opener-Policy":   "same-origin",
	"Cross-Origin-Resource-Policy": "same-origin",
	"Permissions-Policy":           "camera=(), microphone=(), geolocation=(), usb=()",
}

func checkHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	for k, v := range wantHeaders {
		if got := h.Get(k); got != v {
			t.Errorf("%s: %s = %q, want %q", what, k, got, v)
		}
	}
	if h.Get("Strict-Transport-Security") != "" {
		t.Errorf("%s: an HSTS header", what)
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	csrf := csrfOf(t, b.Get("/settings"), "box-form")
	for _, tc := range []struct {
		name, method, path string
		form               url.Values
		hdr                map[string]string
		status             int
	}{
		{"page", "GET", "/", nil, nil, 200},
		{"redirect", "POST", "/settings/box", url.Values{"csrf": {csrf}, "display_name": {"x"}}, nil, 303},
		{"403", "POST", "/settings/box", url.Values{"csrf": {"wrong"}}, nil, 403},
		{"404", "GET", "/nope", nil, nil, 404},
		{"405", "PUT", "/settings", nil, nil, 405},
		{"421", "GET", "/", nil, map[string]string{"Host": "evil.example"}, 421},
		{"static", "GET", "/static/style.css", nil, nil, 200},
		{"static 404", "GET", "/static/nope.css", nil, nil, 404},
	} {
		resp := e.raw(b, tc.method, tc.path, tc.form, tc.hdr)
		if resp.StatusCode != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, resp.StatusCode, tc.status)
		}
		checkHeaders(t, tc.name, resp.Header)
		if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/html") && resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: HTML without no-store", tc.name)
		}
		if tc.status == 405 && resp.Header.Get("Allow") == "" {
			t.Errorf("405 without Allow")
		}
		if strings.Contains(bodyOf(resp), "404 page not found") {
			t.Errorf("%s: the standard library's plain text page", tc.name)
		}
	}
	// 429.
	e2 := newEnv(t, envOpts{})
	b2 := e2.browser()
	p := b2.Get("/login")
	var last *http.Response
	for i := 0; i < 6; i++ {
		last = e2.raw(b2, "POST", "/login", url.Values{"csrf": {csrfOf(t, p, "login-form")}, "password": {"wrong password!"}}, nil)
	}
	if last.StatusCode != 429 {
		t.Fatalf("6th attempt: %d", last.StatusCode)
	}
	checkHeaders(t, "429", last.Header)
	// Static files: no-cache with an ETag, 304 on a match.
	resp := e.raw(b, "GET", "/static/app.js", nil, nil)
	if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("ETag") == "" {
		t.Errorf("static headers %v", resp.Header)
	}
	resp = e.raw(b, "GET", "/static/app.js", nil, map[string]string{"If-None-Match": resp.Header.Get("ETag")})
	if resp.StatusCode != 304 {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}
}

func TestHostAllowList(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	for _, host := range []string{"127.0.0.1:8420", "192.168.1.10:9999", "[::1]:8420", "[fe80::1]", "localhost:1",
		"testbox", "TESTBOX.local.:8420", "testbox.local"} {
		if resp := e.raw(b, "GET", "/login", nil, map[string]string{"Host": host}); resp.StatusCode != 200 {
			t.Errorf("Host %s: %d", host, resp.StatusCode)
		}
	}
	before := e.srv.sessions.count()
	resp := e.raw(b, "GET", "/login", nil, map[string]string{"Host": "evil.example"})
	body := bodyOf(resp)
	if resp.StatusCode != 421 || !strings.Contains(body, "evil.example") || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("evil.example: %d, cookie %q", resp.StatusCode, resp.Header.Get("Set-Cookie"))
	}
	if e.srv.sessions.count() != before {
		t.Error("a refused request created a session")
	}
	resp = e.raw(b, "GET", "/login", nil, map[string]string{"Host": "<b>x</b>.example"})
	if strings.Contains(bodyOf(resp), "<b>x</b>") {
		t.Error("the refused host is not escaped")
	}
	// A configured name, changed live.
	if resp := e.raw(b, "GET", "/login", nil, map[string]string{"Host": "backup.home.arpa"}); resp.StatusCode != 421 {
		t.Errorf("unconfigured name: %d", resp.StatusCode)
	}
	e.setHosts("backup.home.arpa")
	if resp := e.raw(b, "GET", "/login", nil, map[string]string{"Host": "backup.home.arpa:443"}); resp.StatusCode != 200 {
		t.Errorf("configured name: %d", resp.StatusCode)
	}
	// Only exact names: a name that ends or starts with an allowed one is
	// another name (a DNS-rebinding page may own it).
	for _, host := range []string{"evilbackup.home.arpa", "x.backup.home.arpa", "evillocalhost", "eviltestbox",
		"testbox.evil.example", "localhost.evil.example", "backup.home.arpa.evil.example"} {
		if resp := e.raw(b, "GET", "/login", nil, map[string]string{"Host": host}); resp.StatusCode != 421 {
			t.Errorf("Host %s: %d, want 421", host, resp.StatusCode)
		}
	}
}

func TestCrossOrigin(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	csrf := csrfOf(t, b.Get("/settings"), "box-form")
	form := url.Values{"csrf": {csrf}, "display_name": {"New name"}}
	for name, hdr := range map[string]map[string]string{
		"sec-fetch-site": {"Sec-Fetch-Site": "cross-site"},
		"origin":         {"Origin": "https://evil.example"},
		"referer":        {"Referer": "https://evil.example/page"},
		"http referer":   {"Referer": "http://" + strings.TrimPrefix(e.base, "https://") + "/settings"},
		// Sec-Fetch-Site same-origin with a disagreeing Origin.
		"same-origin, foreign origin": {"Sec-Fetch-Site": "same-origin", "Origin": "https://evil.example"},
		"origin null":                 {"Sec-Fetch-Site": "same-origin", "Origin": "null"},
		"origin other port":           {"Origin": "https://127.0.0.1:1"},
		"same-site":                   {"Sec-Fetch-Site": "same-site"},
	} {
		e.api.Calls()
		resp := e.raw(b, "POST", "/settings/box", form, hdr)
		if resp.StatusCode != 403 {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
		if c := e.api.Calls(); len(c) != 0 {
			t.Errorf("%s: API calls %v", name, c)
		}
	}
	for name, hdr := range map[string]map[string]string{
		"same-origin": {"Sec-Fetch-Site": "same-origin"},
		"origin":      {"Origin": e.base},
		"referer":     {"Referer": e.base + "/settings"},
		"none":        nil,
	} {
		if resp := e.raw(b, "POST", "/settings/box", form, hdr); resp.StatusCode != 303 {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
}

func TestBodyLimits(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	csrf := csrfOf(t, b.Get("/settings"), "box-form")
	resp := e.raw(b, "POST", "/settings/box", nil, map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 415 {
		t.Errorf("JSON body: %d", resp.StatusCode)
	}
	big := url.Values{"csrf": {csrf}, "display_name": {strings.Repeat("x", 70<<10)}}
	if resp := e.raw(b, "POST", "/settings/box", big, nil); resp.StatusCode != 413 {
		t.Errorf("large body: %d", resp.StatusCode)
	}
}

func TestPlainHTTPRedirect(t *testing.T) {
	e := newEnv(t, envOpts{})
	addr := strings.TrimPrefix(e.base, "https://")
	ask := func(host string) (*http.Response, string) {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		io.WriteString(c, "GET /friends HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	resp, _ := ask("192.168.1.10:8420")
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "https://192.168.1.10:8420/" {
		t.Errorf("plain HTTP: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	checkHeaders(t, "plain redirect", resp.Header)
	resp, body := ask("evil.example")
	if resp.StatusCode != 421 || !strings.Contains(body, "evil.example") {
		t.Errorf("plain HTTP, bad host: %d", resp.StatusCode)
	}
	checkHeaders(t, "plain 421", resp.Header)
	// TLS still works on the same port.
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	if Fingerprint(conn.ConnectionState().PeerCertificates[0].Raw) != e.srv.Info().CertSHA256 {
		t.Error("served certificate differs from Info")
	}
	conn.Close()
}

// TestNoStateChangeOnGet walks every GET route signed in and fails on any
// non-GET local API call or AdminStore update (the fake also fails on any
// /v1/web call).
func TestNoStateChangeOnGet(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	e.api.Calls()
	updates := e.admin.Updates()
	for _, path := range append(getRoutes, "/welcome", "/login", "/setup", "/static/style.css") {
		b.Get(path)
		for _, c := range e.api.Calls() {
			if c.Method != http.MethodGet {
				t.Errorf("GET %s made %s %s", path, c.Method, c.Path)
			}
		}
	}
	if e.admin.Updates() != updates {
		t.Error("a GET changed the admin record")
	}
	// HEAD neither, and GET or HEAD on a POST-only address changes
	// nothing (405), /logout included.
	for _, path := range getRoutes {
		e.raw(b, "HEAD", path, nil, nil)
	}
	for _, path := range postRoutes {
		for _, m := range []string{"GET", "HEAD"} {
			resp := e.raw(b, m, path, nil, nil)
			if path != "/accept" && path != "/invite" && path != "/sets/new" && !strings.HasPrefix(path, "/welcome/") &&
				path != "/recovery/import" && !strings.HasSuffix(path, "/edit") && !strings.HasSuffix(path, "/delete") && !strings.HasSuffix(path, "/restore") &&
				resp.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: %d", m, path, resp.StatusCode)
			}
		}
	}
	for _, c := range e.api.Calls() {
		if c.Method != http.MethodGet {
			t.Errorf("HEAD or GET made %s %s", c.Method, c.Path)
		}
	}
	if e.admin.Updates() != updates {
		t.Error("a GET or HEAD changed the admin record")
	}
	if !strings.HasSuffix(b.Get("/friends").URL, "/friends") {
		t.Error("GET /logout signed the session out")
	}
}

// postRoutes are every POST route.
var postRoutes = []string{
	"/logout", "/welcome/name", "/welcome/folders", "/welcome/folders/skip", "/welcome/finish",
	"/invite", "/invites/" + inviteID + "/cancel", "/accept",
	"/sets/new", "/sets/" + setID + "/edit", "/sets/" + setID + "/delete", "/sets/" + setID + "/run",
	"/sets/" + setID + "/resume", "/sets/" + setID + "/restore", "/restores/" + jobID + "/cancel",
	"/recovery/sheet", "/recovery/challenge", "/recovery/confirm", "/recovery/import", "/recovery/adopt",
	"/settings/box", "/settings/network", "/settings/forwarder", "/settings/alerts", "/settings/alerts/test",
	"/settings/web", "/settings/web/acme", "/settings/password",
	// The owner follow-ups (contracts §23.11).
	"/settings/storing", "/friends/" + partnerID + "/removal/dismiss",
}

func TestCSRF(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	other := e.browser()
	e.login(other)
	otherToken := csrfOf(t, other.Get("/settings"), "box-form")
	e.api.Calls()
	updates := e.admin.Updates()
	for _, path := range postRoutes {
		for name, tok := range map[string][]string{"none": nil, "other session": {otherToken}, "wrong": {"x" + otherToken[1:]}} {
			form := url.Values{"password": {testPassword}, "current": {testPassword}}
			if tok != nil {
				form["csrf"] = tok
			}
			resp := e.raw(b, "POST", path, form, nil)
			if resp.StatusCode != 403 {
				t.Errorf("POST %s with %s token: %d", path, name, resp.StatusCode)
			}
		}
	}
	if c := e.api.Calls(); len(c) != 0 {
		t.Errorf("API calls without a valid token: %v", c)
	}
	if e.admin.Updates() != updates {
		t.Error("the admin record changed without a valid token")
	}
	// Login and setup need the anonymous session's token.
	anon := e.browser()
	p := anon.Get("/login")
	if resp := e.raw(anon, "POST", "/login", url.Values{"password": {testPassword}}, nil); resp.StatusCode != 403 {
		t.Errorf("login without a token: %d", resp.StatusCode)
	}
	if resp := e.raw(anon, "POST", "/login", url.Values{"password": {testPassword}, "csrf": {otherToken}}, nil); resp.StatusCode != 403 {
		t.Errorf("login with another session's token: %d", resp.StatusCode)
	}
	if resp := e.raw(anon, "POST", "/login", url.Values{"password": {testPassword}, "csrf": {csrfOf(t, p, "login-form")}}, nil); resp.StatusCode != 303 {
		t.Errorf("login with its token: %d", resp.StatusCode)
	}
	f := newEnv(t, envOpts{noAdmin: true, empty: true})
	fb := f.browser()
	f.api.Calls()
	if resp := f.raw(fb, "POST", "/setup", url.Values{"token": {f.setupToken()}, "password": {testPassword}, "password2": {testPassword}}, nil); resp.StatusCode != 403 {
		t.Errorf("setup without a token: %d", resp.StatusCode)
	}
	if !f.srv.firstRun() {
		t.Error("setup without a CSRF token set the password")
	}
	// A POST on a route the gate would redirect is still a 403 without a
	// session: /login in S0, /setup once a password exists.
	if resp := f.raw(f.browser(), "POST", "/login", url.Values{"password": {testPassword}}, nil); resp.StatusCode != 403 {
		t.Errorf("POST /login in S0 without a session: %d", resp.StatusCode)
	}
	if resp := e.raw(e.browser(), "POST", "/setup", url.Values{"token": {"x"}, "password": {testPassword}, "password2": {testPassword}}, nil); resp.StatusCode != 403 {
		t.Errorf("POST /setup after setup without a session: %d", resp.StatusCode)
	}
}

func (e *env) setupToken() string {
	tok, _ := e.srv.SetupToken()
	return tok
}

// count is the number of sessions (tests).
func (st *sessionStore) count() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.byID)
}
