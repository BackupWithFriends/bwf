package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Wrong setup tokens are charged like wrong passwords (contracts §20.5):
// after 5 from one source the 6th attempt, even with the right token, is
// refused with 429 before any hash, and no password is stored.
func TestSetupTokenRateLimited(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	for i := 0; i < sourceCapacity; i++ {
		p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {"wrong"}, "password": {testPassword}, "password2": {testPassword}})
		if p.Status != http.StatusForbidden {
			t.Fatalf("wrong token %d: %d", i+1, p.Status)
		}
	}
	hashes := e.srv.hashCount.Load()
	csrf := csrfOf(t, b.Get("/setup"), "setup-form")
	resp := e.raw(b, "POST", "/setup", url.Values{"csrf": {csrf}, "token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}}, nil)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("6th setup attempt: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if e.srv.hashCount.Load() != hashes || e.admin.Admin().PasswordHash != "" {
		t.Error("a rate-limited setup attempt hashed or stored a password")
	}
	if !strings.Contains(bodyOf(resp), "Too many") {
		t.Error("the 429 page does not say why")
	}
}

// Many cookieless visits to /login cannot expire another browser's
// sign-in form (anonymous sessions are not stored, so nothing is evicted).
func TestSignInFormSurvivesFloods(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	form := b.Get("/login")
	for i := 0; i < 300; i++ {
		e.raw(e.browser(), "GET", "/login", nil, nil)
	}
	p := b.Submit(form, "login-form", url.Values{"password": {testPassword}})
	if p.Status != http.StatusOK || strings.Contains(p.URL, "/login") {
		t.Errorf("sign-in after 300 other visits: %d at %s", p.Status, p.URL)
	}
	if n := e.srv.sessions.count(); n != 1 {
		t.Errorf("%d stored sessions, want only the signed-in one", n)
	}
}

// Attackers on several addresses keep the global bucket empty; the owner
// signs in from an address that signed in before. Strangers stay held
// back by the global bucket, and a known source still by its own.
func TestKnownSourceNotLockedOut(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.login(e.browser()) // 127.0.0.1 becomes known
	// Drain the global bucket from other addresses.
	for i := 0; i < globalCapacity; i++ {
		e.srv.limits.take(fmt.Sprintf("10.0.0.%d", i%4))
	}
	if ok, _ := e.srv.limits.take("10.0.0.200"); ok {
		t.Fatal("a stranger got an attempt with the global bucket empty")
	}
	b := e.browser()
	p := b.Submit(b.Get("/login"), "login-form", url.Values{"password": {testPassword}})
	if p.Status != http.StatusOK || strings.Contains(p.URL, "/login") {
		t.Fatalf("the owner's sign-in from a known address: %d at %s", p.Status, p.URL)
	}
	// A known source is still limited by its own bucket.
	for i := 0; i < sourceCapacity; i++ {
		if ok, _ := e.srv.limits.take("127.0.0.1"); !ok {
			t.Fatalf("known source, attempt %d refused", i+1)
		}
	}
	if ok, _ := e.srv.limits.take("127.0.0.1"); ok {
		t.Error("a known source got a 6th attempt in a row")
	}
	// The list is bounded.
	l := newLimiter(e.clock.Now)
	for i := 0; i < maxKnown+5; i++ {
		l.succeeded(fmt.Sprintf("10.1.0.%d", i))
	}
	if len(l.known) != maxKnown || l.isKnown("10.1.0.0") || !l.isKnown(fmt.Sprintf("10.1.0.%d", maxKnown+4)) {
		t.Errorf("known list %v", l.known)
	}
}
