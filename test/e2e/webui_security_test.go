package e2e

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A fake id for routes that take one: every guard (Host, cross-origin,
// session, CSRF) runs before the id is looked at, so none of these
// requests may reach the local API.
const fakeID = "0123456789abcdef0123456789abcdef"

// postRoutes is every state-changing route of contracts §20.8 with a
// plausible body (without csrf).
func postRoutes() []struct {
	path string
	body url.Values
} {
	type r = struct {
		path string
		body url.Values
	}
	return []r{
		{"/login", url.Values{"password": {"x"}}},
		{"/setup", url.Values{"token": {"x"}, "password": {"x"}, "password2": {"x"}}},
		{"/logout", nil},
		{"/welcome/name", url.Values{"display_name": {"Hacked"}}},
		{"/welcome/folders", url.Values{"label": {"Hacked"}, "sources": {"/tmp"}, "all_friends": {"on"}}},
		{"/welcome/folders/skip", nil},
		{"/welcome/finish", nil},
		{"/invite", url.Values{"quota": {"1G"}}},
		{"/invites/" + fakeID + "/cancel", nil},
		{"/accept", url.Values{"invite": {"x"}, "quota": {"1G"}}},
		{"/sets/new", url.Values{"label": {"Hacked"}, "sources": {"/tmp"}, "all_friends": {"on"}}},
		{"/sets/" + fakeID + "/edit", url.Values{"label": {"Hacked"}}},
		{"/sets/" + fakeID + "/delete", nil},
		{"/sets/" + fakeID + "/run", nil},
		{"/sets/" + fakeID + "/resume", nil},
		{"/sets/" + fakeID + "/restore", url.Values{"from": {"local"}, "snapshot": {"latest"}, "target": {"/tmp/hacked"}}},
		{"/restores/" + fakeID + "/cancel", nil},
		{"/recovery/sheet", url.Values{"password": {webTestPassword}}},
		{"/recovery/challenge", nil},
		{"/recovery/confirm", url.Values{"challenge_id": {fakeID}, "word1": {"a"}, "word2": {"a"}, "word3": {"a"}, "word4": {"a"}}},
		{"/recovery/import", url.Values{"words": {"a b c"}}},
		{"/recovery/adopt", url.Values{"partner": {fakeID}, "set_id": {fakeID}}},
		{"/settings/box", url.Values{"display_name": {"Hacked"}}},
		{"/settings/network", url.Values{"rendezvous": {"evil.example:1"}}},
		{"/settings/forwarder", url.Values{"forwarder_bind": {"0.0.0.0"}}},
		{"/settings/storing", url.Values{"max_sets_per_friend": {"1"}}},
		{"/friends/" + fakeID + "/removal/dismiss", nil},
		{"/settings/alerts", url.Values{"webhook_url": {"https://evil.example/"}}},
		{"/settings/alerts/test", nil},
		{"/settings/web", url.Values{"listen": {"off"}}},
		{"/settings/password", url.Values{"current": {webTestPassword}, "password": {"hacked hacked hacked"}, "password2": {"hacked hacked hacked"}}},
	}
}

// getRoutes are the GET pages that need a session (ids from the fake id,
// which only 404s).
var getRoutes = []string{"/", "/welcome", "/welcome/name", "/welcome/folders", "/welcome/sheet", "/welcome/friend",
	"/friends", "/friends/" + fakeID, "/invite", "/invites/" + fakeID, "/accept", "/sets", "/sets/new",
	"/sets/" + fakeID, "/sets/" + fakeID + "/edit", "/sets/" + fakeID + "/delete", "/sets/" + fakeID + "/snapshots",
	"/sets/" + fakeID + "/restore", "/restores/" + fakeID, "/recovery", "/recovery/import", "/recovery/remote-sets",
	"/settings", "/diagnostics"}

// TestWebUISecurity covers contracts §20.4 to §20.7 from outside: the
// setup token, session cookie attributes, CSRF, cross-origin, Host
// allow-list, unauthenticated access, no state change on GET, logout,
// password change, rate limiting, TLS and plain HTTP. It needs no restic.
func TestWebUISecurity(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startWebBox("carol", 2, false)
	base, fp := a.webInfo()
	nameBefore := a.status().Box.DisplayName

	// --- Before a password: only /setup answers; everything else is a
	// redirect to it; static files are public; a wrong Host is refused.
	anon := newWBrowser(t, base, fp)
	for _, path := range append([]string{"/login", "/sets", "/settings", "/invite"}, getRoutes...) {
		p := anon.getNoFollow(path)
		if p.Status != 303 || !strings.HasSuffix(p.location(), "/setup") {
			t.Errorf("S0: GET %s = %d Location %q, want 303 /setup", path, p.Status, p.location())
		}
	}
	if p := anon.get("/static/style.css"); p.Status != 200 || !strings.Contains(p.Header.Get("Content-Type"), "css") {
		t.Errorf("/static/style.css before login: %d %q", p.Status, p.Header.Get("Content-Type"))
	}
	if p := anon.get("/static/nothing.txt"); p.Status != 404 {
		t.Errorf("unknown static file: %d, want 404", p.Status)
	}
	setupPage := anon.get("/setup")
	if setupPage.Status != 200 {
		t.Fatalf("/setup: %d", setupPage.Status)
	}

	// Wrong token, short password, mismatched passwords: refused, and the
	// answer never shows what was typed (secret fields are not re-filled).
	tok := w.logSetupToken(a)
	for name, vals := range map[string]url.Values{
		"wrong token":     {"token": {"aaaa-bbbb-cccc-dddd-eeee-ffff-gggg-hhhh"}, "password": {webTestPassword}, "password2": {webTestPassword}},
		"short password":  {"token": {tok}, "password": {"short"}, "password2": {"short"}},
		"mismatch":        {"token": {tok}, "password": {webTestPassword}, "password2": {webTestPassword + "x"}},
		"no password":     {"token": {tok}, "password": {""}, "password2": {""}},
		"whitespace only": {"token": {tok}, "password": {strings.Repeat(" ", 14)}, "password2": {strings.Repeat(" ", 14)}},
	} {
		p := setupPage.submit("setup-form", vals)
		if p.Status < 400 || p.Status == 429 {
			t.Errorf("setup with %s: status %d, want a 4xx refusal", name, p.Status)
		}
		for _, sec := range []string{webTestPassword, tok, "short"} {
			if f := p.forms()["setup-form"]; f != nil {
				for _, fl := range f.fields {
					if fl.value == sec && fl.typ != "hidden" {
						t.Errorf("setup with %s: field %s re-filled with a secret", name, fl.name)
					}
				}
			}
		}
		if strings.Contains(p.Body, webTestPassword) || strings.Contains(p.Body, tok) {
			t.Errorf("setup with %s: the answer contains the password or the token", name)
		}
		if p.byID("form-error") == nil {
			t.Errorf("setup with %s: no #form-error", name)
		}
		if !anon.getNoFollow("/sets").isRedirectTo("/setup") {
			t.Fatalf("setup with %s signed someone in", name)
		}
	}

	// A DNS-rebinding name is refused before any session exists.
	for _, h := range []string{"evil.example", "evil.example:8420", "localhost.evil.example", "xn--bwf.test"} {
		p := anon.send(http.MethodGet, "/setup", nil, reqOpt{host: h, noJar: true, noFollow: true})
		if p.Status != 421 {
			t.Errorf("Host %q: status %d, want 421", h, p.Status)
		}
		if len(p.Header.Values("Set-Cookie")) != 0 {
			t.Errorf("Host %q: a refused request created a session cookie", h)
		}
		if strings.Contains(p.Body, "<form") {
			t.Errorf("Host %q: the 421 page has a form", h)
		}
	}
	// ... and IP literals, localhost and its variants pass whatever the port.
	for _, h := range []string{"127.0.0.1", "127.0.0.1:1", "[::1]", "[::1]:9999", "localhost", "LOCALHOST:8420", "localhost.", "192.0.2.7:8420"} {
		p := anon.send(http.MethodGet, "/setup", nil, reqOpt{host: h, noJar: true, noFollow: true})
		if p.Status != 200 {
			t.Errorf("Host %q: status %d, want 200", h, p.Status)
		}
	}
	// A proxy header is not a Host.
	if p := anon.send(http.MethodGet, "/setup", nil, reqOpt{noJar: true, hdr: http.Header{"X-Forwarded-Host": {"evil.example"}}}); p.Status != 200 {
		t.Errorf("X-Forwarded-Host changed the answer: %d", p.Status)
	}

	// --- The real setup, capturing the cookie attributes.
	br := newWBrowser(t, base, fp)
	sp := br.get("/setup")
	preCookie := br.cookie()
	if preCookie == "" {
		t.Errorf("GET /setup created no anonymous session cookie")
	}
	res := sp.submitOpt("setup-form", url.Values{"token": {tok}, "password": {webTestPassword}, "password2": {webTestPassword}}, reqOpt{noFollow: true})
	if res.Status != 303 || !strings.HasSuffix(res.location(), "/welcome") {
		t.Fatalf("setup: %d Location %q %s", res.Status, res.location(), res.notice())
	}
	checkCookie(t, res)
	if br.cookie() == preCookie || br.cookie() == "" {
		t.Errorf("the session cookie was not replaced on setup (session fixation)")
	}
	if br.get("/welcome").Status != 200 {
		t.Fatalf("not signed in after setup")
	}
	if code, m := a.call(http.MethodPost, "/v1/web/setup-token", struct{}{}); code != 409 {
		t.Errorf("setup token still available over the socket after setup: %d %v", code, m)
	}

	// --- The token is single use: a second browser replaying it and a new
	// password gets nothing.
	b2 := newWBrowser(t, base, fp)
	if p := b2.get("/setup"); !strings.HasSuffix(p.URL, "/login") {
		t.Errorf("GET /setup after a password exists ended at %s, want /login", p.URL)
	}
	lp := b2.get("/login")
	rp := b2.send(http.MethodPost, "/setup", url.Values{"csrf": {csrfOf(lp)}, "token": {tok},
		"password": {"attacker password 123"}, "password2": {"attacker password 123"}}, reqOpt{noFollow: true})
	if rp.Status == 303 && strings.HasSuffix(rp.location(), "/welcome") {
		t.Errorf("a used setup token set a new password")
	}
	if b2.signedIn() {
		t.Errorf("replaying the setup token signed a browser in")
	}
	// The wrong password never signs in; the right one does (and refills the bucket).
	wl := b2.get("/login").submit("login-form", url.Values{"password": {"attacker password 123"}})
	if wl.Status < 400 || b2.signedIn() {
		t.Errorf("the replayed password works: %d", wl.Status)
	}
	if wl.byID("form-error") == nil {
		t.Errorf("a wrong sign-in shows no #form-error")
	}

	// --- Pages behind the sign-in: in S2 other pages work, "/" leads to the wizard.
	if p := br.get("/sets"); p.Status != 200 {
		t.Errorf("S2: /sets = %d", p.Status)
	}
	if p := br.get("/"); !strings.HasSuffix(p.URL, "/welcome/name") {
		t.Errorf("S2: / ended at %s", p.URL)
	}

	// --- Security headers on pages, redirects, errors and static files.
	for _, path := range []string{"/settings", "/sets/" + fakeID, "/nope", "/static/style.css", "/static/app.js", "/"} {
		p := br.getNoFollow(path)
		assertHeaders(t, path, p)
	}
	assertHeaders(t, "421", anon.send(http.MethodGet, "/login", nil, reqOpt{host: "evil.example", noJar: true}))
	if p := br.getNoFollow("/nope"); p.Status != 404 {
		t.Errorf("unknown path signed in: %d, want 404", p.Status)
	}
	if p := anon.getNoFollow("/nope"); !(p.Status == 303 && strings.HasSuffix(p.location(), "/login")) {
		t.Errorf("unknown path signed out: %d %q, want 303 /login", p.Status, p.location())
	}

	// --- Signed out (a browser with no cookie at all): every POST route
	// refuses, GET pages redirect to the sign-in.
	nobody := newWBrowser(t, base, fp)
	for _, r := range postRoutes() {
		p := nobody.send(http.MethodPost, r.path, r.body, reqOpt{noFollow: true})
		if p.Status != 403 {
			t.Errorf("POST %s with no session: %d, want 403", r.path, p.Status)
		}
		assertHeaders(t, "POST "+r.path, p)
	}
	for _, path := range getRoutes {
		p := nobody.getNoFollow(path)
		if p.Status != 303 || !strings.HasSuffix(p.location(), "/login") {
			t.Errorf("signed out GET %s = %d %q, want 303 /login", path, p.Status, p.location())
		}
	}

	// --- CSRF, cross-origin, Referer: all refused with no effect.
	sess := br.get("/settings")
	csrf := csrfOf(sess)
	otherCSRF := csrfOf(newWBrowser(t, base, fp).get("/login"))
	if csrf == "" || otherCSRF == "" || csrf == otherCSRF {
		t.Fatalf("csrf tokens: session %q, another session %q", csrf, otherCSRF)
	}
	type variant struct {
		name  string
		csrf  string // "" = field absent
		hdr   http.Header
		plain bool
	}
	variants := []variant{
		{"no csrf", "", nil, false},
		{"empty csrf", "-empty-", nil, false},
		{"wrong csrf", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", nil, false},
		{"another session's csrf", otherCSRF, nil, false},
		{"foreign Origin", csrf, http.Header{"Origin": {"https://evil.example"}}, false},
		{"Origin null", csrf, http.Header{"Origin": {"null"}}, false},
		{"Origin other port", csrf, http.Header{"Origin": {"https://127.0.0.1:1"}}, false},
		{"Sec-Fetch-Site cross-site", csrf, http.Header{"Sec-Fetch-Site": {"cross-site"}, "Origin": {""}}, false},
		{"Sec-Fetch-Site same-site", csrf, http.Header{"Sec-Fetch-Site": {"same-site"}, "Origin": {""}}, false},
		{"foreign Referer only", csrf, http.Header{"Referer": {"https://evil.example/form"}}, true},
		{"http Referer only", csrf, http.Header{"Referer": {strings.Replace(base, "https:", "http:", 1) + "/settings"}}, true},
	}
	for _, r := range postRoutes() {
		if r.path == "/login" || r.path == "/setup" {
			continue // anonymous-session forms: covered below
		}
		for _, v := range variants {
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
			p := br.send(http.MethodPost, r.path, body, reqOpt{noFollow: true, hdr: v.hdr, plain: v.plain})
			if p.Status != 403 {
				t.Errorf("POST %s (%s): %d, want 403", r.path, v.name, p.Status)
			}
		}
	}
	// The same requests are refused for the anonymous forms too.
	for _, path := range []string{"/login", "/setup"} {
		for _, v := range variants[:4] {
			body := url.Values{"password": {webTestPassword}, "token": {tok}, "password2": {webTestPassword}}
			switch v.csrf {
			case "":
			case "-empty-":
				body.Set("csrf", "")
			default:
				body.Set("csrf", v.csrf)
			}
			p := nobody.send(http.MethodPost, path, body, reqOpt{noFollow: true})
			if p.Status != 403 {
				t.Errorf("POST %s (%s) with no session: %d, want 403", path, v.name, p.Status)
			}
		}
	}
	// None of that changed anything, and the session is still alive.
	if !br.signedIn() {
		t.Fatalf("a refused request ended the session")
	}
	if got := a.status().Box.DisplayName; got != nameBefore {
		t.Errorf("display name changed from %q to %q by refused requests", nameBefore, got)
	}
	if p := br.get("/friends"); len(p.links()) > 0 && len(p.all("id", "invite-cancel-form")) > 0 {
		t.Errorf("a refused POST /invite created an invite")
	}
	if st := a.status(); len(st.Sets) != 0 || len(st.Partners) != 0 {
		t.Errorf("refused requests created sets or partners: %+v", st)
	}

	// Control: the same kind of request from the same origin works, so the
	// refusals above are not just a broken route.
	ok := br.get("/settings").submit("box-form", url.Values{"display_name": {"carol-home"}})
	if ok.Status != 200 || !strings.HasSuffix(ok.URL, "/settings") || ok.byID("form-error") != nil {
		t.Fatalf("control: saving the box name: %s %d %s", ok.URL, ok.Status, ok.notice())
	}
	if got := a.status().Box.DisplayName; got != "carol-home" {
		t.Errorf("control: display name = %q", got)
	}
	// Referer alone from the right origin passes (no Origin, no Sec-Fetch-Site).
	rr := br.send(http.MethodPost, "/settings/box", url.Values{"csrf": {csrfOf(br.get("/settings"))}, "display_name": {"carol-home"}},
		reqOpt{noFollow: true, plain: true, hdr: http.Header{"Referer": {base + "/settings"}}})
	if rr.Status != 303 {
		t.Errorf("same-origin Referer: %d, want 303", rr.Status)
	}

	// An invite so the state-change-on-GET walk has something to hurt.
	inv := br.get("/invite").submit("invite-form", url.Values{"quota": {"1G"}})
	if inv.Status != 200 {
		t.Fatalf("invite: %d %s", inv.Status, inv.notice())
	}
	inviteID := inv.linkMatching(inviteLinkRe)[1]
	if inv.location() != "" || !strings.Contains(inv.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("invite answer: location %q cache %q", inv.location(), inv.Header.Get("Cache-Control"))
	}
	invStr, _ := inv.textOf("invite-string")

	// --- No state change on GET or HEAD, and no GET on a POST route.
	before := a.status()
	for _, path := range []string{"/logout", "/sets/" + fakeID + "/run", "/sets/" + fakeID + "/delete?confirm=1", "/invites/" + inviteID + "/cancel",
		"/settings/box?display_name=Hacked", "/invite?quota=1G", "/recovery/sheet?password=" + url.QueryEscape(webTestPassword), "/welcome/finish",
		"/recovery/challenge", "/settings/alerts/test"} {
		p := br.getNoFollow(path)
		if p.Status != 405 && p.Status != 404 && p.Status != 200 {
			t.Errorf("GET %s: %d", path, p.Status)
		}
		if p.Status == 200 && strings.Contains(p.Body, "invite-created") {
			t.Errorf("GET %s answered like a POST", path)
		}
	}
	for _, path := range getRoutes {
		br.send(http.MethodHead, path, nil, reqOpt{noFollow: true})
		br.getNoFollow(path)
	}
	if !br.signedIn() {
		t.Errorf("a GET signed the browser out")
	}
	after := a.status()
	if after.Box.DisplayName != before.Box.DisplayName || len(after.Sets) != len(before.Sets) || len(after.Partners) != len(before.Partners) {
		t.Errorf("GET requests changed the box: %+v -> %+v", before.Box, after.Box)
	}
	if ii, err := a.api.Invite(ctx(t), inviteID); err != nil || ii.State != "waiting" {
		t.Errorf("the invite after the GET walk: %+v %v (a GET must not cancel it)", ii.State, err)
	}
	// Wrong method on a POST route is a 405, not a redirect.
	if p := br.send(http.MethodPut, "/settings/box", url.Values{}, reqOpt{noFollow: true}); p.Status != 405 && p.Status != 404 {
		t.Errorf("PUT /settings/box: %d, want 405", p.Status)
	}
	// A non-form content type is refused (415) or at least not accepted.
	if p := br.send(http.MethodPost, "/settings/box", nil, reqOpt{noFollow: true, hdr: http.Header{"Content-Type": {"application/json"}}}); p.Status < 400 {
		t.Errorf("POST with JSON content type accepted: %d", p.Status)
	}

	// --- Host allow-list for signed-in requests too, and for POSTs, and the
	// session is not even read (no Set-Cookie, nothing changes).
	for _, path := range getRoutes[:6] {
		p := br.send(http.MethodGet, path, nil, reqOpt{host: "evil.example", noFollow: true})
		if p.Status != 421 {
			t.Errorf("signed in GET %s with Host evil.example: %d, want 421", path, p.Status)
		}
	}
	if p := br.send(http.MethodPost, "/settings/box", url.Values{"csrf": {csrf}, "display_name": {"rebound"}}, reqOpt{host: "evil.example", noFollow: true}); p.Status != 421 {
		t.Errorf("POST with Host evil.example: %d, want 421", p.Status)
	}
	if got := a.status().Box.DisplayName; got != "carol-home" {
		t.Errorf("a rebound POST changed the name to %q", got)
	}
	// Allowed host names are live: add one, see it pass.
	a.putSettings(map[string]any{"web": map[string]any{"allowed_hosts": []string{"box.lan.test"}}})
	if p := anon.send(http.MethodGet, "/login", nil, reqOpt{host: "box.lan.test:8420", noJar: true, noFollow: true}); p.Status != 200 {
		t.Errorf("a configured host name: %d, want 200", p.Status)
	}

	// --- Secrets in answers: set alert secrets and check the pages.
	setAlertSecrets(t, br)
	pages := crawl(t, []*wbrowser{br})
	for u, p := range pages {
		for _, sec := range []string{webTestPassword, tok, alertWebhookSecret, alertSMTPSecret, br.cookie(), csrfOf(sess), invStr} {
			if sec != "" && strings.Contains(p.Body, sec) {
				// A page may carry the session's own csrf token (its forms
				// do); that is not a leak. Everything else is.
				if sec == csrfOf(sess) {
					continue
				}
				t.Errorf("a secret appears in %s", u)
			}
		}
	}
	for _, u := range br.seen {
		for _, sec := range []string{webTestPassword, tok, alertWebhookSecret, alertSMTPSecret, br.cookie(), csrfOf(sess), invStr} {
			if sec != "" && strings.Contains(u, sec) {
				t.Errorf("a secret appears in the URL %s", u)
			}
		}
	}
	if st := a.apiTextMust("/v1/settings"); strings.Contains(st, alertWebhookSecret) || strings.Contains(st, alertSMTPSecret) {
		t.Errorf("the local API settings answer shows an alert secret")
	}

	// --- Logout invalidates the session; the old cookie is dead.
	oldCookie := br.cookie()
	cname := "__Host-bwf_session=" + oldCookie
	lo := br.get("/settings").submitOpt("logout-form", nil, reqOpt{noFollow: true})
	if lo.Status != 303 || !strings.HasSuffix(lo.location(), "/login") {
		t.Errorf("logout: %d %q", lo.Status, lo.location())
	}
	if br.signedIn() {
		t.Errorf("signed in after logout")
	}
	replay := anon.send(http.MethodGet, "/settings", nil, reqOpt{noJar: true, cookie: cname, noFollow: true})
	if replay.Status != 303 {
		t.Errorf("replaying the logged-out cookie on /settings: %d, want 303 to /login", replay.Status)
	}
	rp2 := anon.send(http.MethodPost, "/settings/box", url.Values{"csrf": {csrf}, "display_name": {"replayed"}}, reqOpt{noJar: true, cookie: cname, noFollow: true})
	if rp2.Status != 403 {
		t.Errorf("replayed POST with the logged-out cookie: %d, want 403", rp2.Status)
	}
	if got := a.status().Box.DisplayName; got != "carol-home" {
		t.Errorf("a replayed session changed the name to %q", got)
	}

	// --- Sign in: wrong password refused, right one rotates the session.
	br2 := newWBrowser(t, base, fp)
	lp2 := br2.get("/login")
	anonCookie := br2.cookie()
	if anonCookie == "" || lp2.formOf("login-form").field("password").typ != "password" {
		t.Errorf("login page: anonymous cookie %q or no password field", anonCookie)
	}
	bad := lp2.submit("login-form", url.Values{"password": {webTestPassword + "x"}})
	if bad.Status < 400 || bad.Status == 429 || br2.signedIn() {
		t.Errorf("wrong password: %d signedIn=%v", bad.Status, br2.signedIn())
	}
	if strings.Contains(bad.Body, webTestPassword) {
		t.Errorf("a failed sign-in page contains the password")
	}
	good := br2.get("/login").submitOpt("login-form", url.Values{"password": {webTestPassword}}, reqOpt{noFollow: true})
	if good.Status != 303 {
		t.Fatalf("sign-in: %d %s", good.Status, good.notice())
	}
	checkCookie(t, good)
	if br2.cookie() == "" || br2.cookie() == anonCookie {
		t.Errorf("the session cookie was not rotated at sign-in")
	}
	if !br2.signedIn() {
		t.Fatalf("not signed in after a correct password")
	}
	if p := anon.send(http.MethodGet, "/settings", nil, reqOpt{noJar: true, noFollow: true, cookie: "__Host-bwf_session=" + anonCookie}); p.Status != 303 {
		t.Errorf("the pre-login cookie became authenticated: %d", p.Status)
	}

	// --- Password change: needs the current password, revokes the other
	// sessions, rotates this one, and the old password stops working.
	br3 := newWBrowser(t, base, fp)
	br3.get("/login").submit("login-form", url.Values{"password": {webTestPassword}})
	if !br3.signedIn() || !br2.signedIn() {
		t.Fatalf("two sessions expected")
	}
	pwPage := br2.get("/settings")
	newPW := "a different long passphrase 2"
	wrong := pwPage.submit("password-form", url.Values{"current": {"wrong wrong wrong"}, "password": {newPW}, "password2": {newPW}})
	if wrong.Status < 400 || wrong.byID("form-error") == nil {
		t.Errorf("password change with a wrong current password: %d", wrong.Status)
	}
	short := wrong.submit("password-form", url.Values{"current": {webTestPassword}, "password": {"short"}, "password2": {"short"}})
	if short.Status < 400 {
		t.Errorf("password change to a short password: %d", short.Status)
	}
	mism := short.submit("password-form", url.Values{"current": {webTestPassword}, "password": {newPW}, "password2": {newPW + "x"}})
	if mism.Status < 400 {
		t.Errorf("password change with mismatched new passwords: %d", mism.Status)
	}
	for _, p := range []*wpage{wrong, short, mism} {
		if strings.Contains(p.Body, newPW) || strings.Contains(p.Body, webTestPassword) {
			t.Errorf("a password form answer contains a password")
		}
		for _, fl := range p.forms()["password-form"].fields {
			if fl.typ == "password" && fl.value != "" {
				t.Errorf("password field %s re-filled", fl.name)
			}
		}
	}
	cookieBefore := br2.cookie()
	okpw := mism.submit("password-form", url.Values{"current": {webTestPassword}, "password": {newPW}, "password2": {newPW}})
	if okpw.Status != 200 || okpw.byID("form-error") != nil {
		t.Fatalf("password change: %d %s", okpw.Status, okpw.notice())
	}
	if br2.cookie() == cookieBefore || !br2.signedIn() {
		t.Errorf("password change must rotate the cookie and keep this session (cookie changed=%v signedIn=%v)", br2.cookie() != cookieBefore, br2.signedIn())
	}
	if br3.signedIn() {
		t.Errorf("another session survived the password change")
	}
	if p := anon.send(http.MethodGet, "/settings", nil, reqOpt{noJar: true, noFollow: true, cookie: "__Host-bwf_session=" + cookieBefore}); p.Status != 303 {
		t.Errorf("the pre-change cookie still works: %d", p.Status)
	}
	br4 := newWBrowser(t, base, fp)
	if br4.get("/login").submit("login-form", url.Values{"password": {webTestPassword}}); br4.signedIn() {
		t.Errorf("the old password still signs in")
	}
	br4.get("/login").submit("login-form", url.Values{"password": {newPW}})
	if !br4.signedIn() {
		t.Errorf("the new password does not sign in")
	}

	// --- TLS and plain HTTP: the fingerprint equals /v1/web's (the pin
	// above already checks it on every request); plain HTTP on the TLS port
	// from this computer with a loopback Host is served (DECISIONS.md
	// "Plain HTTP on loopback for servers"), with any other Host it
	// redirects to https; a restart keeps the certificate and drops
	// sessions.
	hostport := strings.TrimPrefix(base, "https://")
	_, port, _ := net.SplitHostPort(hostport)
	hc := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	pr, err := hc.Get("http://" + hostport + "/login")
	if err != nil {
		t.Fatalf("plain HTTP: %v", err)
	}
	pr.Body.Close()
	if cs := pr.Cookies(); pr.StatusCode != 200 || len(cs) != 1 || cs[0].Name != "bwf_session" || cs[0].Secure {
		t.Errorf("plain HTTP from loopback: %d, cookies %v, want 200 and bwf_session", pr.StatusCode, cs)
	}
	if req, _ := http.NewRequest(http.MethodGet, "http://"+hostport+"/", nil); req != nil {
		req.Host = net.JoinHostPort("192.0.2.1", port)
		r2, err := hc.Do(req)
		if err != nil {
			t.Fatalf("plain HTTP with a LAN Host: %v", err)
		}
		r2.Body.Close()
		if want := "https://" + req.Host + "/"; r2.StatusCode != 302 || r2.Header.Get("Location") != want {
			t.Errorf("plain HTTP with a LAN Host: %d Location %q, want 302 to %s", r2.StatusCode, r2.Header.Get("Location"), want)
		}
	}
	if req, _ := http.NewRequest(http.MethodGet, "http://"+hostport+"/", nil); req != nil {
		req.Host = "evil.example"
		if r2, err := hc.Do(req); err == nil {
			r2.Body.Close()
			if r2.StatusCode != 421 {
				t.Errorf("plain HTTP with Host evil.example: %d, want 421", r2.StatusCode)
			}
		}
	}
	if hsts := br4.get("/settings").Header.Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("Strict-Transport-Security is set: %q (contracts §20.2: never)", hsts)
	}

	// Rate limiting comes last (it blocks this source for a while). A fresh
	// source bucket first: a success refills it.
	rl := newWBrowser(t, base, fp)
	rl.get("/login").submit("login-form", url.Values{"password": {newPW}})
	rlout := newWBrowser(t, base, fp)
	page := rlout.get("/login")
	var statuses []int
	for i := 0; i < 5; i++ {
		p := page.submit("login-form", url.Values{"password": {"wrong password number " + strconv.Itoa(i)}})
		statuses = append(statuses, p.Status)
		if p.Status == 429 {
			t.Errorf("attempt %d of 5 was rate limited (capacity is 5)", i+1)
		}
		if p.Status < 400 {
			t.Errorf("a wrong password was accepted: %d", p.Status)
		}
		page = p
		if p.forms()["login-form"] == nil {
			page = rlout.get("/login")
		}
	}
	six := rlout.send(http.MethodPost, "/login", url.Values{"csrf": {csrfOf(rlout.get("/login"))}, "password": {"wrong again"}}, reqOpt{noFollow: true})
	if six.Status != 429 {
		t.Fatalf("6th attempt from one source: %d (earlier %v), want 429", six.Status, statuses)
	}
	if ra, err := strconv.Atoi(six.Header.Get("Retry-After")); err != nil || ra <= 0 || ra > 3600 {
		t.Errorf("429 Retry-After = %q, want a positive number of seconds", six.Header.Get("Retry-After"))
	}
	if !strings.Contains(six.Body, "bwf web password") {
		t.Errorf("the 429 page does not name the recovery command (bwf web password)")
	}
	assertHeaders(t, "429", six)
	// While blocked even the right password does not sign in (and costs no hash).
	rightBlocked := rlout.send(http.MethodPost, "/login", url.Values{"csrf": {csrfOf(rlout.get("/login"))}, "password": {newPW}}, reqOpt{noFollow: true})
	if rightBlocked.Status != 429 || rlout.signedIn() {
		t.Errorf("the right password while blocked: %d signedIn=%v, want 429", rightBlocked.Status, rlout.signedIn())
	}
	// A password re-entry is charged on the same bucket.
	if p := br4.get("/settings").submit("password-form", url.Values{"current": {"x"}, "password": {newPW}, "password2": {newPW}}); p.Status != 429 {
		t.Errorf("password change from a blocked source: %d, want 429", p.Status)
	}
	// The documented way out: the command line resets the buckets.
	if code, _ := a.call(http.MethodPost, "/v1/web/password", map[string]string{"password": "reset from the command line 3"}); code != 200 {
		t.Fatalf("POST /v1/web/password: %d", code)
	}
	if br4.signedIn() {
		t.Errorf("a command-line password reset left a web session alive")
	}
	afterReset := newWBrowser(t, base, fp)
	afterReset.get("/login").submit("login-form", url.Values{"password": {"reset from the command line 3"}})
	if !afterReset.signedIn() {
		t.Errorf("after the command-line reset the new password does not sign in")
	}

	// --- Restart: same fingerprint, sessions gone, no second token line.
	a.stop()
	a.start()
	base2, fp2 := a.webInfo()
	if fp2 != fp {
		t.Errorf("certificate fingerprint changed over a restart: %s -> %s", fp, fp2)
	}
	if afterReset2 := newWBrowser(t, base2, fp2); afterReset2.send(http.MethodGet, "/settings", nil, reqOpt{noJar: true, noFollow: true, cookie: "__Host-bwf_session=" + afterReset.cookie()}).Status != 303 {
		t.Errorf("a session survived a restart")
	}
	if n := strings.Count(w.logs.String(), tok); n != 1 {
		t.Errorf("the setup token appears %d times in the log, want exactly 1", n)
	}
	for _, sec := range []string{webTestPassword, newPW, "reset from the command line 3", "wrong password number", alertWebhookSecret, alertSMTPSecret, oldCookie, br4.cookie(), csrf, invStr} {
		if sec != "" && strings.Contains(w.logs.String(), sec) {
			t.Errorf("a secret appears in the log: %.12s...", sec)
		}
	}
}

// csrfOf is the csrf token of the first POST form of the page.
func csrfOf(p *wpage) string {
	for _, f := range p.forms() {
		if fl := f.field("csrf"); fl != nil {
			return fl.value
		}
	}
	return ""
}

func (p *wpage) isRedirectTo(suffix string) bool {
	return p.Status == 303 && strings.HasSuffix(p.location(), suffix)
}

// apiTextMust returns the body of a GET on the local API.
func (b *box) apiTextMust(path string) string {
	b.w.t.Helper()
	code, s := b.apiText(http.MethodGet, path, nil)
	if code != 200 {
		b.w.t.Fatalf("GET %s: %d", path, code)
	}
	return s
}

// checkCookie checks the session cookie's attributes in a Set-Cookie
// answer (contracts §20.6).
func checkCookie(t *testing.T, p *wpage) {
	t.Helper()
	var line string
	for _, c := range p.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, "__Host-bwf_session=") {
			line = c
		}
	}
	if line == "" {
		t.Errorf("%s: no __Host-bwf_session Set-Cookie (%v)", p.URL, p.Header.Values("Set-Cookie"))
		return
	}
	attrs := map[string]bool{}
	for _, part := range strings.Split(line, ";")[1:] {
		attrs[strings.ToLower(strings.TrimSpace(part))] = true
	}
	for _, need := range []string{"path=/", "secure", "httponly", "samesite=strict"} {
		if !attrs[need] {
			t.Errorf("session cookie lacks %s: %s", need, line)
		}
	}
	for a := range attrs {
		if strings.HasPrefix(a, "domain") || strings.HasPrefix(a, "expires") || strings.HasPrefix(a, "max-age") {
			t.Errorf("a session cookie must have no %s: %s", a, line)
		}
	}
}

// assertHeaders checks the §20.4 item 1 headers on any answer.
func assertHeaders(t *testing.T, what string, p *wpage) {
	t.Helper()
	csp := p.Header.Get("Content-Security-Policy")
	for _, need := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'", "form-action 'self'", "base-uri 'none'"} {
		if !strings.Contains(csp, need) {
			t.Errorf("%s: CSP lacks %q: %q", what, need, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "http") {
		t.Errorf("%s: CSP is loose: %q", what, csp)
	}
	for k, v := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "same-origin"} {
		if p.Header.Get(k) != v {
			t.Errorf("%s: %s = %q, want %q", what, k, p.Header.Get(k), v)
		}
	}
	if p.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("%s: HSTS is set", what)
	}
	if strings.Contains(p.Header.Get("Content-Type"), "text/html") && !strings.Contains(p.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("%s: HTML without Cache-Control: no-store (%q)", what, p.Header.Get("Cache-Control"))
	}
}
