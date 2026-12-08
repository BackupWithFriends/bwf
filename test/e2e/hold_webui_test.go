package e2e

// The delete protection section of the friend page (contracts §21.11),
// driven as a browser would: forms from the page, CSRF token from the
// page, redirects followed, no JavaScript.
//
// §21.11 names routes and some field names (mode, days, where) but no
// form ids and no name for the password field. These tests find a form by
// the path it posts to, and use "password" for the re-entered admin
// password, like every other password form of the UI (§20.5).

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// formAt returns the id of the POST form of p whose action ends with
// suffix; when several do (freeze and unfreeze each have one per place),
// the one whose "where" field is where, if given. It fails the test if
// there is none.
func formAt(t *testing.T, p *wpage, suffix, where string) string {
	t.Helper()
	var first string
	for id, f := range p.forms() {
		if f.method != "post" || !strings.HasSuffix(strings.SplitN(f.action, "#", 2)[0], suffix) {
			continue
		}
		if where == "" {
			return id
		}
		if fl := f.field("where"); fl != nil && fl.value == where {
			return id
		}
		if first == "" {
			first = id
		}
	}
	if first == "" {
		var acts []string
		for _, f := range p.forms() {
			acts = append(acts, f.method+" "+f.action)
		}
		t.Fatalf("%s: no form posting to ...%s (where=%q); forms: %v", p.URL, suffix, where, acts)
	}
	return first
}

