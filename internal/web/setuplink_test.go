package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// The setup link and the link's destination (contracts §28.2).

// s0Env is a device on plain HTTP with no admin password yet (S0). Its
// events are kept in *events.
func s0Env(t *testing.T) (*env, *eventLog) {
	t.Helper()
	ev := &eventLog{}
	e := newEnv(t, envOpts{noAdmin: true, empty: true, configure: func(c *Config) {
		c.Role, c.PlainHTTP = RoleDevice, true
		c.Event = ev.add
	}})
	return e, ev
}

type eventLog struct {
	mu   sync.Mutex
	msgs []string
}

func (l *eventLog) add(m string) { l.mu.Lock(); l.msgs = append(l.msgs, m); l.mu.Unlock() }
func (l *eventLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.msgs, "\n")
}

// mintTo waits for the listener, then makes a link to next.
func mintTo(t *testing.T, e *env, next string) (link string, setup bool) {
	t.Helper()
	mint(t, e) // waits until the server listens (and makes a link)
	link, _, setup, err := e.srv.NewSignInLinkFor(-1, next)
	if err != nil {
		t.Fatal(err)
	}
	return link, setup
}

// redeemSetup opens a setup link in b and checks the answer: 200, a page
// that leads to /setup, a new anonymous cookie.
func redeemSetup(t *testing.T, b *webtest.Browser, link string) {
	t.Helper()
	resp, body := open(t, b, link, map[string]string{"Sec-Fetch-Mode": "navigate"})
	checkDone(t, resp, body, "/setup")
	if !strings.Contains(body, "Choose a password for bwf.") {
		t.Errorf("setup link page:\n%s", body)
	}
	c := sessionCookieOf(resp, plainCookieName)
	if c == nil || !strings.HasPrefix(c.Value, anonPrefix) {
		t.Fatalf("no anonymous cookie after a setup link: %+v", c)
	}
}

// grantPost posts the granted setup form with these passwords, without
// following the redirect.
func grantPost(t *testing.T, e *env, b *webtest.Browser, csrf, pw, pw2 string) *http.Response {
	t.Helper()
	return e.raw(b, "POST", "/setup", url.Values{"csrf": {csrf}, "password": {pw}, "password2": {pw2}}, nil)
}

// setupForm loads /setup and returns the page and its form's CSRF token.
func setupForm(t *testing.T, b *webtest.Browser) (*webtest.Page, string) {
	t.Helper()
	p := b.Get("/setup")
	if p.Status != http.StatusOK {
		t.Fatalf("/setup: %d", p.Status)
	}
	return p, csrfOf(t, p, "setup-form")
}

func untouchedLimits(t *testing.T, e *env) {
	t.Helper()
	l := e.srv.limits
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sources) != 0 || l.global.tokens != l.global.capacity {
		t.Errorf("the rate limits were charged: %d sources, %v of %v global tokens", len(l.sources), l.global.tokens, l.global.capacity)
	}
}

func grantCount(e *env) int {
	e.srv.sessions.mu.Lock()
	defer e.srv.sessions.mu.Unlock()
	return len(e.srv.sessions.grants)
}

func linkCount(e *env) int {
	e.srv.sessions.mu.Lock()
	defer e.srv.sessions.mu.Unlock()
	return len(e.srv.sessions.links)
}

