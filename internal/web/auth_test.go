package web

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPasswordHashFormat(t *testing.T) {
	h, err := HashPassword(testPassword, &KDFParams{MemoryKiB: 8 << 10, Time: 1, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^\$argon2id\$v=19\$m=8192,t=1,p=1\$([A-Za-z0-9+/]+)\$([A-Za-z0-9+/]+)$`)
	m := re.FindStringSubmatch(h.Reveal())
	if m == nil {
		t.Fatalf("not a PHC string: %s", h.Reveal())
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(m[1])
	key, err2 := base64.RawStdEncoding.DecodeString(m[2])
	if err1 != nil || err2 != nil || len(salt) != 16 || len(key) != 32 {
		t.Fatalf("salt %d, key %d bytes", len(salt), len(key))
	}
	// The default parameters (RFC 9106 second option).
	d, err := HashPassword(testPassword, nil)
	if err != nil || !strings.HasPrefix(d.Reveal(), "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("default parameters: %v", err)
	}
	// Redaction (contracts §0.3).
	for _, s := range []string{h.String(), fmt.Sprintf("%v %s %q %#v %x", h, h, h, h, h)} {
		if strings.Contains(s, "argon2") {
			t.Errorf("printed hash: %s", s)
		}
	}
	b, _ := h.MarshalText()
	if string(b) != "(password hash)" || h.LogValue().String() != "(password hash)" {
		t.Error("marshal or log value not redacted")
	}
	// Verify right and wrong through a server.
	admin := &memAdmin{rec: AdminRecord{PasswordHash: h, PasswordSetAt: time.Now()}}
	s := &Server{admin: admin, kdf: KDFParams{MemoryKiB: 8 << 10, Time: 1, Threads: 1}, hashSem: make(chan struct{}, 1), log: slog.New(slog.DiscardHandler)}
	if ok, err := s.checkPassword(context.Background(), testPassword); !ok || err != nil {
		t.Errorf("right password refused: %v", err)
	}
	if ok, _ := s.checkPassword(context.Background(), testPassword+"x"); ok {
		t.Error("wrong password accepted")
	}
	// The comparison is constant-time (source check).
	src := mustRead(t, "auth.go")
	if !strings.Contains(src, "subtle.ConstantTimeCompare(got, parsed.key)") {
		t.Error("verification does not use subtle.ConstantTimeCompare")
	}
}

func TestRehashOnLogin(t *testing.T) {
	old, _ := hashWith(testPassword, KDFParams{MemoryKiB: 8 << 10, Time: 2, Threads: 1})
	e := newEnv(t, envOpts{admin: AdminRecord{PasswordHash: old, PasswordSetAt: time.Now(), WizardDoneAt: time.Now()}})
	b := e.browser()
	e.login(b)
	got := e.admin.Admin().PasswordHash
	if got == old || !strings.Contains(got.Reveal(), "m=64,t=1,p=1") {
		t.Fatalf("not re-hashed with the current parameters")
	}
	n := e.admin.Updates()
	e.login(e.browser())
	if e.admin.Updates() != n {
		t.Error("re-hashed again with the same parameters")
	}
}

func TestDamagedHashRefused(t *testing.T) {
	for _, h := range []string{
		"garbage",
		"$argon2id$v=19$m=4194304,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$" + strings.Repeat("A", 43), // 4 GiB
		"$argon2id$v=19$m=65536,t=99,p=4$c2FsdHNhbHRzYWx0c2FsdA$" + strings.Repeat("A", 43),
		"$argon2id$v=18$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$" + strings.Repeat("A", 43),
		"$argon2i$v=19$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$" + strings.Repeat("A", 43),
	} {
		e := newEnv(t, envOpts{admin: AdminRecord{PasswordHash: PasswordHash(h), PasswordSetAt: time.Now(), WizardDoneAt: time.Now()}})
		b := e.browser()
		p := b.Submit(b.Get("/login"), "login-form", url.Values{"password": {testPassword}})
		if p.Status != http.StatusForbidden {
			t.Errorf("damaged hash %.20s: status %d", h, p.Status)
		}
		if e.srv.hashCount.Load() != 0 {
			t.Errorf("damaged hash %.20s: a hash was computed", h)
		}
		if strings.Count(e.logs.String(), "the stored admin password hash is damaged") != 1 {
			t.Errorf("damaged hash not logged once")
		}
	}
}

func TestPasswordPolicy(t *testing.T) {
	for _, tc := range []struct {
		pw, again string
		ok        bool
	}{
		{"correct horse", "correct horse", true},
		{"twelve chars", "twelve chars", true},
		{"short", "short", false},
		{"elevenchars", "elevenchars", false},
		{"ünïcødé-çhärs", "ünïcødé-çhärs", true},
		{strings.Repeat(" ", 20), strings.Repeat(" ", 20), false},
		{strings.Repeat("x", 1025), strings.Repeat("x", 1025), false},
		{"correct horse", "correct horsE", false},
		{"\xff\xfe invalid utf8 x", "\xff\xfe invalid utf8 x", false},
	} {
		err := checkPolicy(tc.pw, tc.again)
		if (err == nil) != tc.ok {
			t.Errorf("policy(%q): %v", tc.pw, err)
		}
		if err != nil && strings.Contains(err.Error(), tc.pw) {
			t.Errorf("the error contains the password")
		}
	}
}

func TestHashConcurrency(t *testing.T) {
	s := &Server{kdf: cheapKDF, hashSem: make(chan struct{}, 1)}
	release, err := s.acquireHash(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.acquireHash(ctx); err != errBusy {
		t.Fatalf("second hash while the first runs: %v", err)
	}
	release()
	r2, err := s.acquireHash(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r2()
	// The 503 page.
	e := newEnv(t, envOpts{})
	b := e.browser()
	p := b.Get("/login")
	e.srv.hashSem <- struct{}{}
	old := hashWaitTest(10 * time.Millisecond)
	defer hashWaitTest(old)
	p = b.Submit(p, "login-form", url.Values{"password": {testPassword}})
	<-e.srv.hashSem
	if p.Status != http.StatusServiceUnavailable {
		t.Errorf("busy: %d", p.Status)
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	p := b.Get("/login")
	csrf := csrfOf(t, p, "login-form")
	try := func(pw string) *http.Response {
		return e.raw(b, "POST", "/login", url.Values{"csrf": {csrf}, "password": {pw}}, nil)
	}
	for i := 0; i < 5; i++ {
		if r := try("wrong password!"); r.StatusCode != 403 {
			t.Fatalf("attempt %d: %d", i+1, r.StatusCode)
		}
	}
	hashes := e.srv.hashCount.Load()
	r := try(testPassword)
	if r.StatusCode != 429 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("6th attempt: %d, Retry-After %q", r.StatusCode, r.Header.Get("Retry-After"))
	}
	if !strings.Contains(bodyOf(r), "bwf web password") {
		t.Error("the 429 page does not name bwf web password")
	}
	if e.srv.hashCount.Load() != hashes {
		t.Error("a hash was computed for a rate-limited attempt")
	}
	// A token comes back after 60 s.
	e.clock.Advance(61 * time.Second)
	if r := try(testPassword); r.StatusCode != 303 {
		t.Fatalf("after 60 s: %d", r.StatusCode)
	}
	// Success refilled the source: 5 more attempts.
	b2 := e.browser()
	csrf = csrfOf(t, b2.Get("/login"), "login-form")
	for i := 0; i < 5; i++ {
		if r := e.raw(b2, "POST", "/login", url.Values{"csrf": {csrf}, "password": {"wrong password!"}}, nil); r.StatusCode != 403 {
			t.Fatalf("after success, attempt %d: %d", i+1, r.StatusCode)
		}
	}
	// SetPassword refills both buckets.
	if err := e.srv.SetPassword(testPassword); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.srv.limits.take("127.0.0.1"); !ok {
		t.Error("SetPassword did not refill the source bucket")
	}
	// The global bucket: 20 attempts across sources.
	l := newLimiter(e.clock.Now)
	for i := 0; i < 20; i++ {
		if ok, _ := l.take(fmt.Sprintf("10.0.0.%d", i)); !ok {
			t.Fatalf("global attempt %d refused", i+1)
		}
	}
	if ok, wait := l.take("10.0.1.1"); ok || wait < time.Second {
		t.Errorf("21st attempt across sources: %v %v", ok, wait)
	}
	e.clock.Advance(31 * time.Second)
	if ok, _ := l.take("10.0.1.1"); !ok {
		t.Error("the global bucket did not refill after 30 s")
	}
	// IPv6 sources share a /64.
	if sourceKey("[2001:db8::1]:5000") != sourceKey("[2001:db8::2]:6000") || sourceKey("[2001:db8:0:1::1]:1") == sourceKey("[2001:db8::1]:1") {
		t.Error("IPv6 /64 source keys")
	}
}

func TestSetupToken(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	tok, ok := e.srv.SetupToken()
	if !ok || !regexp.MustCompile(`^([a-z2-7]{4}-){7}[a-z2-7]{4}$`).MatchString(tok) {
		t.Fatalf("token %q", tok)
	}
	if !e.srv.setupTokenOK(strings.ToUpper(strings.ReplaceAll(tok, "-", " "))) {
		t.Error("normalisation")
	}
	// S0: every page leads to /setup.
	b := e.browser()
	if p := b.Get("/friends"); !strings.HasSuffix(p.URL, "/setup") {
		t.Errorf("S0 /friends went to %s", p.URL)
	}
	if p := b.Get("/login"); !strings.HasSuffix(p.URL, "/setup") {
		t.Errorf("S0 /login went to %s", p.URL)
	}
	p := b.Get("/setup")
	bad := b.Submit(p, "setup-form", url.Values{"token": {"aaaa-bbbb"}, "password": {testPassword}, "password2": {testPassword}})
	if bad.Status != 403 || !e.srv.firstRun() {
		t.Fatalf("wrong token: %d", bad.Status)
	}
	if f := bad.Forms()["setup-form"]; f.Fields.Get("token") != "" || f.Fields.Get("password") != "" {
		t.Error("the token or password was re-filled")
	}
	ok2, _ := e.srv.limits.take("127.0.0.1")
	_ = ok2
	good := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {tok}, "password": {testPassword}, "password2": {testPassword}})
	if good.Status != 200 || !strings.HasSuffix(good.URL, "/welcome/name") {
		t.Fatalf("setup: %d at %s", good.Status, good.URL)
	}
	if _, ok := e.srv.SetupToken(); ok || e.srv.firstRun() {
		t.Error("the token survived the password")
	}
	if p := b.Get("/setup"); strings.HasSuffix(p.URL, "/setup") {
		t.Error("/setup still answers after the password was set")
	}
	// Logged exactly once (at Run), never elsewhere.
	logs := e.logs.String()
	if strings.Count(logs, tok) != 1 || !strings.Contains(logs, "setup_token="+tok) {
		t.Errorf("token in the log %d times", strings.Count(logs, tok))
	}
	if strings.Contains(good.URL, tok) {
		t.Error("token in a URL")
	}
	// A new server with no password makes a different token.
	e2 := newEnv(t, envOpts{noAdmin: true, empty: true})
	if tok2, _ := e2.srv.SetupToken(); tok2 == tok {
		t.Error("the same token twice")
	}
	// SetPassword voids it.
	if err := e2.srv.SetPassword(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, ok := e2.srv.SetupToken(); ok {
		t.Error("SetPassword did not void the token")
	}
	if p := e2.browser().Get("/setup"); !strings.HasSuffix(p.URL, "/login") {
		t.Errorf("/setup after SetPassword: %s", p.URL)
	}
}

func TestSessionExpiry(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	signedIn := func() bool { return strings.HasSuffix(b.Get("/friends").URL, "/friends") }
	// Idle 30 min.
	e.clock.Advance(29 * time.Minute)
	if !signedIn() {
		t.Fatal("signed out before 30 idle minutes")
	}
	e.clock.Advance(30 * time.Minute)
	if signedIn() {
		t.Fatal("still signed in after 30 idle minutes")
	}
	// Absolute 12 h, even when active.
	e.login(b)
	for i := 0; i < 25; i++ {
		e.clock.Advance(29 * time.Minute)
		if i < 24 && !signedIn() {
			t.Fatalf("signed out after %d active half hours", i+1)
		}
	}
	if signedIn() {
		t.Fatal("still signed in after 12 hours")
	}
	// Anonymous: stateless, valid for an hour, signed by this store only.
	st := newSessionStore(e.clock.Now)
	a, c := st.newAnon()
	e.clock.Advance(59 * time.Minute)
	if got := st.get(c); got == nil || got.csrf != a.csrf || got.authenticated {
		t.Fatal("anonymous session gone before an hour")
	}
	e.clock.Advance(2 * time.Minute)
	if st.get(c) != nil {
		t.Fatal("anonymous session alive after an hour")
	}
	_, c = st.newAnon()
	if other := newSessionStore(e.clock.Now); other.get(c) != nil {
		t.Error("another store accepted the anonymous cookie")
	}
	for _, bad := range []string{c[:len(c)-2] + "AA", "a." + c[2:10], "a.x.y", c + "x"} {
		if st.get(bad) != nil {
			t.Errorf("a damaged anonymous cookie %q was accepted", bad)
		}
	}
	if st.count() != 0 {
		t.Errorf("anonymous sessions are stored: %d", st.count())
	}
	// The signed-in cap, with eviction of the least recently used.
	st = newSessionStore(e.clock.Now)
	_, first := st.create(e.clock.Now(), false)
	for i := 0; i < maxAuth; i++ {
		e.clock.Advance(time.Second)
		st.create(e.clock.Now(), false)
	}
	if st.get(first) != nil || st.signedIn() != maxAuth {
		t.Errorf("signed-in cap: %d", st.signedIn())
	}
	// The janitor sweeps.
	e.clock.Advance(13 * time.Hour)
	st.sweep()
	if st.count() != 0 {
		t.Errorf("sweep left %d", st.count())
	}
}

func TestSessionRotation(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	cookieOf := func() string {
		u, _ := url.Parse(e.base)
		for _, c := range b.HTTPClient().Jar.Cookies(u) {
			if c.Name == cookieName {
				return c.Value
			}
		}
		return ""
	}
	p := b.Get("/setup")
	anon := cookieOf()
	b.Submit(p, "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	afterSetup := cookieOf()
	// The anonymous cookie stays a valid anonymous session (it is
	// stateless), but the signed-in session has a new value.
	if old := e.srv.sessions.get(anon); anon == "" || afterSetup == anon || old == nil || old.authenticated {
		t.Fatal("setup did not rotate the session")
	}
	b.Submit(b.Get("/settings"), "logout-form", nil)
	e.login(b)
	afterLogin := cookieOf()
	if afterLogin == afterSetup || e.srv.sessions.get(afterSetup) != nil {
		t.Fatal("login did not rotate the session")
	}
	p = b.Submit(b.Get("/settings"), "password-form", url.Values{"current": {testPassword}, "password": {"another good password"}, "password2": {"another good password"}})
	if p.Status != 200 || !strings.HasSuffix(p.URL, "/settings") {
		t.Fatalf("password change: %d %s", p.Status, p.URL)
	}
	if afterChange := cookieOf(); afterChange == afterLogin || e.srv.sessions.get(afterLogin) != nil {
		t.Fatal("password change did not rotate the session")
	}
	if msg, _ := p.ByID("flash"); !strings.Contains(msg, "password was changed") {
		t.Errorf("flash %q", msg)
	}
}

func TestLogoutAndRevocation(t *testing.T) {
	e := newEnv(t, envOpts{})
	a, b := e.browser(), e.browser()
	e.login(a)
	e.login(b)
	p := a.Submit(a.Get("/"), "logout-form", nil)
	if !strings.HasSuffix(p.URL, "/login") || strings.HasSuffix(a.Get("/friends").URL, "/friends") {
		t.Fatal("logout")
	}
	if !strings.HasSuffix(b.Get("/friends").URL, "/friends") {
		t.Fatal("logout signed out another session")
	}
	// A password change signs every other session out.
	e.login(a)
	a.Submit(a.Get("/settings"), "password-form", url.Values{"current": {testPassword}, "password": {"another good password"}, "password2": {"another good password"}})
	if strings.HasSuffix(b.Get("/friends").URL, "/friends") {
		t.Fatal("the other session survived the password change")
	}
	if !strings.HasSuffix(a.Get("/friends").URL, "/friends") {
		t.Fatal("the changing session was signed out")
	}
	// A POST with an ended session: 403 "session ended", not a redirect.
	csrf := csrfOf(t, b.Get("/login"), "login-form")
	resp := e.raw(b, "POST", "/settings/box", url.Values{"csrf": {csrf}}, nil)
	if resp.StatusCode != 403 || !strings.Contains(bodyOf(resp), "Your session has ended") {
		t.Errorf("POST after revocation: %d", resp.StatusCode)
	}
	// LogoutAll.
	if n := e.srv.LogoutAll(); n != 1 {
		t.Errorf("LogoutAll: %d", n)
	}
	if strings.HasSuffix(a.Get("/friends").URL, "/friends") {
		t.Fatal("LogoutAll left a session")
	}
}

func TestCookieAttributes(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	resp := e.raw(b, "GET", "/login", nil, nil)
	sc := resp.Header.Get("Set-Cookie")
	// An anonymous cookie: "a.", 24 bytes of nonce and time, ".", a
	// 32-byte MAC, all base64url.
	re := regexp.MustCompile(`^__Host-bwf_session=a\.[A-Za-z0-9_-]{32}\.[A-Za-z0-9_-]{43}; Path=/; HttpOnly; Secure; SameSite=Strict$`)
	if !re.MatchString(sc) {
		t.Errorf("Set-Cookie %q", sc)
	}
	// A signed-in cookie: 32 random bytes.
	e.login(b)
	for _, c := range b.HTTPClient().Jar.Cookies(mustURL(t, e.base)) {
		if c.Name == cookieName && !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(c.Value) {
			t.Errorf("signed-in cookie %q", c.Value)
		}
	}
	// Logout expires it.
	csrf := csrfOf(t, b.Get("/"), "logout-form")
	resp = e.raw(b, "POST", "/logout", url.Values{"csrf": {csrf}}, nil)
	if sc := resp.Header.Get("Set-Cookie"); !strings.Contains(sc, "Max-Age=0") || !strings.HasPrefix(sc, "__Host-bwf_session=;") {
		t.Errorf("logout Set-Cookie %q", sc)
	}
}

func mustRead(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// hashWaitTest replaces hashWait for a test and returns the old value.
func hashWaitTest(d time.Duration) time.Duration {
	old := hashWaitVar
	hashWaitVar = d
	return old
}

// TestSetupChargesOnlyTheTokenCheck: a password refused by the policy
// costs no attempt; unknown static files are 404 in every state.
func TestSetupChargesOnlyTheTokenCheck(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	for i := 0; i < 8; i++ {
		p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {e.setupToken()}, "password": {"short"}, "password2": {"short"}})
		if p.Status != 400 {
			t.Fatalf("policy failure %d: %d", i+1, p.Status)
		}
	}
	for i := 0; i < 4; i++ {
		b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {"wrong"}, "password": {testPassword}, "password2": {testPassword}})
	}
	p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	if p.Status != 200 || !strings.HasSuffix(p.URL, "/welcome/name") {
		t.Fatalf("setup after policy failures: %d %s", p.Status, p.URL)
	}
	anon := newEnv(t, envOpts{noAdmin: true, empty: true})
	if resp := anon.raw(anon.browser(), "GET", "/static/nothing.txt", nil, nil); resp.StatusCode != 404 {
		t.Errorf("unknown static file in S0: %d", resp.StatusCode)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
