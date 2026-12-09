package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// bwf web open (contracts §26.8.4).

// webFake answers GET /v1/web for a device on 127.0.0.1:8420.
func webFake(t *testing.T) (*localapitest.Server, map[string]string) {
	f := localapitest.New(t)
	f.Set("GET /v1/web", 200, localapi.WebStatus{Enabled: true, PasswordSet: true, Scheme: "http",
		Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}})
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

func withOpener(t *testing.T, fn func(string) error) {
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = fn
}

func TestWebOpen(t *testing.T) {
	const link = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"
	var opened []string
	withOpener(t, func(u string) error { opened = append(opened, u); return nil })

	f, env := webFake(t)
	f.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: time.Now().Add(time.Minute)})
	code, out, errs := runCLI(t, env, "", "web", "open")
	if code != 0 || len(opened) != 1 || opened[0] != link || !strings.Contains(out, "works once, for 60 seconds") {
		t.Fatalf("web open: %d %q %q opened %d", code, out, errs, len(opened))
	}
	if strings.Contains(out+errs, "SECRET") || strings.Contains(out+errs, "token") {
		t.Errorf("the link was printed")
	}
	if code, _, _ := runCLI(t, env, "", "web", "open", "--json"); code != 2 {
		t.Errorf("--json: %d", code)
	}

	// The fallbacks open the plain address and say why.
	for _, c := range []struct {
		status    int
		code, why string
	}{
		{409, localapi.CodeWebSetupNeeded, "setup token (bwf web token)"},
		{409, localapi.CodeWebNotLocal, "Sign in with your password."},
		{404, localapi.CodeUnknownAPI, "bwfd is an older version"},
	} {
		opened = nil
		f.SetError("POST /v1/web/signin-link", c.status, c.code, "x")
		code, out, errs := runCLI(t, env, "", "web", "open")
		if code != 0 || len(opened) != 1 || opened[0] != "http://127.0.0.1:8420/" || !strings.Contains(out, c.why) {
			t.Errorf("%s: %d %q %q %v", c.code, code, out, errs, opened)
		}
	}
	// web_off: the daemon's message, nothing opened, exit 1.
	opened = nil
	f.SetError("POST /v1/web/signin-link", 409, localapi.CodeWebOff, "the web UI is off (bwfd --web off)")
	if code, _, errs := runCLI(t, env, "", "web", "open"); code != 1 || len(opened) != 0 || !strings.Contains(errs, "the web UI is off") {
		t.Errorf("web_off: %d %q %v", code, errs, opened)
	}
	// No browser on a fallback: the plain address to open by hand.
	withOpener(t, func(string) error { return errors.New("no desktop session") })
	for code, want := range map[string]string{
		localapi.CodeWebNotLocal:    "Could not open a browser (no desktop session). Open http://127.0.0.1:8420/ and sign in with your password.",
		localapi.CodeWebSetupNeeded: "Could not open a browser (no desktop session). Open http://127.0.0.1:8420/ and enter the setup token (bwf web token).",
	} {
		f.SetError("POST /v1/web/signin-link", 409, code, "x")
		if c, _, errs := runCLI(t, env, "", "web", "open"); c != 1 || !strings.Contains(errs, want) {
			t.Errorf("%s without a browser: %d %q", code, c, errs)
		}
	}
	// No browser: the plain address to open by hand, never the link.
	withOpener(t, func(string) error { return errors.New("no desktop session") })
	f.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link})
	code, out, errs = runCLI(t, env, "", "web", "open")
	if code != 1 || !strings.Contains(errs, "Could not open a browser (no desktop session). Open http://127.0.0.1:8420/ and sign in with your password.") ||
		strings.Contains(out+errs, "SECRET") {
		t.Errorf("no browser: %d %q %q", code, out, errs)
	}
}