// TestSetupGrantFlow: a setup link with a destination, redeemed; the
// session is anonymous with a grant; /setup has no token field; the
// password alone signs in and leads to the destination; the links, the
// grants and the setup token are void; an event; no secret in the log.
func TestSetupGrantFlow(t *testing.T) {
	e, ev := s0Env(t)
	link, setup := mintTo(t, e, "/welcome/folders")
	if !setup {
		t.Fatal("a link made in S0 is not a setup link")
	}
	b := e.browser()
	redeemSetup(t, b, link)
	if n := e.srv.sessions.signedIn(); n != 0 {
		t.Fatalf("a setup link signed %d sessions in", n)
	}
	if grantCount(e) != 1 {
		t.Fatalf("%d grants", grantCount(e))
	}
	p, csrf := setupForm(t, b)
	if _, ok := p.ByID("setup-granted"); !ok || p.Forms()["setup-form"].Fields.Has("token") || strings.Contains(p.Body, `name="token"`) {
		t.Fatalf("the granted setup page has a token field or lacks its text:\n%s", p.Body)
	}
	if !strings.Contains(p.Body, "on this computer") {
		t.Errorf("a client's text should say \"on this computer\"")
	}
	resp := grantPost(t, e, b, csrf, testPassword, testPassword)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/welcome/folders" {
		t.Fatalf("grant post: %d %s\n%s", resp.StatusCode, resp.Header.Get("Location"), bodyOf(resp))
	}
	if e.srv.firstRun() {
		t.Fatal("no password stored")
	}
	if ok, _ := e.srv.checkPassword(context.Background(), testPassword); !ok {
		t.Fatal("the stored password is not the one chosen")
	}
	if n := e.srv.sessions.signedIn(); n != 1 {
		t.Fatalf("%d signed-in sessions after the grant post", n)
	}
	if r := e.raw(b, "GET", "/login", nil, nil); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/" {
		t.Errorf("not signed in after the grant post: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if linkCount(e) != 0 || grantCount(e) != 0 {
		t.Errorf("links %d, grants %d after the password was set", linkCount(e), grantCount(e))
	}
	if _, ok := e.srv.SetupToken(); ok {
		t.Error("the setup token still works")
	}
	if !strings.Contains(ev.all(), "The web UI admin password was set.") {
		t.Errorf("events: %q", ev.all())
	}
	logs := e.logs.String()
	for _, want := range []string{"a one-time setup link was made", "a one-time setup link was used", "web UI admin password set after a one-time setup link"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q", want)
		}
	}
	for _, secret := range []string{tokenOf(t, link), "signin?", testPassword, "/welcome/folders"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	untouchedLimits(t, e)
}

// TestSetupLinkKindFixedAtMint: a setup link made in S0 can no longer be
// used once a password was set with the setup token; and, past the void
// (a hash written directly), it is still refused and the hash unchanged.
func TestSetupLinkKindFixedAtMint(t *testing.T) {
	e, _ := s0Env(t)
	link, _ := mintTo(t, e, "")
	tok, ok := e.srv.SetupToken()
	if !ok {
		t.Fatal("no setup token")
	}
	b := e.browser()
	p := b.Get("/setup")
	p = b.Submit(p, "setup-form", url.Values{"token": {tok}, "password": {testPassword}, "password2": {testPassword}})
	if p.Status != http.StatusOK || !strings.Contains(p.URL, "/welcome") {
		t.Fatalf("setup with the token: %d at %s", p.Status, p.URL)
	}
	hash := e.admin.Admin().PasswordHash
	resp, _ := open(t, e.browser(), link, nil)
	if resp.StatusCode != http.StatusForbidden || e.admin.Admin().PasswordHash != hash || grantCount(e) != 0 {
		t.Fatalf("the setup link after setup: %d, hash changed %v, %d grants", resp.StatusCode, e.admin.Admin().PasswordHash != hash, grantCount(e))
	}

	// The second line: a setup link that survives the void (a password
	// stored by another path) is refused at use.
	e2, _ := s0Env(t)
	link2, _ := mintTo(t, e2, "")
	h, err := hashWith("another good password", cheapKDF)
	if err != nil {
		t.Fatal(err)
	}
	e2.admin.UpdateAdmin(func(a *AdminRecord) error { a.PasswordHash = h; return nil })
	resp, body := open(t, e2.browser(), link2, nil)
	if resp.StatusCode != http.StatusForbidden || e2.admin.Admin().PasswordHash != h || grantCount(e2) != 0 {
		t.Fatalf("a surviving setup link: %d, %d grants\n%s", resp.StatusCode, grantCount(e2), body)
	}
	if !strings.Contains(e2.logs.String(), "reason=expired_or_used") {
		t.Errorf("refusal not logged as expired_or_used:\n%s", e2.logs)
	}
}

