package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The owner follow-ups in the web UI (contracts §23.11).

// TestRemovalFormsFrozen: while the friend's data here is frozen the
// friend page still offers deleting the held files; the approve page
// shows the freeze warning and the override box; without the box, or
// without the typed name, nothing is called; with both the call carries
// override_freeze.
func TestRemovalFormsFrozen(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	e.api.mu.Lock()
	h := &e.api.status.Partners[0].Hold
	h.Here.FrozenByOwner, h.Here.FrozenByOwnerAt = true, time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	h.Here.HeldFiles, h.Here.HeldBytes = 12, 3<<20
	e.api.mu.Unlock()
	if p := b.Get(friend); !strings.Contains(p.Body, "although frozen") || !strings.Contains(p.Body, `href="/friends/`+partnerID+`/hold/approve"`) {
		t.Error("the friend page offers no deletion of held files while frozen")
	}
	p := b.Get(friend + "/hold/approve")
	for _, want := range []string{`id="override-block"`, `name="override_freeze"`, `name="confirm_name"`, "froze their data on this server", "cannot be put back", "will be told"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("approve page lacks %q", want)
		}
	}
	e.api.Calls()
	// No override box: 400, no changing call.
	if r := b.Submit(p, "approve-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}, "override_freeze": {""}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "frozen") {
		t.Errorf("without the override server: %d", r.Status)
	}
	if got := apiCalls(e); len(got) != 0 {
		t.Errorf("calls without the override server: %v", got)
	}
	b.Submit(b.Get(friend+"/hold/approve"), "approve-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}, "override_freeze": {"yes"}})
	got := apiCalls(e)
	if len(got) != 1 || !strings.Contains(got[0], "/hold/approve") || !strings.Contains(got[0], `"override_freeze":true`) {
		t.Errorf("calls: %v", got)
	}
	// Delete now of the active pairing, frozen: the same override box.
	d := b.Get(friend + "/unpair/delete")
	if !strings.Contains(d.Body, `id="override-block"`) {
		t.Error("the delete page has no override server while frozen")
	}
	if r := b.Submit(d, "delete-now-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}, "override_freeze": {""}}); r.Status != http.StatusBadRequest {
		t.Errorf("delete without the override server: %d", r.Status)
	}
	if n := lifecycleCalls(e, "/unpair/delete"); n != 0 {
		t.Errorf("%d delete calls without the override server", n)
	}
}

