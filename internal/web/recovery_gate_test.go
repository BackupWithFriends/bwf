package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The recovery sheet's gate (contracts §20.6): the sheet and the
// confirmation words need the admin password again; the only exemption is
// the unfinished wizard, within 5 minutes of entering a password, while the
// sheet is not confirmed. A signed-in session alone must not reach the
// sheet or a confirmation challenge, because the confirm answer marks each
// wrong word and so lets the key be guessed word by word.

// apiCalled reports whether the fake got "METHOD path" since the last
// Calls.
func apiCalled(e *env, method, path string) bool {
	for _, c := range e.api.Calls() {
		if c.Method == method && c.Path == path {
			return true
		}
	}
	return false
}

func TestRecoveryGateAfterWizard(t *testing.T) {
	for _, after := range []time.Duration{time.Minute, 6 * time.Minute} {
		t.Run(after.String(), func(t *testing.T) {
			e := newEnv(t, envOpts{}) // wizard finished, sheet confirmed
			b := e.browser()
			e.login(b)
			e.clock.Advance(after)
			csrf := csrfOf(t, b.Get("/recovery"), "logout-form")
			e.api.Calls()
			for _, from := range []string{"", "welcome"} {
				// The sheet without the password.
				resp := e.raw(b, "POST", "/recovery/sheet", url.Values{"csrf": {csrf}, "from": {from}}, nil)
				if resp.StatusCode != http.StatusForbidden || apiCalled(e, "POST", "/v1/recovery/sheet") {
					t.Errorf("from=%q: sheet without the password: %d", from, resp.StatusCode)
				}
				// A challenge without the password.
				resp = e.raw(b, "POST", "/recovery/challenge", url.Values{"csrf": {csrf}, "from": {from}}, nil)
				if resp.StatusCode == http.StatusOK || apiCalled(e, "POST", "/v1/recovery/challenge") {
					t.Errorf("from=%q: challenge without the password: %d", from, resp.StatusCode)
				}
			}
			// A confirmation with a challenge id this session was not given
			// (one made by "bwf recovery confirm", say) never reaches the
			// daemon.
			resp := e.raw(b, "POST", "/recovery/confirm", url.Values{"csrf": {csrf}, "challenge_id": {chalID},
				"positions": {"3,7,19,30"}, "word1": {"a"}, "word2": {"b"}, "word3": {"c"}, "word4": {"d"}}, nil)
			if resp.StatusCode == http.StatusOK || apiCalled(e, "POST", "/v1/recovery/confirm") {
				t.Errorf("confirm with a foreign challenge: %d", resp.StatusCode)
			}
		})
	}
}

// With the password, the confirm form works, a few challenges per
// password entry; after those the password is asked again.
func TestRecoveryChallengeNeedsPasswordAgain(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/recovery")
	if _, ok := p.Forms()["challenge-form"].Fields["password"]; !ok {
		t.Fatal("the confirm form on /recovery does not ask for the password")
	}
	p = b.Submit(p, "challenge-form", url.Values{"password": {"not the password"}})
	if p.Status != http.StatusForbidden || apiCalled(e, "POST", "/v1/recovery/challenge") {
		t.Fatalf("challenge with a wrong password: %d", p.Status)
	}
	p = b.Submit(b.Get("/recovery"), "challenge-form", url.Values{"password": {testPassword}})
	if p.Status != http.StatusOK || !apiCalled(e, "POST", "/v1/recovery/challenge") {
		t.Fatalf("challenge with the password: %d", p.Status)
	}
	// New words while the grant lasts: no password.
	for i := 1; i < maxGrantChallenges; i++ {
		f := p.Forms()["new-words-form"]
		if _, ok := f.Fields["password"]; ok {
			t.Fatalf("challenge %d asks for the password", i+1)
		}
		p = b.Submit(p, "new-words-form", nil)
		if p.Status != http.StatusOK {
			t.Fatalf("challenge %d: %d", i+1, p.Status)
		}
	}
	// The grant is used up: the next form asks for the password, and a
	// post without one gets no challenge. (The grant's 30 minutes are
	// checked in TestRecoveryGrantExpires.)
	if _, ok := p.Forms()["new-words-form"].Fields["password"]; !ok {
		t.Error("the new-words form does not ask for the password after the grant is used")
	}
	e.api.Calls()
	csrf := csrfOf(t, p, "logout-form")
	resp := e.raw(b, "POST", "/recovery/challenge", url.Values{"csrf": {csrf}}, nil)
	if resp.StatusCode == http.StatusOK || apiCalled(e, "POST", "/v1/recovery/challenge") {
		t.Errorf("a challenge after the grant was used: %d", resp.StatusCode)
	}
}

