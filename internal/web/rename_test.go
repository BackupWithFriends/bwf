package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestFriendRenameForm: the friend page has a rename form that calls
// PUT /v1/partners/{id}/name and shows the new name; an error from the
// daemon is shown on the page with the form (contracts §33).
func TestFriendRenameForm(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	friend := "/friends/" + partnerID
	p := b.Get(friend)
	if _, ok := p.Forms()["rename-form"]; !ok {
		t.Fatal("no rename form on the friend page")
	}
	e.api.Calls()

	r := b.Submit(b.Get(friend), "rename-form", url.Values{"name": {"  Server B "}})
	if r.Status != http.StatusOK || !strings.Contains(r.URL, friend) || !strings.Contains(r.Body, "This friend is now called Server B.") {
		t.Errorf("rename: %d %s", r.Status, r.URL)
	}
	if got := apiCalls(e); len(got) != 1 || got[0] != `PUT /v1/partners/`+partnerID+`/name {"name":"Server B"}` {
		t.Errorf("calls: %v", got)
	}

	// An empty name is refused without a call.
	if r := b.Submit(b.Get(friend), "rename-form", url.Values{"name": {"  "}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "type a name") {
		t.Errorf("empty name: %d", r.Status)
	}
	if got := apiCalls(e); len(got) != 0 {
		t.Errorf("calls for an empty name: %v", got)
	}

	// A conflict from the daemon is shown.
	e.api.mu.Lock()
	e.api.errs["PUT /v1/partners/"+partnerID+"/name"] = localapi.ErrorBody{Error: "conflict", Message: "another friend is already called X"}
	e.api.errStatus["PUT /v1/partners/"+partnerID+"/name"] = http.StatusConflict
	e.api.mu.Unlock()
	if r := b.Submit(b.Get(friend), "rename-form", url.Values{"name": {"X"}}); r.Status != http.StatusConflict || !strings.Contains(r.Body, "another friend is already called X") {
		t.Errorf("conflict: %d", r.Status)
	}
}