// TestRemoveActivePairing: an active pairing offers "Remove NAME's data
// from this box…"; its page warns that the pairing ends, names the sets
// that lose the friend, and needs the typed name.
func TestRemoveActivePairing(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	fp := b.Get(friend)
	if !strings.Contains(fp.Body, `id="remove-data"`) || !strings.Contains(fp.Body, "data from this server") {
		t.Fatal("no removal button on an active pairing")
	}
	d := b.Get(friend + "/unpair/delete")
	for _, want := range []string{"from this server", "This also ends the pairing", "loses this off-site copy", "End the pairing and delete"} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("delete page lacks %q", want)
		}
	}
	if strings.Contains(d.Body, `id="override-block"`) {
		t.Error("an override server while nothing is frozen")
	}
	e.api.Calls()
	if r := b.Submit(d, "delete-now-form", url.Values{"password": {testPassword}, "confirm_name": {"not them"}}); r.Status != http.StatusBadRequest {
		t.Errorf("wrong name: %d", r.Status)
	}
	if n := lifecycleCalls(e, "/unpair/delete"); n != 0 {
		t.Fatalf("%d calls with a wrong name", n)
	}
	r := b.Submit(b.Get(friend+"/unpair/delete"), "delete-now-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}})
	if r.Status != 200 || !strings.Contains(r.Body, "is being told") {
		t.Errorf("delete: %d", r.Status)
	}
	// A pairing that never connected: 204, the pairing is gone; to the
	// friends list.
	e.api.mu.Lock()
	e.api.deleteNow204 = true
	e.api.mu.Unlock()
	r = b.Submit(b.Get(friend+"/unpair/delete"), "delete-now-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}})
	if r.Status != 200 || !strings.HasSuffix(r.URL, "/friends") || !strings.Contains(r.Body, "never connected") {
		t.Errorf("delete of a never-connected pairing: %d %s", r.Status, r.URL)
	}
}

// TestRemovalRecordsAndDismiss: the storer's records with their delivery
// state; the owner's notice of a partner's removal and its Dismiss; the
// forget form asks again while a record is undelivered.
func TestRemovalRecordsAndDismiss(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	e.api.mu.Lock()
	p := &e.api.status.Partners[0]
	p.Removals = []localapi.RemovalView{
		{ID: 1, At: at, Kind: "held", Files: 4, Bytes: 4 << 20, Overrode: []string{}, Notified: localapi.RemovalNotifiedYes},
		{ID: 2, At: at, Kind: "area", Files: 9, Bytes: 9 << 20, Overrode: []string{"grace"}, Notified: localapi.RemovalNotifiedUnsupported},
	}
	p.RemovedByPartner = &localapi.PartnerRemovalView{ID: 3, Kind: "held", Files: 2, Bytes: 1 << 20, Overrode: []string{},
		At: at, LearnedAt: at, Message: "Bob removed 2 files " + xssAlert}
	e.api.mu.Unlock()
	fp := b.Get(friend)
	for _, want := range []string{"4 held files", "was told", "older version", `id="removed-by-partner"`, "Bob removed 2 files"} {
		if !strings.Contains(fp.Body, want) {
			t.Errorf("friend page lacks %q", want)
		}
	}
	if strings.Contains(fp.Body, xssAlert) {
		t.Error("the friend's notice is not escaped")
	}
	e.api.Calls()
	r := b.Submit(fp, "removal-dismiss", nil)
	if r.Status != 200 || strings.Contains(r.Body, `id="removed-by-partner"`) {
		t.Errorf("dismiss: %d", r.Status)
	}
	if got := apiCalls(e); !slices.Equal(got, []string{"POST /v1/partners/" + partnerID + "/removal/dismiss {}"}) {
		t.Errorf("calls: %v", got)
	}

	// An ended pairing with an undelivered record: forget asks again.
	e.api.mu.Lock()
	p = &e.api.status.Partners[0]
	p.Status = localapi.StatusUnpaired
	p.Unpair = &localapi.UnpairView{At: at, By: "me", Reason: "unpaired", GraceDays: 30, TheirDataDeleted: true, CanForget: true}
	p.Removals[1].Notified = localapi.RemovalNotifiedPending
	e.api.mu.Unlock()
	fp = b.Get(friend)
	if !strings.Contains(fp.Body, `name="confirm_untold"`) {
		t.Fatal("the forget form does not ask about the untold removal")
	}
	if r := b.Submit(fp, "forget-form", url.Values{"confirm_untold": {""}}); r.Status != http.StatusBadRequest {
		t.Errorf("forget without the server: %d", r.Status)
	}
	if n := lifecycleCalls(e, "/forget"); n != 0 {
		t.Errorf("%d forget calls without the server", n)
	}
	b.Submit(b.Get(friend), "forget-form", url.Values{"confirm_untold": {"yes"}})
	if n := lifecycleCalls(e, "/forget"); n != 1 {
		t.Errorf("%d forget calls", n)
	}
}

// TestFollowupSettings: /settings/storing, the forwarder's first port,
// the burst additions and the grace lead are sent; out-of-range values
// are refused without a call; a setting that a bwfd flag overrides says
// so.
func TestFollowupSettings(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	e.api.mu.Lock()
	e.api.settings.MaxSetsPerFriend = ptr(64)
	e.api.settings.ForwarderFirstPort = ptr[uint16](41900)
	e.api.settings.Overridden = []string{"forwarder_first_port", "alerts.grace_ending_lead_days"}
	if e.api.settings.Alerts == nil {
		e.api.settings.Alerts = &localapi.AlertSettings{}
	}
	e.api.settings.Alerts.HoldBurstBytes = ptr[int64](10 << 30)
	e.api.settings.Alerts.GraceEndingLeadDays = ptr(7)
	e.api.mu.Unlock()
	p := b.Get("/settings")
	for _, want := range []string{`id="h-storing"`, `name="max_sets_per_friend"`, `value="64"`, `value="41900"`, `value="10GiB"`,
		`id="override-forwarder_first_port"`, "--forwarder-port", `id="override-grace-lead"`, "--alert-grace-lead"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
	if strings.Contains(p.Body, `id="override-unreachable"`) {
		t.Error("an override note for a setting no flag sets")
	}
	e.api.Calls()
	put := func() map[string]any {
		e.api.mu.Lock()
		defer e.api.mu.Unlock()
		var m map[string]any
		json.Unmarshal([]byte(e.api.lastSettingsPut), &m)
		e.api.lastSettingsPut = ""
		return m
	}
	// Storing.
	if r := b.Submit(b.Get("/settings"), "storing-form", url.Values{"max_sets_per_friend": {"2000"}}); r.Status != http.StatusBadRequest {
		t.Errorf("2000 sets: %d", r.Status)
	}
	if m := put(); m != nil {
		t.Errorf("a PUT for 2000 sets: %v", m)
	}
	b.Submit(b.Get("/settings"), "storing-form", url.Values{"max_sets_per_friend": {"100"}})
	if m := put(); m["max_sets_per_friend"] != float64(100) {
		t.Errorf("storing PUT: %v", m)
	}
	// The forwarder's first port.
	if r := b.Submit(b.Get("/settings"), "forwarder-form", url.Values{"forwarder_first_port": {"80"}}); r.Status != http.StatusBadRequest {
		t.Errorf("port 80: %d", r.Status)
	}
	r := b.Submit(b.Get("/settings"), "forwarder-form", url.Values{"forwarder_first_port": {"42000"}})
	if m := put(); m["forwarder_first_port"] != float64(42000) || !strings.Contains(r.Body, "existing friends keep theirs") {
		t.Errorf("forwarder PUT: %v", m)
	}
	// Saving the address with the port unchanged (the flag's value shown)
	// does not send the port.
	b.Submit(b.Get("/settings"), "forwarder-form", url.Values{"forwarder_bind": {"127.0.0.1"}})
	if m := put(); m["forwarder_bind"] != "127.0.0.1" {
		t.Errorf("forwarder bind PUT: %v", m)
	} else if _, ok := m["forwarder_first_port"]; ok {
		t.Errorf("an unchanged port was sent: %v", m)
	}
	// Alerts: the burst additions and the lead.
	if r := b.Submit(b.Get("/settings"), "alerts-form", url.Values{"hold_burst_week_percent": {"101"}}); r.Status != http.StatusBadRequest {
		t.Errorf("101 percent: %d", r.Status)
	}
	if r := b.Submit(b.Get("/settings"), "alerts-form", url.Values{"hold_burst_size": {"1KiB"}}); r.Status != http.StatusBadRequest {
		t.Errorf("1 KiB: %d", r.Status)
	}
	put()
	b.Submit(b.Get("/settings"), "alerts-form", url.Values{"hold_burst_size": {"2GiB"}, "hold_burst_snapshots": {"50"},
		"hold_burst_week_percent": {"30"}, "grace_ending_lead_days": {"14"}})
	m := put()
	a, _ := m["alerts"].(map[string]any)
	if a["hold_burst_bytes"] != float64(2<<30) || a["hold_burst_snapshots"] != float64(50) || a["hold_burst_week_percent"] != float64(30) || a["grace_ending_lead_days"] != float64(14) {
		t.Errorf("alerts PUT: %v", a)
	}
	// Unchanged size and lead are not sent again.
	b.Submit(b.Get("/settings"), "alerts-form", nil)
	m = put()
	a, _ = m["alerts"].(map[string]any)
	if _, ok := a["hold_burst_bytes"]; ok {
		t.Errorf("an unchanged size was sent: %v", a)
	}
	if _, ok := a["grace_ending_lead_days"]; ok {
		t.Errorf("an unchanged lead was sent: %v", a)
	}
}
