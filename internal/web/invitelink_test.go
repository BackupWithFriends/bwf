package web

// The invite link and the ready-to-send message (contracts §34).

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

func TestInviteCreatedMessage(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Submit(b.Get("/invite"), "invite-form", url.Values{"quota": {"500G"}})
	if p.Status != 200 {
		t.Fatalf("invite: %d", p.Status)
	}
	link := localapi.InviteLink(secretInvite)
	if got, _ := p.ByID("invite-link"); got != link {
		t.Errorf("#invite-link = %q, want %q", got, link)
	}
	msg, _ := p.ByID("invite-message")
	for _, want := range []string{"keep an encrypted copy of each other's backups", "500 GB", "expires on ", link, "bwf accept -): " + secretInvite} {
		if !strings.Contains(msg, want) {
			t.Errorf("message has no %q: %q", want, msg)
		}
	}
	// The raw invite is still the page's first textarea, as before.
	if got, _ := p.ByID("invite-string"); got != secretInvite || strings.Index(p.Body, secretInvite) > strings.Index(p.Body, "invite-message") {
		t.Errorf("#invite-string = %q, or not first", got)
	}
	copies := p.All("data-copy", "invite-message")
	if len(copies) != 1 || !strings.Contains(p.Body, `data-copy="invite-message" hidden>Copy message</button>`) {
		t.Errorf("no Copy message button: %v", copies)
	}
	if !strings.Contains(p.Body, `src="/static/app.js"`) {
		t.Error("no app.js for the copy buttons")
	}
	checkNoInlineCode(t, p)
}

// TestAcceptFragmentFill: /accept and /login load app.js; the script
// fills the accept form's field from the fragment and carries the fragment
// through the sign-in (a JS-free check: the ids it uses exist).
func TestAcceptFragmentFill(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	// The first stop, reached from another site without the session
	// cookie: public, sets no cookie, loads app.js.
	first := b.Get("/accept/link")
	if first.Status != 200 || !strings.Contains(first.URL, "/accept/link") || first.Header.Get("Set-Cookie") != "" {
		t.Errorf("/accept/link: %d at %s, Set-Cookie %q", first.Status, first.URL, first.Header.Get("Set-Cookie"))
	}
	if _, ok := first.ByID("accept-link"); !ok || !strings.Contains(first.Body, `src="/static/app.js"`) || !strings.Contains(first.Body, `href="/accept"`) {
		t.Error("/accept/link has no #accept-link, app.js or link to /accept")
	}
	lp := b.Get("/login")
	if !strings.Contains(lp.Body, `src="/static/app.js"`) {
		t.Error("the sign-in page does not load app.js")
	}
	if _, ok := lp.Forms()["login-form"]; !ok {
		t.Fatal("no #login-form")
	}
	e.login(b)
	p := b.Get("/accept")
	if !strings.Contains(p.Body, `src="/static/app.js"`) {
		t.Error("the accept page does not load app.js")
	}
	f, ok := p.Forms()["accept-form"]
	if !ok {
		t.Fatal("no #accept-form")
	}
	if _, ok := f.Fields["invite"]; !ok {
		t.Error("the accept form has no invite field")
	}
	if !strings.Contains(p.Body, `<textarea id="invite" name="invite"`) {
		t.Error("the invite field's id is not invite")
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	for _, want := range []string{`window.location.hash`, `getElementById("accept-link")`, `window.location.replace("/accept" + window.location.hash)`, `getElementById("invite")`, `"accept-form"`, `getElementById("login-form")`, `"/accept"`, `replaceState`} {
		if !strings.Contains(src, want) {
			t.Errorf("app.js has no %s", want)
		}
	}
	// The script never sends the invite anywhere.
	for _, bad := range []string{"console.", "sendBeacon", "XMLHttpRequest", "innerHTML", "localStorage", "sessionStorage"} {
		if strings.Contains(src, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
}

// TestLoginNextAccept: after the sign-in, next=/accept goes to /accept;
// any other next is ignored.
func TestLoginNextAccept(t *testing.T) {
	e := newEnv(t, envOpts{})
	for _, c := range []struct{ next, want string }{
		{"/accept", "/accept"},
		{"/sets", "/"},
		{"https://example.org/accept", "/"},
		{"", "/"},
	} {
		b := e.browser()
		p := b.Submit(b.Get("/login"), "login-form", url.Values{"password": {testPassword}, "next": {c.next}})
		u, err := url.Parse(p.URL)
		if err != nil || p.Status != 200 || u.Path != c.want {
			t.Errorf("next=%q: %d at %s, want %s", c.next, p.Status, p.URL, c.want)
		}
	}
}