// The grant from showing the sheet lasts 30 minutes.
func TestRecoveryGrantExpires(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	if p.Status != http.StatusOK {
		t.Fatalf("sheet: %d", p.Status)
	}
	// Keep the session alive (30 minutes idle) past the grant.
	e.clock.Advance(sheetGrantTTL - 10*time.Minute)
	b.Get("/recovery")
	e.clock.Advance(11 * time.Minute)
	e.api.Calls()
	p = b.Submit(p, "challenge-form", nil)
	if p.Status == http.StatusOK || apiCalled(e, "POST", "/v1/recovery/challenge") {
		t.Errorf("a challenge 31 minutes after the sheet, without the password: %d", p.Status)
	}
}

// The wizard exemption needs both an unfinished wizard and an
// unconfirmed sheet, whatever the form says.
func TestRecoveryExemptionNeedsBoth(t *testing.T) {
	// The wizard was marked done (an invite made from step 4, say) but the
	// sheet is not confirmed.
	e := newEnv(t, envOpts{})
	e.api.setConfirmed(false)
	b := e.browser()
	e.login(b)
	csrf := csrfOf(t, b.Get("/recovery"), "logout-form")
	e.api.Calls()
	resp := e.raw(b, "POST", "/recovery/sheet", url.Values{"csrf": {csrf}, "from": {"welcome"}}, nil)
	if resp.StatusCode != http.StatusForbidden || apiCalled(e, "POST", "/v1/recovery/sheet") {
		t.Errorf("finished wizard, unconfirmed sheet: %d", resp.StatusCode)
	}
	// The wizard is not finished (no friend yet) but the sheet is
	// confirmed.
	e2 := newEnv(t, envOpts{})
	e2.admin.UpdateAdmin(func(a *AdminRecord) error { a.WizardDoneAt = time.Time{}; return nil })
	e2.api.mu.Lock()
	e2.api.status.Partners = nil
	e2.api.mu.Unlock()
	b2 := e2.browser()
	e2.login(b2)
	csrf = csrfOf(t, b2.Get("/recovery"), "logout-form")
	e2.api.Calls()
	resp = e2.raw(b2, "POST", "/recovery/sheet", url.Values{"csrf": {csrf}, "from": {"welcome"}}, nil)
	if resp.StatusCode != http.StatusForbidden || apiCalled(e2, "POST", "/v1/recovery/sheet") {
		t.Errorf("unfinished wizard, confirmed sheet: %d", resp.StatusCode)
	}
}

