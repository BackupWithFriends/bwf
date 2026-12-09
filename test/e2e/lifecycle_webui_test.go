package e2e

// The lifecycle pages of the web UI (contracts §22.13), driven as a
// browser would: forms from the page, the CSRF token from the page,
// redirects followed, no JavaScript.
//
// §22.13 names routes but no form ids and no field names, apart from the
// admin password that every password form of the UI takes (§20.5). These
// tests find a form by the path it posts to (formAt), take the password
// from "password", tick every checkbox of a form that asks for a
// confirmation (the contract does not name them) and use the first
// visible text field for the typed confirmation of "delete now". Which of
// these assumptions the real pages break is reported, not hidden.

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// webMod turns the web UI on for a box.
func webMod(c *daemon.Config) {
	c.WebUI = true
	c.WebAddr = "127.0.0.1:0"
}

// tickAll returns the overrides that tick every named checkbox of a form.
func tickAll(f *wform) url.Values {
	v := url.Values{}
	for _, fl := range f.fields {
		if fl.typ == "checkbox" && fl.name != "" {
			val := fl.value
			if val == "" {
				val = "on"
			}
			v.Set(fl.name, val)
		}
	}
	return v
}

// untickAll returns the overrides that remove every checkbox of a form.
func untickAll(f *wform) url.Values {
	v := url.Values{}
	for _, fl := range f.fields {
		if fl.typ == "checkbox" && fl.name != "" {
			v[fl.name] = nil
		}
	}
	return v
}

// withPassword adds the admin password to overrides.
func withPassword(v url.Values, pw string) url.Values {
	out := url.Values{}
	for k, x := range v {
		out[k] = x
	}
	out.Set("password", pw)
	return out
}

// findForm is formAt that reports instead of failing.
func findForm(p *wpage, suffix string) (string, bool) {
	for id, f := range p.forms() {
		if f.method == "post" && strings.HasSuffix(strings.SplitN(f.action, "#", 2)[0], suffix) {
			return id, true
		}
	}
	return "", false
}

var inviteRe = regexp.MustCompile(`(?i)bwf1:[^\s<"']+`)

// inviteOf reads the invite string a page shows: #invite-string (the
// element of /invite) or, failing that, anything that looks like one.
func inviteOf(p *wpage) string {
	if s, ok := p.textOf("invite-string"); ok && s != "" {
		return strings.TrimSpace(s)
	}
	return inviteRe.FindString(p.visibleText())
}

