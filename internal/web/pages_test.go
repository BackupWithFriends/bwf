package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// getRoutes are every GET page of a configured box, with ids from the
// fake.
var getRoutes = []string{
	"/", "/friends", "/friends/" + partnerID, "/friends/" + partnerID + "/hold/approve", "/invite", "/invites/" + inviteID, "/accept",
	"/sets", "/sets/new", "/sets/" + setID, "/sets/" + setID + "/edit", "/sets/" + setID + "/delete",
	"/sets/" + setID + "/snapshots?from=local", "/sets/" + setID + "/snapshots?from=" + partnerID,
	"/sets/" + setID + "/restore?from=" + partnerID + "&snapshot=latest", "/restores/" + jobID,
	"/recovery", "/recovery/import", "/recovery/remote-sets", "/settings", "/diagnostics",
	"/welcome/name", "/welcome/folders", "/welcome/sheet", "/welcome/friend",
}

// hostile are the raw strings that must never appear unescaped.
var hostile = []string{xssName, xssLabel, xssAlert, xssBox, xssPath, "<script>alert", "<img src=x", "<svg onload", "<b>&amp;", "<i>"}

// checkPage asserts what every HTML page must satisfy: the security
// headers, no-store, no unescaped hostile text, no secret, no inline
// script or style, and every POST form with an id and the csrf field.
func checkPage(t *testing.T, p *webtest.Page, secrets ...string) {
	t.Helper()
	checkHeaders(t, p.URL, p.Header)
	if cc := p.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s: Cache-Control %q", p.URL, cc)
	}
	for _, h := range hostile {
		if strings.Contains(p.Body, h) {
			t.Errorf("%s: unescaped %q in the page", p.URL, h)
		}
	}
	for _, s := range append(secrets, secretInvite, secretWebhook, secretSMTP, testPassword, "$argon2id") {
		if s != "" && strings.Contains(p.Body, s) {
			t.Errorf("%s: secret %q in the page", p.URL, s)
		}
	}
	checkNoInlineCode(t, p)
	checkForms(t, p)
}

var (
	inlineScript = regexp.MustCompile(`<script(?:\s[^>]*)?>[^<]`)
	styleAttr    = regexp.MustCompile(`<[^>]*\sstyle\s*=`)
	onAttr       = regexp.MustCompile(`<[^>]*\son[a-z]+\s*=`)
)

// checkNoInlineCode: no inline <script>, no style= and no on*= attribute
// (the CSP forbids them; every page works without JavaScript).
func checkNoInlineCode(t *testing.T, p *webtest.Page) {
	t.Helper()
	// Hostile text is escaped, so a match here is markup.
	if inlineScript.MatchString(p.Body) || styleAttr.MatchString(p.Body) || onAttr.MatchString(p.Body) {
		t.Errorf("%s: inline script, style= or on*= attribute", p.URL)
	}
	if strings.Contains(p.Body, "<style") {
		t.Errorf("%s: inline <style>", p.URL)
	}
}

// checkForms: every form is method=post with an id and a csrf field.
func checkForms(t *testing.T, p *webtest.Page) {
	t.Helper()
	all := p.All("action", "")
	for _, f := range all {
		if f["#tag"] != "form" {
			continue
		}
		if f["id"] == "" {
			t.Errorf("%s: a form without an id (action %s)", p.URL, f["action"])
		}
		if strings.ToLower(f["method"]) != "post" {
			t.Errorf("%s: form %s is not method=post", p.URL, f["id"])
		}
	}
	for id, f := range p.Forms() {
		if f.Fields.Get("csrf") == "" {
			t.Errorf("%s: form %s has no csrf field", p.URL, id)
		}
	}
}

func TestEveryPageRenders(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	for _, path := range getRoutes {
		p := b.Get(path)
		if p.Status != http.StatusOK {
			t.Errorf("GET %s: status %d: %s", path, p.Status, p.Body)
			continue
		}
		checkPage(t, p)
	}
}

