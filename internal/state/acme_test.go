package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestACMESettingsRoundTrip: settings.web.acme is written, read back and
// validated (contracts §21.9); a file without it loads as off.
func TestACMESettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	if a := st.Get().Settings.Web.ACME; a.Domain != "" || a.On() || !a.TermsAcceptedAt.IsZero() || a.ChallengeOrDefault() != ACMEChallengeTLSALPN {
		t.Fatalf("default %+v", a)
	}
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	want := ACMESettings{Domain: "box.example.org", Email: "me@example.org", Challenge: ACMEChallengeHTTP,
		DirectoryURL: "https://acme-staging-v02.api.letsencrypt.org/directory", TermsAcceptedAt: at}
	if err := st.Update(func(s *State) error { s.Settings.Web.ACME = want; return nil }); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if !strings.Contains(string(raw), `"terms_accepted_at": "2026-12-06T10:00:00Z"`) ||
		!strings.Contains(string(raw), `"challenge": "http-01"`) {
		t.Errorf("on disk:\n%s", raw)
	}
	if got := mustOpen(t, dir).Get().Settings.Web.ACME; got != want {
		t.Errorf("read back %+v, want %+v", got, want)
	}

	// Off: terms_accepted_at is omitted while zero.
	if err := st.Update(func(s *State) error { s.Settings.Web.ACME = ACMESettings{}; return nil }); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, FileName))
	var doc struct {
		Settings struct {
			Web struct {
				ACME map[string]any `json:"acme"`
			} `json:"web"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Settings.Web.ACME["terms_accepted_at"]; ok || doc.Settings.Web.ACME["domain"] != "" {
		t.Errorf("acme off on disk: %v", doc.Settings.Web.ACME)
	}

	// A bad time fails the whole file.
	bad := strings.Replace(string(raw), `"directory_url": ""`, `"directory_url": "", "terms_accepted_at": "yesterday"`, 1)
	if bad == string(raw) {
		t.Fatal("fixture edit did not apply")
	}
	os.WriteFile(filepath.Join(dir, FileName), []byte(bad), 0o600)
	if _, err := Open(dir, Options{}); err == nil {
		t.Error("a bad terms_accepted_at loaded")
	}
}

// TestACMESettingsValidate: the §21.12.5 rules.
func TestACMESettingsValidate(t *testing.T) {
	at := time.Now()
	ok := []ACMESettings{
		{},
		{Domain: "box.example.org", TermsAcceptedAt: at},
		{Domain: "a.b", Challenge: ACMEChallengeTLSALPN, Email: "x@y.z", DirectoryURL: "https://ca.example/dir", TermsAcceptedAt: at},
	}
	for _, a := range ok {
		if err := a.validate(); err != nil {
			t.Errorf("%+v: %v", a, err)
		}
	}
	bad := []ACMESettings{
		{Domain: "box.example.org"}, // terms not accepted
		{Domain: "Box.example.org", TermsAcceptedAt: at},
		{Domain: "localhost", TermsAcceptedAt: at},
		{Domain: "box.local", TermsAcceptedAt: at},
		{Domain: "box", TermsAcceptedAt: at},
		{Domain: "192.0.2.1", TermsAcceptedAt: at},
		{Email: "Me <me@example.org>"},
		{Email: "not an address"},
		{Challenge: "dns-01"},
		{DirectoryURL: "http://ca.example/dir"},
		{DirectoryURL: "https://user:pw@ca.example/dir"},
		{DirectoryURL: "https://ca.example/" + strings.Repeat("a", 2048)},
	}
	for _, a := range bad {
		if err := a.validate(); err == nil {
			t.Errorf("%+v accepted", a)
		}
	}
	for in, want := range map[string]string{"": "", " Box.Example.Org. ": "box.example.org"} {
		if got, err := NormalizeACMEDomain(in); err != nil || got != want {
			t.Errorf("NormalizeACMEDomain(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"[::1]", "::1", "foo.localhost", "-a.example", "a_b.example"} {
		if _, err := NormalizeACMEDomain(in); err == nil {
			t.Errorf("NormalizeACMEDomain(%q) accepted", in)
		}
	}
}