// TestSignInLinkNeverGrants: a link made after setup signs in (with no
// "password just entered" credit) and makes no grant; /setup is closed.
func TestSignInLinkNeverGrants(t *testing.T) {
	e := plainEnv(t)
	link, setup := mintTo(t, e, "")
	if setup {
		t.Fatal("a link made after setup is a setup link")
	}
	b := e.browser()
	resp, body := open(t, b, link, nil)
	checkDone(t, resp, body, "/")
	if grantCount(e) != 0 {
		t.Fatalf("%d grants after a sign-in link", grantCount(e))
	}
	e.srv.sessions.mu.Lock()
	for _, s := range e.srv.sessions.byID {
		if !s.authAt.IsZero() {
			t.Errorf("a link session has authAt %s", s.authAt)
		}
	}
	e.srv.sessions.mu.Unlock()
	if r := e.raw(b, "GET", "/setup", nil, nil); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/login" {
		t.Errorf("/setup after setup: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
}

// TestSetupGrantExpired: after 10 minutes the grant gives the token form
// with the note, on the page and on a post; nothing is charged.
func TestSetupGrantExpired(t *testing.T) {
	e, _ := s0Env(t)
	link, _ := mintTo(t, e, "")
	b := e.browser()
	redeemSetup(t, b, link)
	e.clock.Advance(SetupGrantLifetime)
	p := b.Get("/setup")
	if note, _ := p.ByID("setup-note"); !strings.Contains(note, "The link from the tray has expired.") || !strings.Contains(p.Body, `name="token"`) {
		t.Fatalf("expired grant page:\n%s", p.Body)
	}
	if grantCount(e) != 0 {
		t.Errorf("the expired grant was not cleared")
	}

	// Expired between the page and the post.
	link, _ = mintTo(t, e, "")
	b = e.browser()
	redeemSetup(t, b, link)
	_, csrf := setupForm(t, b)
	e.clock.Advance(SetupGrantLifetime + time.Second)
	resp := grantPost(t, e, b, csrf, testPassword, testPassword)
	body := bodyOf(resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "The link from the tray has expired.") || !strings.Contains(body, `name="token"`) {
		t.Fatalf("post after expiry: %d\n%s", resp.StatusCode, body)
	}
	if !e.srv.firstRun() {
		t.Fatal("a password was stored with an expired grant")
	}
	untouchedLimits(t, e)
}

// TestSetupGrantNoCharge: many grant posts with a too-short password do
// not touch the rate limits.
func TestSetupGrantNoCharge(t *testing.T) {
	e, _ := s0Env(t)
	link, _ := mintTo(t, e, "")
	b := e.browser()
	redeemSetup(t, b, link)
	_, csrf := setupForm(t, b)
	for i := 0; i < 30; i++ {
		resp := grantPost(t, e, b, csrf, "short", "short")
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("post %d: %d", i, resp.StatusCode)
		}
		if i == 0 && strings.Contains(bodyOf(resp), `name="token"`) {
			t.Fatal("a policy error lost the grant's form")
		}
	}
	untouchedLimits(t, e)
	if grantCount(e) != 1 || !e.srv.firstRun() {
		t.Errorf("grants %d, first run %v", grantCount(e), e.srv.firstRun())
	}
}

// TestSetupTokenStillWorks: the token path is unchanged, and it now voids
// an unspent setup link and any grant.
func TestSetupTokenStillWorks(t *testing.T) {
	e, _ := s0Env(t)
	granted, _ := mintTo(t, e, "")
	redeemSetup(t, e.browser(), granted)
	unspent, _ := mintTo(t, e, "")
	if linkCount(e) == 0 || grantCount(e) != 1 {
		t.Fatalf("links %d, grants %d", linkCount(e), grantCount(e))
	}
	tok, _ := e.srv.SetupToken()
	b := e.browser()
	p := b.Get("/setup")
	if !strings.Contains(p.Body, `name="token"`) {
		t.Fatal("no token field without a grant")
	}
	p = b.Submit(p, "setup-form", url.Values{"token": {tok}, "password": {testPassword}, "password2": {testPassword}})
	if p.Status != http.StatusOK || !strings.Contains(p.URL, "/welcome") {
		t.Fatalf("setup with the token: %d at %s", p.Status, p.URL)
	}
	if linkCount(e) != 0 || grantCount(e) != 0 {
		t.Errorf("links %d, grants %d after the token path", linkCount(e), grantCount(e))
	}
	if resp, _ := open(t, e.browser(), unspent, nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the unspent link after setup: %d", resp.StatusCode)
	}
}