// TestWebOpenPage: bwf web open PAGE sends next, refuses a bad PAGE
// without calling bwfd, never prints the URL, and the fallback opens the
// plain address with the page (contracts §28.2.5).
func TestWebOpenPage(t *testing.T) {
	const link = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"
	var opened []string
	withOpener(t, func(u string) error { opened = append(opened, u); return nil })
	f, env := webFake(t)
	f.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: time.Now().Add(time.Minute)})
	code, out, errs := runCLI(t, env, "", "web", "open", "/snapshots")
	if code != 0 || len(opened) != 1 || opened[0] != link || strings.Contains(out+errs, "SECRET") {
		t.Fatalf("web open /snapshots: %d %q %q", code, out, errs)
	}
	var sent string
	for _, c := range f.Calls() {
		if c.Path == "/v1/web/signin-link" {
			sent = strings.TrimSpace(c.Body)
		}
	}
	if sent != `{"next":"/snapshots"}` {
		t.Errorf("sent %q", sent)
	}
	before := len(f.Calls())
	for _, bad := range []string{"snapshots", "//evil.example", "https://evil.example", "/x?y", "/X", ""} {
		code, _, errs := runCLI(t, env, "", "web", "open", bad)
		if code != 2 || !strings.Contains(errs, "PAGE must be a page of bwf's web UI, such as /snapshots") {
			t.Errorf("bad PAGE %q: %d %q", bad, code, errs)
		}
	}
	if code, _, _ := runCLI(t, env, "", "web", "open", "/a", "/b"); code != 2 {
		t.Errorf("two pages: %d", code)
	}
	if len(f.Calls()) != before {
		t.Errorf("a bad PAGE reached bwfd")
	}
	// The fallback: the plain address with the page.
	opened = nil
	f.SetError("POST /v1/web/signin-link", 409, localapi.CodeWebNotLocal, "x")
	if code, _, errs := runCLI(t, env, "", "web", "open", "/snapshots"); code != 0 || len(opened) != 1 || opened[0] != "http://127.0.0.1:8420/snapshots" {
		t.Errorf("fallback: %d %q %v", code, errs, opened)
	}
}

// TestWebOpenSetup: a setup link (no password yet) is opened, and the
// message says to choose a password there; the link is never printed.
func TestWebOpenSetup(t *testing.T) {
	const link = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRETSECRETSECRETSECRETSECRET"
	var opened []string
	withOpener(t, func(u string) error { opened = append(opened, u); return nil })
	f, env := webFake(t)
	f.Set("POST /v1/web/signin-link", 200, localapi.WebSignInLink{URL: link, ExpiresAt: time.Now().Add(time.Minute), Setup: true})
	code, out, errs := runCLI(t, env, "", "web", "open")
	if code != 0 || len(opened) != 1 || opened[0] != link ||
		!strings.Contains(out, "Opened bwf in your browser: choose a password there (the link works once, for 60 seconds).") ||
		strings.Contains(out+errs, "SECRET") || strings.Contains(out+errs, "token=") {
		t.Fatalf("web open in S0: %d %q %q", code, out, errs)
	}
	// No browser (an SSH session): the address and the setup token, not
	// a password that does not exist yet.
	withOpener(t, func(string) error { return errors.New("no desktop session") })
	code, out, errs = runCLI(t, env, "", "web", "open")
	if code != 1 || !strings.Contains(errs, "Could not open a browser (no desktop session). Open http://127.0.0.1:8420/ and enter the setup token (bwf web token).") ||
		strings.Contains(out+errs, "SECRET") {
		t.Errorf("S0 without a browser: %d %q %q", code, out, errs)
	}
	// A UI off loopback in S0 (web_not_local, no password): the token.
	opened = nil
	withOpener(t, func(u string) error { opened = append(opened, u); return nil })
	f.Set("GET /v1/web", 200, localapi.WebStatus{Enabled: true, Scheme: "https",
		Addresses: []string{"192.0.2.7:8420"}, URLs: []string{"https://192.0.2.7:8420/"}})
	f.SetError("POST /v1/web/signin-link", 409, localapi.CodeWebNotLocal, "x")
	code, out, errs = runCLI(t, env, "", "web", "open")
	if code != 0 || len(opened) != 1 || !strings.Contains(out, "the page asks for the setup token (bwf web token)") {
		t.Errorf("web_not_local in S0: %d %q %q %v", code, out, errs, opened)
	}
}
