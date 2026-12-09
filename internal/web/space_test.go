package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

func TestDefaultOffer(t *testing.T) {
	for _, c := range []struct{ free, want uint64 }{
		{0, 1e9}, {1.5e9, 1e9}, {5e9, 2e9}, {20e9, 10e9}, {100e9, 50e9},
		{999e9, 200e9}, {1e12, 500e9}, {50e12, 500e9},
	} {
		if got := defaultOffer(c.free); got != c.want {
			t.Errorf("defaultOffer(%d) = %d, want %d", c.free, got, c.want)
		}
	}
	if got := (spaceInfo{}).quotaDefault(); got != "500G" {
		t.Errorf("unknown free space: %q", got)
	}
	if got := (spaceInfo{Free: "100 GB", FreeBytes: 100e9}).quotaDefault(); got != "50 GB" {
		t.Errorf("100 GB free: %q", got)
	}
}

// TestInviteSuggestsQuota: the invite form is filled with the suggested
// space and says why; an offer above the free space is asked once
// (contracts §32.3).
func TestInviteSuggestsQuota(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.space = localapi.Space{FreeBytes: 200e9, TotalBytes: 1e12, BackupsBytes: 84e9, SuggestBytes: 150e9}
	b := e.browser()
	e.login(b)
	p := b.Get("/invite")
	if got := p.Forms()["invite-form"].Fields.Get("quota"); got != "150 GB" {
		t.Errorf("quota field %q", got)
	}
	for _, want := range []string{"take about 84 GB", "about 150 GB", "Free on this server now: 200 GB."} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("invite form lacks %q", want)
		}
	}
	p = b.Submit(p, "invite-form", url.Values{"quota": {"300G"}})
	if p.Status != http.StatusConflict || !strings.Contains(p.Body, "Offer it anyway") {
		t.Fatalf("an offer above the free space: %d", p.Status)
	}
	if _, made := lastCall(e.api.Calls(), "POST", "/v1/invites"); made {
		t.Fatal("the invite was made without the confirmation")
	}
	b.Submit(p, "invite-form", url.Values{"over_free": {"1"}})
	if _, made := lastCall(e.api.Calls(), "POST", "/v1/invites"); !made {
		t.Error("the confirmed invite was not made")
	}
	// No backups yet, no disk: the old default, no lines.
	e.api.space = localapi.Space{}
	p = b.Get("/invite")
	if got := p.Forms()["invite-form"].Fields.Get("quota"); got != "500G" || strings.Contains(p.Body, "Free on this server") {
		t.Errorf("without a suggestion: %q", got)
	}
}

// TestAcceptShowsFreeSpace: the accept form shows the free space and
// asks once before offering more.
func TestAcceptShowsFreeSpace(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.space = localapi.Space{FreeBytes: 50e9, TotalBytes: 1e12}
	b := e.browser()
	e.login(b)
	p := b.Get("/accept")
	if !strings.Contains(p.Body, "Free on this server now: 50 GB.") {
		t.Error("no free space on the accept form")
	}
	p = b.Submit(p, "accept-form", url.Values{"invite": {secretInvite}, "quota": {"100G"}})
	if p.Status != http.StatusConflict || !strings.Contains(p.Body, "more than the free space on this server (50 GB free now)") {
		t.Fatalf("an offer above the free space: %d", p.Status)
	}
	if _, done := lastCall(e.api.Calls(), "POST", "/v1/accept"); done {
		t.Fatal("accepted without the confirmation")
	}
	if strings.Contains(p.Body, secretInvite) {
		t.Error("the invite was filled in again")
	}
	b.Submit(p, "accept-form", url.Values{"invite": {secretInvite}, "over_free": {"1"}})
	if _, done := lastCall(e.api.Calls(), "POST", "/v1/accept"); !done {
		t.Error("the confirmed accept was not sent")
	}
}
