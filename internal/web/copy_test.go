package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// copyTargets returns the ids the page's copy buttons point at, and fails
// when a button is visible without JavaScript or points at nothing.
func copyTargets(t *testing.T, p *webtest.Page) []string {
	t.Helper()
	var ids []string
	for _, el := range p.All("data-copy", "") {
		id := el["data-copy"]
		if _, hidden := el["hidden"]; !hidden {
			t.Errorf("%s: the copy button for %q is visible without JavaScript", p.URL, id)
		}
		if _, ok := p.ByID(id); !ok {
			t.Errorf("%s: the copy button points at %q, which is not on the page", p.URL, id)
		}
		ids = append(ids, id)
	}
	return ids
}

func hasAll(got []string, want ...string) bool {
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			return false
		}
	}
	return true
}

// Everything meant to be copied has a Copy button that app.js shows: the
// invite, the connection code and its command, the recovery sheet. The
// text stays on the page (selectable) without the script.
func TestCopyButtons(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)

	p := b.Submit(b.Get("/invite"), "invite-form", url.Values{"quota": {"500G"}})
	if p.Status != http.StatusOK || !hasAll(copyTargets(t, p), "invite-string") {
		t.Errorf("invite page: %d, buttons %v", p.Status, copyTargets(t, p))
	}

	p = b.Submit(b.Get("/clients/new"), "device-new-form", url.Values{"name": {"Client Z"}})
	if p.Status != http.StatusOK || !hasAll(copyTargets(t, p), "device-code", "enrol-command") {
		t.Errorf("connection code page: %d, buttons %v", p.Status, copyTargets(t, p))
	}
	if code, _ := p.ByID("device-code"); !strings.HasPrefix(code, "bwfdev1:") {
		t.Errorf("the code is not in the page text: %q", code)
	}

	// The sheet, in the wizard (where it needs no password).
	e2 := newEnv(t, envOpts{admin: AdminRecord{}})
	e2.admin.UpdateAdmin(func(a *AdminRecord) error { a.WizardDoneAt = time.Time{}; return nil })
	e2.api.setConfirmed(false)
	b2 := e2.browser()
	e2.login(b2)
	p = b2.Submit(b2.Get("/welcome/sheet"), "sheet-form", nil)
	if p.Status != http.StatusOK || !hasAll(copyTargets(t, p), "sheet") {
		t.Errorf("recovery sheet: %d, buttons %v", p.Status, copyTargets(t, p))
	}
	if len(p.All("data-key-pos", "")) != 32 {
		t.Error("the words are not on the page as text")
	}

	// app.js shows the buttons and writes the element's text.
	resp := e.raw(b, "GET", "/static/app.js", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("app.js: %d", resp.StatusCode)
	}
}
