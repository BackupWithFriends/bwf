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

// apiCalls returns the recorded calls as "METHOD PATH?QUERY BODY".
func apiCalls(e *env) []string {
	var out []string
	for _, c := range e.api.Calls() {
		if c.Method == "GET" {
			continue
		}
		s := c.Method + " " + c.Path
		if c.Query != "" {
			s += "?" + c.Query
		}
		if b := strings.TrimSpace(c.Body); b != "" {
			s += " " + b
		}
		out = append(out, s)
	}
	return out
}

// TestHoldForms: the friend page's delete protection forms call the
// right endpoints; approval, put back and deleting an old set's copy
// need the password (contracts §21.11).
func TestHoldForms(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	p := b.Get(friend)
	for _, want := range []string{`id="hold"`, "Delete protection", "Approve deletions", "Ask to put back", "only", "becoming 7 days on"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("friend page lacks %q", want)
		}
	}
	forms := p.Forms()
	for _, id := range []string{"hold-form", "hold-freeze-here", "hold-unfreeze-here", "hold-freeze-there", "hold-unfreeze-there", "hold-putback-there", "purge-cancel-" + oldSetID, "purge-form-" + oldSetID2} {
		if _, ok := forms[id]; !ok {
			t.Errorf("no form %s", id)
		}
	}
	if _, ok := forms["hold-putback-here"]; ok {
		t.Error("a put back form here while nothing is frozen here")
	}
	e.api.Calls()

	// The setting.
	b.Submit(b.Get(friend), "hold-form", url.Values{"mode": {"days"}, "days": {"14"}})
	b.Submit(b.Get(friend), "hold-form", url.Values{"mode": {"until_approved"}})
	if r := b.Submit(b.Get(friend), "hold-form", url.Values{"mode": {"days"}, "days": {"3"}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "7 to 365") {
		t.Errorf("3 days: %d", r.Status)
	}
	// Approval: a wrong password is refused without a call.
	if r := b.Submit(b.Get(friend+"/hold/approve"), "approve-form", url.Values{"password": {"wrong"}, "confirm_name": {xssName}}); r.Status != http.StatusForbidden {
		t.Errorf("approve with a wrong password: %d", r.Status)
	}
	// A wrong or missing name: 400, no call (contracts §23.11).
	for _, name := range []string{"", "somebody"} {
		if r := b.Submit(b.Get(friend+"/hold/approve"), "approve-form", url.Values{"password": {testPassword}, "confirm_name": {name}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "name to confirm") {
			t.Errorf("approve with the name %q: %d", name, r.Status)
		}
	}
	r := b.Submit(b.Get(friend+"/hold/approve"), "approve-form", url.Values{"password": {testPassword}, "confirm_name": {" " + strings.ToUpper(xssName) + " "}})
	if r.Status != 200 || !strings.Contains(r.URL, friend) || !strings.Contains(r.Body, "Deleted 12 held files") || strings.Contains(r.Body, xssAlert) {
		t.Errorf("approve: %d %s", r.Status, r.URL)
	}
	// A 409 (frozen) is shown on the approve page.
	e.api.mu.Lock()
	e.api.errs["POST /v1/partners/"+partnerID+"/hold/approve"] = localapi.ErrorBody{Error: "conflict", Message: "frozen by them"}
	e.api.errStatus["POST /v1/partners/"+partnerID+"/hold/approve"] = http.StatusConflict
	e.api.mu.Unlock()
	if r := b.Submit(b.Get(friend+"/hold/approve"), "approve-form", url.Values{"password": {testPassword}, "confirm_name": {xssName}}); r.Status != http.StatusConflict || !strings.Contains(r.Body, "frozen by them") {
		t.Errorf("approve while frozen: %d", r.Status)
	}
	// Freeze, put back (password), old sets.
	b.Submit(b.Get(friend), "hold-freeze-here", nil)
	b.Submit(b.Get(friend), "hold-unfreeze-there", nil)
	if r := b.Submit(b.Get(friend), "hold-putback-there", url.Values{"password": {"wrong"}}); r.Status != http.StatusForbidden {
		t.Errorf("put back with a wrong password: %d", r.Status)
	}
	b.Submit(b.Get(friend), "hold-putback-there", url.Values{"password": {testPassword}})
	if r := b.Submit(b.Get(friend), "purge-form-"+oldSetID2, url.Values{"password": {"wrong"}}); r.Status != http.StatusForbidden {
		t.Errorf("purge with a wrong password: %d", r.Status)
	}
	b.Submit(b.Get(friend), "purge-form-"+oldSetID2, url.Values{"password": {testPassword}})
	b.Submit(b.Get(friend), "purge-cancel-"+oldSetID, nil)

	e.api.mu.Lock()
	through := e.api.status.Partners[0].Hold.AsOf.UTC().Format(time.RFC3339Nano)
	e.api.mu.Unlock()
	want := []string{
		`PUT /v1/partners/` + partnerID + `/hold {"days":14}`,
		`PUT /v1/partners/` + partnerID + `/hold {"until_approved":true}`,
		`POST /v1/partners/` + partnerID + `/hold/approve {"through":"` + through + `"}`,
		`POST /v1/partners/` + partnerID + `/hold/approve {"through":"` + through + `"}`,
		`POST /v1/partners/` + partnerID + `/hold/freeze {"where":"here"}`,
		`POST /v1/partners/` + partnerID + `/hold/unfreeze {"where":"there"}`,
		`POST /v1/partners/` + partnerID + `/hold/put-back {"where":"there"}`,
		`POST /v1/set-purges {"set_id":"` + oldSetID2 + `","partners":["` + partnerID + `"]}`,
		`DELETE /v1/set-purges/` + oldSetID + `?partner=` + partnerID,
	}
	if got := apiCalls(e); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestHoldApproveBound: the approve page sends back the as_of of the
// hold view it showed (contracts §21.5.2), refuses a form without it
// without calling the API, and with the burst alert on shows a warning
// and needs a checkbox that it passes as confirm_burst; a pending
// shortening the approval completes is named (review finding: the
// approval was not bound to what the page showed).
func TestHoldApproveBound(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	asOf := time.Date(2026, 12, 5, 9, 30, 0, 123456789, time.UTC)
	e.api.mu.Lock()
	h := &e.api.status.Partners[0].Hold
	h.AsOf = asOf
	h.BurstHere = true
	h.Theirs.Pending = &localapi.HoldPending{Value: localapi.HoldValue{Days: 10}}
	e.api.mu.Unlock()
	p := b.Get(friend + "/hold/approve")
	for _, want := range []string{`id="burst-warning"`, `name="confirm_burst"`, "shorter delete protection (10 days) takes effect here",
		"Files deleted after this page was shown stay held"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("approve page lacks %q", want)
		}
	}
	e.api.Calls()
	// No through (a stale or hand-made form): 400, no call.
	if r := b.Submit(p, "approve-form", url.Values{"password": {testPassword}, "through": {}, "confirm_name": {xssName}}); r.Status != http.StatusBadRequest {
		t.Errorf("without through: %d", r.Status)
	}
	if got := apiCalls(e); len(got) != 0 {
		t.Errorf("calls without through: %v", got)
	}
	b.Submit(b.Get(friend+"/hold/approve"), "approve-form", url.Values{"password": {testPassword}, "confirm_burst": {"yes"}, "confirm_name": {xssName}})
	want := []string{`POST /v1/partners/` + partnerID + `/hold/approve {"through":"2026-12-05T09:30:00.123456789Z","confirm_burst":true}`}
	if got := apiCalls(e); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestSetDeletePurgeAndBurstSetting: the set delete page's checkbox
// deletes the copies on friends; the alert form sends the burst
// threshold.
func TestSetDeletePurgeAndBurstSetting(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/sets/" + setID + "/delete")
	if !strings.Contains(p.Body, "Also delete its copies") || !strings.Contains(p.Body, "30 days with") {
		t.Errorf("set delete page: %s", p.Body)
	}
	e.api.Calls()
	b.Submit(p, "delete-form", url.Values{"purge_friends": {"1"}})
	b.Submit(b.Get("/sets/"+setID+"/delete"), "delete-form", nil)
	want := []string{"DELETE /v1/sets/" + setID + "?purge_friends=true", "DELETE /v1/sets/" + setID}
	if got := apiCalls(e); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}

	b.Submit(b.Get("/settings"), "alerts-form", url.Values{"hold_burst_percent": {"0"}})
	var put localapi.Settings
	if err := json.Unmarshal([]byte(e.api.lastSettingsPut), &put); err != nil || put.Alerts == nil ||
		put.Alerts.HoldBurstPercent == nil || *put.Alerts.HoldBurstPercent != 0 {
		t.Errorf("PUT body %q", e.api.lastSettingsPut)
	}
	if r := b.Submit(b.Get("/settings"), "alerts-form", url.Values{"hold_burst_percent": {"101"}}); r.Status != http.StatusBadRequest {
		t.Errorf("101 %%: %d", r.Status)
	}
}