// TestSetupGrantRace: bwf web password sets a password after the grant
// was made: the grant post goes to /login and the hash is the one bwf web
// password set. The handler itself also refuses to replace a hash.
func TestSetupGrantRace(t *testing.T) {
	e, _ := s0Env(t)
	link, _ := mintTo(t, e, "")
	b := e.browser()
	redeemSetup(t, b, link)
	_, csrf := setupForm(t, b)
	const other = "the password from bwf web"
	if err := e.srv.SetPassword(other); err != nil {
		t.Fatal(err)
	}
	hash := e.admin.Admin().PasswordHash
	resp := grantPost(t, e, b, csrf, testPassword, testPassword)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" || e.admin.Admin().PasswordHash != hash {
		t.Fatalf("grant post after bwf web password: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if grantCount(e) != 0 {
		t.Errorf("bwf web password left %d grants", grantCount(e))
	}

	// The compare-and-set inside the handler: a hash that appears after
	// the first-run gate is never replaced.
	e2, _ := s0Env(t)
	h, err := hashWith(other, cheapKDF)
	if err != nil {
		t.Fatal(err)
	}
	e2.admin.UpdateAdmin(func(a *AdminRecord) error { a.PasswordHash = h; return nil })
	form := url.Values{"password": {testPassword}, "password2": {testPassword}}
	req := httptest.NewRequest("POST", "/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e2.srv.setupWithGrant(rec, req, &reqCtx{}, setupGrant{until: e2.clock.Now().Add(time.Minute)})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" || e2.admin.Admin().PasswordHash != h {
		t.Fatalf("setupWithGrant over a hash: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

// TestSignInLinkNext: a sign-in link with a destination refreshes to it;
// without one, to afterSignIn(). The URL has exactly one parameter.
func TestSignInLinkNext(t *testing.T) {
	e := plainEnv(t)
	link, _ := mintTo(t, e, "/snapshots")
	u, err := url.Parse(link)
	if err != nil || len(u.Query()) != 1 || strings.Contains(link, "snapshots") {
		t.Fatalf("the link carries more than its token")
	}
	resp, body := open(t, e.browser(), link, nil)
	checkDone(t, resp, body, "/snapshots")
	link, _ = mintTo(t, e, "")
	resp, body = open(t, e.browser(), link, nil)
	checkDone(t, resp, body, e.srv.afterSignIn())
}

// TestSignInLinkBadNext: a destination that is not a page of this UI is
// refused and no link is made.
func TestSignInLinkBadNext(t *testing.T) {
	e := plainEnv(t)
	mint(t, e)
	before := linkCount(e)
	for _, next := range []string{"//evil.example", "https://evil.example", "/x?y", "x"} {
		if _, _, _, err := e.srv.NewSignInLinkFor(-1, next); !errors.Is(err, ErrBadNext) {
			t.Errorf("next %q: %v", next, err)
		}
	}
	if linkCount(e) != before {
		t.Errorf("a refused destination stored a link")
	}
}

// TestSignInLinkNextRenamedPages: the destinations of the renamed pages
// are accepted, and so are the old ones (an older tray still sends
// /welcome/enrol).
func TestSignInLinkNextRenamedPages(t *testing.T) {
	e := plainEnv(t)
	for _, next := range []string{"/welcome/connect", "/clients", "/clients/new", "/welcome/enrol", "/devices"} {
		link, _ := mintTo(t, e, next)
		resp, body := open(t, e.browser(), link, nil)
		checkDone(t, resp, body, next)
	}
}