// The wizard exemption still works in the wizard: an unfinished wizard,
// an unconfirmed sheet, a password entered under 5 minutes ago.
func TestRecoveryGateInWizard(t *testing.T) {
	e := newEnv(t, envOpts{admin: AdminRecord{}})
	e.admin.UpdateAdmin(func(a *AdminRecord) error { a.WizardDoneAt = time.Time{}; return nil })
	e.api.setConfirmed(false)
	b := e.browser()
	e.login(b)
	p := b.Get("/welcome/sheet")
	if _, ok := p.Forms()["sheet-form"].Fields["password"]; ok {
		t.Fatal("the wizard sheet asks for the password right after sign-in")
	}
	// The exemption is for the wizard's form only.
	e.api.Calls()
	resp := e.raw(b, "POST", "/recovery/sheet", url.Values{"csrf": {csrfOf(t, p, "sheet-form")}}, nil)
	if resp.StatusCode != http.StatusForbidden || apiCalled(e, "POST", "/v1/recovery/sheet") {
		t.Errorf("the sheet from /recovery without the password in the wizard: %d", resp.StatusCode)
	}
	p = b.Submit(p, "sheet-form", nil)
	if p.Status != http.StatusOK || len(p.All("data-key-pos", "")) != 32 {
		t.Fatalf("wizard sheet: %d", p.Status)
	}
	// The sheet's own confirm button needs no password: showing the sheet
	// granted it.
	if _, ok := p.Forms()["challenge-form"].Fields["password"]; ok {
		t.Error("the sheet's confirm button asks for the password")
	}
	p = b.Submit(p, "challenge-form", nil)
	if p.Status != http.StatusOK || !strings.Contains(p.Body, "confirm-form") {
		t.Fatalf("challenge from the sheet: %d", p.Status)
	}
	// Once the sheet is confirmed the exemption ends, even within 5
	// minutes and with from=welcome.
	e.api.setConfirmed(true)
	csrf := csrfOf(t, p, "logout-form")
	e.api.Calls()
	resp = e.raw(b, "POST", "/recovery/sheet", url.Values{"csrf": {csrf}, "from": {"welcome"}}, nil)
	if resp.StatusCode != http.StatusForbidden || apiCalled(e, "POST", "/v1/recovery/sheet") {
		t.Errorf("sheet without the password after confirming: %d", resp.StatusCode)
	}
}

// setConfirmed sets the fake's sheet confirmation.
func (f *fakeAPI) setConfirmed(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Recovery.Confirmed = v
}

// The wizard cannot be finished before the sheet is confirmed (product
// model §4): not by the finish form reached by URL, nor by an invite or
// an accept from step 4.
func TestWizardSheetStepMandatory(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	p := b.Get("/setup")
	p = b.Submit(p, "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	p = b.Submit(p, "name-form", url.Values{"display_name": {"Kitchen"}})
	p = b.Submit(p, "folders-form", url.Values{"sources": {"/home/me"}, "label": {"Home"}})
	if !strings.HasSuffix(p.URL, "/welcome/sheet") {
		t.Fatalf("after folders: %s", p.URL)
	}
	// Step 4 by URL leads back to the sheet.
	if p := b.Get("/welcome/friend"); !strings.HasSuffix(p.URL, "/welcome/sheet") {
		t.Errorf("GET /welcome/friend before the sheet: %d at %s", p.Status, p.URL)
	}
	csrf := csrfOf(t, p, "logout-form")
	resp := e.raw(b, "POST", "/welcome/finish", url.Values{"csrf": {csrf}}, nil)
	if resp.StatusCode != http.StatusConflict || !e.admin.Admin().WizardDoneAt.IsZero() {
		t.Errorf("finish before the sheet: %d, done %v", resp.StatusCode, e.admin.Admin().WizardDoneAt)
	}
	for _, form := range []url.Values{
		{"csrf": {csrf}, "wizard": {"1"}, "quota": {"1G"}},
		{"csrf": {csrf}, "wizard": {"1"}, "quota": {"1G"}, "invite": {"bwf1-x"}},
	} {
		path := "/invite"
		if form.Has("invite") {
			path = "/accept"
		}
		e.raw(b, "POST", path, form, nil)
		if !e.admin.Admin().WizardDoneAt.IsZero() {
			t.Errorf("POST %s with wizard=1 before the sheet finished the wizard", path)
		}
	}
	if p := b.Get("/"); !strings.HasSuffix(p.URL, "/welcome/sheet") {
		t.Errorf("/ after the attempts: %s", p.URL)
	}
}

// After the sheet was shown, no other page holds any of its words (the
// fake's words are sentinels, so a single word is a leak), in the text
// or in an attribute.
func TestSheetWordsOnlyOnTheSheet(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	if len(p.All("data-key-pos", "")) != 32 {
		t.Fatalf("sheet: %d", p.Status)
	}
	p = b.Submit(p, "challenge-form", nil)
	checkPage(t, p, sheetWordList...)
	for _, path := range getRoutes {
		checkPage(t, b.Get(path), sheetWordList...)
	}
}
