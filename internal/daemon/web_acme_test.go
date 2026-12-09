package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// TestWebACMESettings: PUT /v1/settings with web.acme (contracts
// §21.12.5): checked before anything changes, the terms must be accepted
// to turn it on, the change reaches the running web UI at once (no
// restart), a failing CA gives the box warning web_certificate, and off
// clears it. The CA is an unreachable loopback address, so nothing leaves
// the host.
func TestWebACMESettings(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	b := w.newBox("Kitchen", withWeb("127.0.0.1:0"))
	ctx := context.Background()
	b.waitWeb()
	set, err := b.api.Settings(ctx)
	if err != nil || set.Web == nil || set.Web.ACME == nil || *set.Web.ACME.Domain != "" ||
		*set.Web.ACME.Challenge != state.ACMEChallengeTLSALPN || len(set.Web.ACME.Overridden) != 0 {
		t.Fatalf("GET acme: %+v %v", set.Web, err)
	}
	name := "Box.Example.org."
	dir := "https://127.0.0.1:1/directory"
	for _, bad := range []localapi.ACMESettings{
		{Domain: &name}, // terms not accepted
		{Domain: ptrTo("localhost"), AcceptTerms: ptrTo(true)},
		{Domain: &name, AcceptTerms: ptrTo(true), Email: ptrTo("x")},
		{Domain: &name, AcceptTerms: ptrTo(true), Challenge: ptrTo("dns-01")},
		{Domain: &name, AcceptTerms: ptrTo(true), DirectoryURL: ptrTo("http://ca.example/")},
		{TermsAcceptedAt: time.Now()},
	} {
		_, err := b.api.SetACME(ctx, bad)
		if apiStatus(err) != 400 {
			t.Errorf("%+v: %v, want 400", bad, err)
		}
	}
	if _, err := b.api.SetACME(ctx, localapi.ACMESettings{Domain: &name}); err == nil ||
		!strings.Contains(err.Error(), "accept_terms: the certificate authority's subscriber agreement must be accepted") {
		t.Errorf("missing accept_terms: %v", err)
	}
	if a := b.d.store.Get().Settings.Web.ACME; a.Domain != "" || a.Email != "" || a.DirectoryURL != "" || !a.TermsAcceptedAt.IsZero() {
		t.Fatalf("a refused request changed the setting: %+v", a)
	}

	got, err := b.api.SetACME(ctx, localapi.ACMESettings{Domain: &name, AcceptTerms: ptrTo(true), DirectoryURL: &dir,
		Email: ptrTo(" me@example.org ")})
	if err != nil {
		t.Fatal(err)
	}
	a := got.Web.ACME
	if *a.Domain != "box.example.org" || *a.Email != "me@example.org" || *a.DirectoryURL != dir || a.TermsAcceptedAt.IsZero() {
		t.Errorf("stored %+v", a)
	}
	// The running UI tries at once, fails (nothing listens on port 1),
	// warns and keeps the self-signed certificate.
	var ws localapi.WebStatus
	for i := 0; ; i++ {
		ws, _ = b.api.Web(ctx)
		if ws.ACME != nil && ws.ACME.State == localapi.ACMEStateFailed {
			break
		}
		if i > 500 {
			t.Fatalf("no failed attempt: %+v", ws.ACME)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ws.ACME.Domain != "box.example.org" || ws.ACME.Directory != dir || ws.ACME.Error == "" || !ws.CertSelfSigned {
		t.Errorf("web status %+v", ws.ACME)
	}
	found := false
	for _, h := range ws.AllowedHosts {
		found = found || h == "box.example.org"
	}
	if !found {
		t.Errorf("allowed hosts %v", ws.AllowedHosts)
	}
	warned := func() bool {
		for _, wn := range b.status().Warnings {
			if wn.Code == localapi.WarnWebCertificate && strings.Contains(wn.Message, "box.example.org") {
				return true
			}
		}
		return false
	}
	if !warned() {
		t.Errorf("no web_certificate warning: %+v", b.status().Warnings)
	}
	// Terms stay accepted; the name alone can change. Then off.
	if _, err := b.api.SetACME(ctx, localapi.ACMESettings{Domain: ptrTo("other.example.org")}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.SetACME(ctx, localapi.ACMESettings{Domain: ptrTo("")}); err != nil {
		t.Fatal(err)
	}
	if ws, _ := b.api.Web(ctx); ws.ACME != nil {
		t.Errorf("acme status after off: %+v", ws.ACME)
	}
	if warned() {
		t.Error("the warning stays after off")
	}
	evs, _ := b.api.Events(ctx)
	n := 0
	for _, e := range evs.Events {
		if e.Kind == evWeb && strings.Contains(e.Message, "Let's Encrypt") {
			n++
		}
	}
	if n < 3 {
		t.Errorf("%d Let's Encrypt events, want one per change and one for the failure", n)
	}
}

// TestWebACMEOverride: bwfd flags override fields for this run, GET shows
// them as in force, and they never reach state.json.
func TestWebACMEOverride(t *testing.T) {
	t.Parallel()
	o := WebACMEOverride{Domain: ptrTo(" Box.Example.org. "), Challenge: ptrTo("")}
	if err := o.Normalize(); err != nil || *o.Domain != "box.example.org" || *o.Challenge != state.ACMEChallengeTLSALPN {
		t.Fatalf("normalize: %v %+v", err, o)
	}
	for _, bad := range []WebACMEOverride{{Domain: ptrTo("")}, {Domain: ptrTo("box.local")}, {Email: ptrTo("a b")}, {Challenge: ptrTo("x")}} {
		if err := bad.Normalize(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	off := WebACMEOverride{Domain: ptrTo("off")}
	if err := off.Normalize(); err != nil || *off.Domain != "" {
		t.Errorf("off: %v %q", err, *off.Domain)
	}

	w := newTestWorld(t)
	b := w.newBox("Kitchen", func(c *Config) {
		withWeb("127.0.0.1:0")(c)
		c.WebACMEOverride = o
		c.ACMEDirectoryURL = "https://127.0.0.1:1/dir"
	})
	ctx := context.Background()
	b.waitWeb()
	set, err := b.api.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := set.Web.ACME
	if *a.Domain != "box.example.org" || strings.Join(a.Overridden, ",") != "domain,challenge" {
		t.Errorf("GET %+v", a)
	}
	if st := b.d.store.Get().Settings.Web.ACME; st.Domain != "" {
		t.Errorf("the flag reached state: %+v", st)
	}
	// The flag accepts the terms: the UI tries without a stored acceptance.
	for i := 0; ; i++ {
		ws, _ := b.api.Web(ctx)
		if ws.ACME != nil && ws.ACME.State == localapi.ACMEStateFailed && ws.ACME.Directory == "https://127.0.0.1:1/dir" {
			break
		}
		if i > 500 {
			t.Fatalf("no attempt under the flag: %+v", ws.ACME)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func ptrTo[T any](v T) *T { return &v }