func TestPostAnswersEscapeAndHideSecrets(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	// The pages that render POST answers.
	p := b.Submit(b.Get("/invite"), "invite-form", url.Values{"quota": {"500G"}})
	if p.Status != 200 {
		t.Fatalf("invite: %d", p.Status)
	}
	got, _ := p.ByID("invite-string")
	if got != secretInvite {
		t.Fatalf("invite string %q", got)
	}
	checkHeaders(t, p.URL, p.Header)
	checkNoInlineCode(t, p)
	checkForms(t, p)

	p = b.Submit(b.Get("/recovery"), "sheet-form", url.Values{"password": {testPassword}})
	if p.Status != 200 || len(p.All("data-key-pos", "")) != 32 || len(p.All("data-sheet-pos", "")) != 42 {
		t.Fatalf("sheet: %d, %d key words", p.Status, len(p.All("data-key-pos", "")))
	}
	for _, h := range hostile {
		if strings.Contains(p.Body, h) {
			t.Errorf("sheet: unescaped %q", h)
		}
	}
	p = b.Submit(p, "challenge-form", nil)
	if p.Status != 200 || !strings.Contains(p.Body, "Word 7 (row 2, word 3)") {
		t.Fatalf("challenge: %d", p.Status)
	}
	checkPage(t, p, sheetWordList...)
	p = b.Submit(b.Get("/settings"), "alert-test-form", nil)
	checkPage(t, p)
}

func TestEscaping(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/friends/" + partnerID)
	// The escaped forms are present: the name is shown as text.
	if !strings.Contains(p.Body, "&lt;script&gt;alert(&#34;name&#34;)&lt;/script&gt;") {
		t.Errorf("escaped friend name not found")
	}
	p = b.Get("/sets/" + setID)
	if !strings.Contains(p.Body, "Photos &#34;quoted&#34; &lt;b&gt;&amp;amp; &#39;x&#39;&lt;/b&gt;") {
		t.Errorf("escaped set label not found")
	}
}