// csrfMatrix posts each route with every way of getting the CSRF or
// origin checks wrong and fails if any is not answered 403 (the matrix of
// TestHoldWebUI, §20.5).
func csrfMatrix(t *testing.T, br *wbrowser, page *wpage, other string, routes []struct {
	path string
	body url.Values
}) {
	t.Helper()
	csrf := csrfOf(page)
	if csrf == "" || other == "" || csrf == other {
		t.Fatalf("csrf tokens: %q and %q", csrf, other)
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
}

// TestLifecycleWebUnpair: B's owner ends the pairing, undoes it, ends it
// again and deletes now, all in the browser (§22.13).
//   - the friend page has the Lifecycle section instead of "not available
//     in this version yet";
//   - every lifecycle POST is refused (403) without the page's CSRF token,
//     with a foreign Origin and with another session's token, with no
//     effect;
//   - the unpair form needs the confirmation and the admin password: with
//     either missing nothing happens;
//   - the page then shows the unpaired state and Undo, which resumes;
//   - delete now needs the friend's name typed, the password and the
//     hold view's as_of, and deletes the area.
func TestLifecycleWebUnpair(t *testing.T) {
	t.Parallel()
	p := newPairLifeMod(t, true, webMod)
	a, b := p.a, p.b
	br, _ := p.w.uiSetup(b)
	friend := "/friends/" + p.bPID

	page := br.get(friend)
	if page.Status != 200 {
		t.Fatalf("friend page: %d %s", page.Status, page.notice())
	}
	if strings.Contains(strings.ToLower(page.visibleText()), "not available in this version") {
		t.Errorf("the friend page still says replace client and unpair are not available")
	}
	var hasLink bool
	for _, l := range page.links() {
		if strings.HasSuffix(l, friend+"/unpair") {
			hasLink = true
		}
	}
	if _, ok := findForm(page, friend+"/unpair"); !ok && !hasLink {
		t.Errorf("the friend page offers no way to unpair (no link or form to %s/unpair)", friend)
	}

	// CSRF and origin on every lifecycle route; nothing changes.
	routes := []struct {
		path string
		body url.Values
	}{
		{friend + "/unpair", url.Values{"password": {webTestPassword}, "confirm": {"on"}}},
		{friend + "/unpair/undo", nil},
		{friend + "/unpair/delete", url.Values{"password": {webTestPassword}, "confirm": {"on"}}},
		{friend + "/forget", nil},
		{friend + "/replace", url.Values{"password": {webTestPassword}}},
		{friend + "/replace/confirm", url.Values{"password": {webTestPassword}, "words_match": {"on"}}},
		{friend + "/replace/decline", nil},
		{friend + "/block", url.Values{"password": {webTestPassword}}},
		{friend + "/unblock", nil},
		{"/settings", url.Values{"unpair_grace_days": {"9"}, "password": {webTestPassword}}},
	}
	csrfMatrix(t, br, page, csrfOf(b.browser().get("/login")), routes)
	if s := b.pstatus(p.bPID); s != "active" {
		t.Fatalf("a refused POST changed the pairing to %s", s)
	}
	if jn(b.mustPJ(p.bPID), "blocked_at") != nil && !asTime(jn(b.mustPJ(p.bPID), "blocked_at")).IsZero() {
		t.Fatalf("a refused POST blocked the friend")
	}

	// The unpair form: confirmation and password.
	up := br.get(friend + "/unpair")
	if up.Status != 200 {
		t.Fatalf("GET %s/unpair = %d %s", friend, up.Status, up.notice())
	}
	if txt := up.visibleText(); !strings.Contains(txt, "read-only") && !strings.Contains(strings.ToLower(txt), "grace") {
		t.Errorf("the unpair page does not explain the grace period:\n%s", txt)
	}
	id := formAt(t, up, friend+"/unpair", "")
	f := up.formOf(id)
	if len(tickAll(f)) == 0 {
		t.Errorf("the unpair form has no confirmation checkbox (§22.13: confirmation checkbox, password)")
	}
	if !f.has("password") {
		t.Errorf("the unpair form has no password field")
	}
	up.submit(id, withPassword(untickAll(f), webTestPassword)) // not confirmed
	if s := b.pstatus(p.bPID); s != "active" && len(tickAll(f)) > 0 {
		t.Fatalf("unpair without the confirmation went through (%s)", s)
	}
	up = br.get(friend + "/unpair")
	up.submit(id, withPassword(tickAll(f), "not the password at all"))
	if s := b.pstatus(p.bPID); s != "active" {
		t.Fatalf("unpair with a wrong password went through (%s)", s)
	}
	up = br.get(friend + "/unpair")
	if res := up.submit(id, withPassword(tickAll(f), webTestPassword)); res.Status != 200 {
		t.Fatalf("the unpair form ended at %s (%d) %s", res.URL, res.Status, res.notice())
	}
	if s := b.pstatus(p.bPID); s != "unpaired" {
		t.Fatalf("after the unpair form the pairing is %s", s)
	}
	a.waitStatus(p.aPID, "unpaired", 30*time.Second)

	// The page shows it, and Undo resumes both.
	page = br.get(friend)
	if txt := strings.ToLower(page.visibleText()); !strings.Contains(txt, "ended") && !strings.Contains(txt, "unpaired") {
		t.Errorf("the friend page does not show the unpaired state:\n%s", page.visibleText())
	}
	undo, ok := findForm(page, friend+"/unpair/undo")
	if !ok {
		t.Fatalf("no Undo form on the page of an unpaired friend")
	}
	page.submit(undo, nil)
	b.waitStatus(p.bPID, "active", 60*time.Second)
	a.waitStatus(p.aPID, "active", 60*time.Second)

	// Unpair again (by the API) and delete now in the browser.
	b.mustUnpair(p.bPID)
	a.waitStatus(p.aPID, "unpaired", 30*time.Second)
	dn := br.get(friend + "/unpair/delete")
	if dn.Status != 200 {
		t.Fatalf("GET %s/unpair/delete = %d %s", friend, dn.Status, dn.notice())
	}
	did := formAt(t, dn, friend+"/unpair/delete", "")
	df := dn.formOf(did)
	typed := df.textName()
	if typed == "" {
		t.Fatalf("the delete-now form has no field for the typed name of the friend")
	}
	// B ended the pairing: A's data on B is B's area.
	areaB := b.repoDir(p.bPID)
	deleted := func() bool { return gone(areaB) }
	good := withPassword(tickAll(df), webTestPassword)
	good.Set(typed, a.name)
	wrongName := withPassword(tickAll(df), webTestPassword)
	wrongName.Set(typed, "somebody else")
	dn.submit(did, wrongName)
	dn = br.get(friend + "/unpair/delete")
	wrongPw := withPassword(tickAll(df), "not the password at all")
	wrongPw.Set(typed, a.name)
	dn.submit(did, wrongPw)
	if deleted() {
		t.Fatalf("delete now went through with a wrong name or password")
	}
	dn = br.get(friend + "/unpair/delete")
	if res := dn.submit(did, good); res.Status != 200 {
		t.Fatalf("delete now ended at %s (%d) %s", res.URL, res.Status, res.notice())
	}
	waitFor(t, 30*time.Second, "the area to be deleted", func() string {
		if !deleted() {
			return "still there"
		}
		return ""
	})
	// After the deletion the record goes by itself once A's side is gone
	// too, or the page offers Forget; either ends with no record.
	waitFor(t, 2*time.Minute, "the record to be removed", func() string {
		if b.pstatus(p.bPID) == "gone" {
			return ""
		}
		pg := br.get(friend)
		if fid, ok := findForm(pg, friend+"/forget"); ok && pg.Status == 200 {
			pg.submit(fid, withPassword(tickAll(pg.formOf(fid)), webTestPassword))
		}
		return "record still there: " + b.pstatus(p.bPID)
	})
}

// TestLifecycleWebReplace: B's owner replaces Alice's box in the browser
// (§22.5, §22.13): the replace form, the invite shown once, the candidate
// page with the six words, and the confirmation that needs the password
// and the ticked "the words match". A decline first, then a confirmation.
func TestLifecycleWebReplace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := newHousehold(t, w, webMod)
	b := h.b
	br, _ := w.uiSetup(b)
	friend := "/friends/" + h.bPID
	oldKey := publicKeyOf(b.mustPJ(h.bPID))

	// The replace form: no "without proof" box while an identity exists.
	rp := br.get(friend + "/replace")
	if rp.Status != 200 {
		t.Fatalf("GET %s/replace = %d %s", friend, rp.Status, rp.notice())
	}
	rid := formAt(t, rp, friend+"/replace", "")
	for _, fl := range rp.formOf(rid).fields {
		if strings.Contains(strings.ToLower(fl.name), "without") {
			t.Errorf("the replace form offers %q although A's recovery identity is registered", fl.name)
		}
	}
	// Wrong password: no invite.
	bad := rp.submit(rid, withPassword(url.Values{}, "not the password at all"))
	if inviteOf(bad) != "" {
		t.Errorf("an invite was shown for a wrong password")
	}
	if id := b.pendingReplaceInvite(h.bPID); id != "" {
		t.Errorf("a replace invite exists after a wrong password: %s", id)
	}
	rp = br.get(friend + "/replace")
	ans := rp.submit(rid, withPassword(url.Values{}, webTestPassword))
	invite := inviteOf(ans)
	if ans.Status != 200 || invite == "" {
		t.Fatalf("the replace form's answer has no invite: %d %s", ans.Status, ans.notice())
	}
	if !strings.Contains(ans.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("the invite page is cacheable: %q", ans.Header.Get("Cache-Control"))
	}
	// Shown once: not on the friend page, nor in the logs.
	if inviteOf(br.get(friend)) != "" {
		t.Errorf("the invite is shown again on the friend page")
	}
	if strings.Contains(w.logs.String(), invite) {
		t.Errorf("the invite string is in a log")
	}

	// First candidate: A2, declined in the browser.
	a2 := h.newBox("alice-new", 5)
	if code, text := a2.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	if code, m := a2.acceptInvite(invite, 500_000_000, nil); code/100 != 2 {
		t.Fatalf("accept = %d %v", code, m)
	}
	cand := b.waitCandidate(h.bPID, 60*time.Second)
	cp := br.get(friend + "/replace/confirm")
	if cp.Status != 200 {
		t.Fatalf("GET %s/replace/confirm = %d %s", friend, cp.Status, cp.notice())
	}
	txt := cp.visibleText()
	for _, want := range []string{jstr(cand, "verification_phrase"), a2.name} {
		if !strings.Contains(txt, want) {
			t.Errorf("the candidate page does not show %q:\n%s", want, txt)
		}
	}
	if low := strings.ToLower(txt); !strings.Contains(low, "proof") {
		t.Errorf("the candidate page does not say whether the proof was checked:\n%s", txt)
	}
	// Refusals: CSRF matrix, unticked words, wrong password.
	csrfMatrix(t, br, cp, csrfOf(b.browser().get("/login")), []struct {
		path string
		body url.Values
	}{
		{friend + "/replace/confirm", url.Values{"password": {webTestPassword}, "words_match": {"on"}, "public_key": {jstr(cand, "public_key")}}},
		{friend + "/replace/decline", nil},
	})
	if candidateOf(b.mustPJ(h.bPID)) == nil || publicKeyOf(b.mustPJ(h.bPID)) != oldKey {
		t.Fatalf("a refused POST changed the candidate or the key")
	}
	cid := formAt(t, cp, friend+"/replace/confirm", "")
	cf := cp.formOf(cid)
	if len(tickAll(cf)) == 0 {
		t.Errorf("the confirm form has no \"the six words match\" checkbox")
	}
	cp.submit(cid, withPassword(untickAll(cf), webTestPassword))
	cp = br.get(friend + "/replace/confirm")
	cp.submit(cid, withPassword(tickAll(cf), "not the password at all"))
	if publicKeyOf(b.mustPJ(h.bPID)) != oldKey {
		t.Fatalf("the swap happened without the ticked words or with a wrong password")
	}
	cp = br.get(friend + "/replace/confirm")
	if did, ok := findForm(cp, friend+"/replace/decline"); ok {
		cp.submit(did, nil)
	} else {
		t.Errorf("no decline form on the candidate page; declining through the API")
		b.declineReplace(h.bPID)
	}
	if candidateOf(b.mustPJ(h.bPID)) != nil {
		t.Errorf("the candidate is still there after the decline")
	}
	if publicKeyOf(b.mustPJ(h.bPID)) != oldKey {
		t.Fatalf("the decline changed the key")
	}

	// Second candidate: A3, confirmed in the browser.
	rp = br.get(friend + "/replace")
	invite2 := inviteOf(rp.submit(formAt(t, rp, friend+"/replace", ""), withPassword(url.Values{}, webTestPassword)))
	if invite2 == "" || invite2 == invite {
		t.Fatalf("no second invite")
	}
	a3 := h.newBox("alice-third", 6)
	if code, text := a3.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	if code, m := a3.acceptInvite(invite2, 500_000_000, nil); code/100 != 2 {
		t.Fatalf("accept = %d %v", code, m)
	}
	cand2 := b.waitCandidate(h.bPID, 60*time.Second)
	at := time.Now()
	cp = br.get(friend + "/replace/confirm")
	if !strings.Contains(cp.visibleText(), jstr(cand2, "verification_phrase")) {
		t.Errorf("the second candidate's six words are not on the page")
	}
	cid = formAt(t, cp, friend+"/replace/confirm", "")
	cf = cp.formOf(cid)
	if res := cp.submit(cid, withPassword(tickAll(cf), webTestPassword)); res.Status != 200 {
		t.Fatalf("confirm ended at %s (%d) %s", res.URL, res.Status, res.notice())
	}
	if got, want := publicKeyOf(b.mustPJ(h.bPID)), jstr(cand2, "public_key"); got != want {
		t.Fatalf("after the confirm form B's key is %q, want the candidate's %q", got, want)
	}
	a3.waitPartner(b.name, 90*time.Second, at)
	// The friend page says it was replaced.
	if txt := strings.ToLower(br.get(friend).visibleText()); !strings.Contains(txt, "replaced") {
		t.Errorf("the friend page does not say the server was replaced (§22.9 replaced_recently)")
	}
}

// pendingReplaceInvite returns the id of the pairing's pending replace
// invite, "" if none.
func (b *box) pendingReplaceInvite(pairingID string) string {
	b.w.t.Helper()
	return jstr(b.mustPJ(pairingID), "replace", "invite_id")
}