// TestHoldWebUI: B's owner uses the friend page of A.
//   - the page has the Delete protection section (#hold);
//   - the hold form sets days (lengthening at once), until approved and a
//     shorter value (pending until an approval, effective_at null);
//   - every POST route is refused (403) without the page's CSRF token, with
//     a foreign Origin, and with another session's token, with no effect;
//   - A's box deletes its repository; the files sit in the hold; the page
//     freezes (where=here) and refuses the approval while frozen; after
//     the unfreeze the approval page (admin password again; a wrong one
//     releases nothing) releases them;
//   - A's own freeze shows on B's page.
func TestHoldWebUI(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice", 2, nil)
	b := w.startHoldWebBox("bob", 3)
	w.pair(a, b, 500_000_000, 500_000_000)
	br, _ := w.uiSetup(b)
	pid := b.partnerID(a.name)
	friend := "/friends/" + pid

	page := br.get(friend)
	if page.Status != 200 || page.byID("hold") == nil {
		t.Fatalf("friend page: status %d, no #hold section\n%s", page.Status, page.notice())
	}
	for _, e := range []string{"/hold", "/hold/freeze", "/hold/unfreeze"} {
		formAt(t, page, friend+e, "")
	}

	// --- Settings.
	p := page.submit(formAt(t, page, friend+"/hold", ""), url.Values{"mode": {"days"}, "days": {"45"}})
	if p.Status != 200 || p.byID("form-error") != nil {
		t.Fatalf("setting 45 days: %d %s", p.Status, p.notice())
	}
	if v, pend, _, _ := settingOf(b.holdView(a.name)["mine"]); v != "45d" || pend != "" {
		t.Errorf("after 45 days in the form: mine = %s, pending %s", v, pend)
	}
	// A refused value changes nothing.
	page = br.get(friend)
	page.submit(formAt(t, page, friend+"/hold", ""), url.Values{"mode": {"days"}, "days": {"3"}})
	if v, _, _, _ := settingOf(b.holdView(a.name)["mine"]); v != "45d" {
		t.Errorf("3 days in the form changed mine to %s", v)
	}
	page = br.get(friend)
	page.submit(formAt(t, page, friend+"/hold", ""), url.Values{"mode": {"until_approved"}})
	if v, _, _, _ := settingOf(b.holdView(a.name)["mine"]); v != "until_approved" {
		t.Errorf("until approved in the form: mine = %s", v)
	}
	if e := holdValue(b.holdArea(a.name, "here")["effective"]); e != "until_approved" {
		t.Errorf("effective on B = %s", e)
	}
	// Back to days is a shortening that waits for an approval, once A's
	// area here holds data (before the first data every change applies at
	// once, contracts §25.6).
	src := filepath.Join(t.TempDir(), "src")
	r := a.byoRestic(t, b.name, "pw-ui")
	byoChurn(t, r, src, true, 1, 700)
	b.waitHoldArea(a.name, "here", 30*time.Second, "B records A's first data", func(h map[string]any) bool {
		return h["first_data_at"] != nil
	})
	page = br.get(friend)
	page.submit(formAt(t, page, friend+"/hold", ""), url.Values{"mode": {"days"}, "days": {"7"}})
	v, pend, _, eff := settingOf(b.holdView(a.name)["mine"])
	if v != "until_approved" || pend != "7d" || !eff.IsZero() {
		t.Errorf("7 days after until-approved: in force %s, pending %s, effective_at %v; want until_approved, 7d, null", v, pend, eff)
	}
	if pg := br.get(friend); !strings.Contains(strings.ToLower(pg.visibleText()), "approv") {
		t.Errorf("the page says nothing about the approval it waits for")
	}

	// --- CSRF and origin on every hold route.
	page = br.get(friend)
	csrf := csrfOf(page)
	other := csrfOf(b.browser().get("/login"))
	if csrf == "" || other == "" || csrf == other {
		t.Fatalf("csrf tokens: %q and %q", csrf, other)
	}
	routes := []struct {
		path string
		body url.Values
	}{
		{friend + "/hold", url.Values{"mode": {"days"}, "days": {"60"}}},
		{friend + "/hold/approve", url.Values{"password": {webTestPassword}}},
		{friend + "/hold/freeze", url.Values{"where": {"here"}}},
		{friend + "/hold/unfreeze", url.Values{"where": {"here"}}},
		{friend + "/hold/put-back", url.Values{"where": {"here"}, "password": {webTestPassword}}},
		{"/settings/alerts", url.Values{"hold_burst_percent": {"1"}}},
	}
	for _, r := range routes {
		for name, v := range map[string]struct {
			csrf string
			hdr  http.Header
		}{
			"no csrf":       {"", nil},
			"other csrf":    {other, nil},
			"foreign host":  {csrf, http.Header{"Origin": {"https://evil.example"}}},
			"cross-site":    {csrf, http.Header{"Sec-Fetch-Site": {"cross-site"}, "Origin": {""}}},
			"origin null":   {csrf, http.Header{"Origin": {"null"}}},
			"empty csrf":    {"-empty-", nil},
			"wrong csrf":    {"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", nil},
			"nobody at all": {"", http.Header{"Cookie": {""}}},
		} {
			body := url.Values{}
			for k, vs := range r.body {
				body[k] = vs
			}
			switch v.csrf {
			case "":
			case "-empty-":
				body.Set("csrf", "")
			default:
				body.Set("csrf", v.csrf)
			}
			opt := reqOpt{noFollow: true, hdr: v.hdr}
			if name == "nobody at all" {
				opt = reqOpt{noFollow: true, noJar: true}
			}
			if got := br.send(http.MethodPost, r.path, body, opt); got.Status != http.StatusForbidden {
				t.Errorf("POST %s (%s) = %d, want 403", r.path, name, got.Status)
			}
		}
	}
	if v, pend, _, _ := settingOf(b.holdView(a.name)["mine"]); v != "until_approved" || pend != "7d" {
		t.Errorf("refused POSTs changed the setting: %s, pending %s", v, pend)
	}
	if h := b.holdArea(a.name, "here"); asBool(h["frozen_by_storer"]) || !asTime(h["approved_through"]).IsZero() {
		t.Errorf("refused POSTs froze or approved: %s", dump(h))
	}

	// --- A's box deletes everything; B's page shows what is held.
	area := areaOf(b, a.name)
	byoChurn(t, r, src, false, 4, 800)
	pre := objectNames(area)
	byoForgetAll(t, r)
	gone := removedData(pre, objectNames(area))
	held := heldNames(area, "default")
	if len(gone) == 0 || len(missingFrom(gone, held)) > 0 {
		t.Fatalf("deleted %d objects, held %d", len(gone), len(gone)-len(missingFrom(gone, held)))
	}
	b.waitHoldArea(a.name, "here", 30*time.Second, "B counts the held files", func(h map[string]any) bool {
		return asInt(h["held_files"]) >= int64(len(held))
	})

	// --- Freeze from the page; the approval is refused while frozen.
	page = br.get(friend)
	page.submit(formAt(t, page, friend+"/hold/freeze", "here"), url.Values{"where": {"here"}})
	if h := b.holdArea(a.name, "here"); !asBool(h["frozen_by_storer"]) {
		t.Fatalf("the freeze form did not freeze: %s", dump(h))
	}
	page = br.get(friend)
	if !strings.Contains(strings.ToLower(page.visibleText()), "frozen") {
		t.Errorf("a frozen friend page does not say frozen")
	}
	ap := br.get(friend + "/hold/approve")
	if ap.Status != 200 {
		t.Fatalf("approve page while frozen: %d %s", ap.Status, ap.notice())
	}
	ap.submit(formAt(t, ap, friend+"/hold/approve", ""), url.Values{"password": {webTestPassword}, "confirm_name": {a.name}})
	if h := b.holdArea(a.name, "here"); !asTime(h["approved_through"]).IsZero() || len(heldNames(area, "default")) != len(held) {
		t.Errorf("an approval went through while frozen: %s", dump(h))
	}

	// --- Unfreeze; a wrong password releases nothing; the right one does.
	page = br.get(friend)
	page.submit(formAt(t, page, friend+"/hold/unfreeze", "here"), url.Values{"where": {"here"}})
	if h := b.holdArea(a.name, "here"); asBool(h["frozen_by_storer"]) {
		t.Fatalf("the unfreeze form did not unfreeze: %s", dump(h))
	}
	ap = br.get(friend + "/hold/approve")
	wrong := ap.submit(formAt(t, ap, friend+"/hold/approve", ""), url.Values{"password": {"not the password at all"}})
	if h := b.holdArea(a.name, "here"); !asTime(h["approved_through"]).IsZero() || len(heldNames(area, "default")) != len(held) {
		t.Errorf("a wrong password approved (page: %s %s): %s", wrong.URL, wrong.notice(), dump(h))
	}
	ap = br.get(friend + "/hold/approve")
	// (confirm_burst: the page shows its checkbox only while the burst
	// alert is on; the deletes of this test may have started it.)
	// The friend's name typed (contracts §23.2.8): a wrong one deletes
	// nothing.
	ap.submit(formAt(t, ap, friend+"/hold/approve", ""), url.Values{"password": {webTestPassword}, "confirm_burst": {"yes"}, "confirm_name": {"somebody else"}})
	if h := b.holdArea(a.name, "here"); !asTime(h["approved_through"]).IsZero() || len(heldNames(area, "default")) != len(held) {
		t.Errorf("a wrong typed name approved: %s", dump(h))
	}
	ap = br.get(friend + "/hold/approve")
	ok := ap.submit(formAt(t, ap, friend+"/hold/approve", ""), url.Values{"password": {webTestPassword}, "confirm_burst": {"yes"}, "confirm_name": {a.name}})
	if ok.Status != 200 || !strings.Contains(ok.URL, friend) {
		t.Errorf("approval ended at %s (%d) %s", ok.URL, ok.Status, ok.notice())
	}
	waitFor(t, 30*time.Second, "the approved files to be purged", func() string {
		if n := len(heldNames(area, "default")); n > 0 {
			return itoa(n) + " files still held"
		}
		return ""
	})
	// The approval also completed the pending 7 days (§21.5.2).
	if v, pend, _, _ := settingOf(b.holdView(a.name)["mine"]); v != "7d" || pend != "" {
		t.Errorf("after the approval mine = %s, pending %s; want 7d", v, pend)
	}

	// --- A's own freeze shows on B's page.
	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	b.waitHoldArea(a.name, "here", 30*time.Second, "B learns A's freeze", func(h map[string]any) bool {
		return asBool(h["frozen_by_owner"])
	})
	page = br.get(friend)
	if !strings.Contains(strings.ToLower(page.visibleText()), "frozen") {
		t.Errorf("B's page does not show that the friend froze: %s", page.visibleText())
	}
}