func TestNoTrustedTypes(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`template\.(HTML|URL|JS|JSStr|CSS|HTMLAttr|Srcset)\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if re.Match(b) {
			t.Errorf("%s converts a value to a trusted template type", f)
		}
	}
}

func TestTemplatesParse(t *testing.T) {
	s := &Server{now: time.Now}
	if err := s.parseTemplates(); err != nil {
		t.Fatal(err)
	}
	if len(s.pages) != len(pageTemplates) {
		t.Fatalf("%d of %d templates", len(s.pages), len(pageTemplates))
	}
	entries, _ := assets.ReadDir("templates")
	for _, en := range entries {
		name := en.Name()
		if name == "layout.html" || name == "partials.html" || name == "host_refused.html" {
			continue
		}
		if _, ok := s.pages[name]; !ok {
			t.Errorf("template %s is not parsed", name)
		}
	}
}

func TestBYOCommands(t *testing.T) {
	p := localapi.Partner{ID: "9f2c4e6a00112233445566778899aabb", RepoURL: "rest:http://127.0.0.1:8431/", Forwarder: "127.0.0.1:8431",
		DisplayName: `$(rm -rf ~); 'x' "y" ` + "`z`", Name: `$(touch /tmp/pwned)`}
	b := BYOCommands(p)
	want := BYO{
		Env:     "export RESTIC_REPOSITORY='rest:http://127.0.0.1:8431/'\nexport RESTIC_PASSWORD_FILE=\"$HOME/.config/bwf-restic/9f2c4e6a.password\"",
		Init:    "umask 077\nmkdir -p \"$HOME/.config/bwf-restic\"\ntest -e \"$RESTIC_PASSWORD_FILE\" || head -c 32 /dev/urandom | base64 > \"$RESTIC_PASSWORD_FILE\"\nrestic init",
		Backup:  "restic backup /path/to/data",
		Restore: "restic snapshots\nrestic restore latest --target /path/to/restore",
		Cron:    "30 2 * * * RESTIC_REPOSITORY='rest:http://127.0.0.1:8431/' RESTIC_PASSWORD_FILE=\"$HOME/.config/bwf-restic/9f2c4e6a.password\" restic backup --quiet /path/to/data",
	}
	if b.Env != want.Env || b.Init != want.Init || b.Backup != want.Backup || b.Restore != want.Restore || b.Cron != want.Cron {
		t.Errorf("BYO:\n%+v\nwant\n%+v", b, want)
	}
	if !b.Loopback {
		t.Error("loopback forwarder not recognised")
	}
	for _, s := range []string{b.Env, b.Init, b.Backup, b.Restore, b.Cron} {
		if strings.Contains(s, "rm -rf") || strings.Contains(s, "pwned") {
			t.Error("a friend's name is in a command")
		}
	}
	// IPv6 and wildcard binds.
	p6 := localapi.Partner{ID: p.ID, RepoURL: "rest:http://[::1]:8431/", Forwarder: "[::1]:8431"}
	if b6 := BYOCommands(p6); !strings.Contains(b6.Env, "export RESTIC_REPOSITORY='rest:http://[::1]:8431/'") || !b6.Loopback {
		t.Errorf("IPv6: %+v", b6)
	}
	pw := localapi.Partner{ID: p.ID, RepoURL: "rest:http://127.0.0.1:8431/", Forwarder: "0.0.0.0:8431"}
	if bw := BYOCommands(pw); bw.Loopback || !strings.Contains(bw.Cron, "RESTIC_REPOSITORY='rest:http://127.0.0.1:8431/'") {
		t.Errorf("wildcard: %+v", bw)
	}
	if br := BYOCommands(localapi.Partner{ID: p.ID, Kind: "replace"}); !br.RestoreFirst {
		t.Error("replace does not put the restore first")
	}
}

// The friend page shows the commands in pre[data-run] in page order.
func TestFriendPageCommands(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/friends/" + partnerID)
	runs := p.All("data-run", "")
	var ids []string
	for _, r := range runs {
		ids = append(ids, r["id"])
	}
	if strings.Join(ids, ",") != "byo-env,byo-init,byo-backup,byo-restore" {
		t.Fatalf("data-run blocks %v", ids)
	}
	env, _ := p.ByID("byo-env")
	if env != BYOCommands(e.api.status.Partners[0]).Env {
		t.Errorf("byo-env text %q", env)
	}
	if p.Attr("connection", "data-state") != "connected" {
		t.Error("connection state hook")
	}
	if _, ok := p.MetaRefresh(); ok {
		t.Error("a connected friend page refreshes")
	}
}

// TestEmptyAndStatePages renders the pages of an empty box and the page
// states the full fixture does not reach (a connecting friend, running
// and succeeded restores).
func TestEmptyAndStatePages(t *testing.T) {
	e := newEnv(t, envOpts{empty: true})
	b := e.browser()
	e.login(b)
	for _, path := range []string{"/", "/friends", "/invite", "/accept", "/sets", "/sets/new", "/recovery",
		"/recovery/import", "/recovery/remote-sets", "/settings", "/diagnostics",
		"/welcome/name", "/welcome/folders", "/welcome/sheet", "/welcome/friend"} {
		p := b.Get(path)
		if p.Status != http.StatusOK {
			t.Errorf("empty server, GET %s: status %d", path, p.Status)
			continue
		}
		checkPage(t, p)
	}

	f := newEnv(t, envOpts{})
	fb := f.browser()
	f.login(fb)
	f.api.mu.Lock()
	f.api.status.Partners[0].Connection = localapi.Connecting
	f.api.status.Partners[0].LastError = ""
	f.api.mu.Unlock()
	p := fb.Get("/friends/" + partnerID)
	if n, ok := p.MetaRefresh(); !ok || n != refreshConnecting || p.Attr("connection", "data-state") != "connecting" {
		t.Errorf("connecting friend: refresh %d %v", n, ok)
	}
	checkPage(t, p)
	for _, st := range []string{"running", "succeeded", "canceled"} {
		f.api.mu.Lock()
		f.api.restoreState = st
		f.api.mu.Unlock()
		p := fb.Get("/restores/" + jobID)
		if p.Status != 200 || p.Attr("restore-state", "data-state") != st {
			t.Errorf("restore %s: %d %q", st, p.Status, p.Attr("restore-state", "data-state"))
		}
		_, refresh := p.MetaRefresh()
		if refresh != (st == "running") {
			t.Errorf("restore %s: refresh %v", st, refresh)
		}
		checkPage(t, p)
	}
}

// walkPages calls check on every GET page of a configured box and of a
// first-run box (the setup page).
func walkPages(t *testing.T, check func(*testing.T, *webtest.Page)) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	check(t, b.Get("/login"))
	e.login(b)
	for _, path := range getRoutes {
		check(t, b.Get(path))
	}
	f := newEnv(t, envOpts{noAdmin: true, empty: true})
	check(t, f.browser().Get("/setup"))
}

// TestEveryFormHasCSRFAndID: every form is a POST with an id and the
// csrf field (§20.9).
func TestEveryFormHasCSRFAndID(t *testing.T) {
	walkPages(t, checkForms)
}

// TestPagesWithoutJS: no inline script, style or event handler, and every
// action is a form or a link; app.js only adds the copy and print buttons,
// which are hidden without it.
func TestPagesWithoutJS(t *testing.T) {
	walkPages(t, func(t *testing.T, p *webtest.Page) {
		checkNoInlineCode(t, p)
		for _, el := range p.All("data-copy", "") {
			if _, hidden := el["hidden"]; !hidden {
				t.Errorf("%s: a copy button is visible without JavaScript", p.URL)
			}
		}
		if strings.Contains(p.Body, "<script") && !strings.Contains(p.Body, `<script src="/static/app.js" defer></script>`) {
			t.Errorf("%s: a script other than app.js", p.URL)
		}
	})
}
