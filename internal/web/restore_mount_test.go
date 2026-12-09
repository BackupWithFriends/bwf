package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// A target in a container that is not on a mounted folder is refused by
// bwfd; the form then offers the "I understand" tick, and sent with it the
// request carries force (contracts §32.8).
func TestRestoreFormNotMountedForce(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	key := "POST /v1/sets/" + setID + "/restore"
	e.api.mu.Lock()
	e.api.errs = map[string]localapi.ErrorBody{key: {Error: localapi.CodeNotMounted,
		Message: "target: /nowhere is inside this container but not on a folder mounted into it. Restore into one of the mounted folders: /restore."}}
	e.api.errStatus = map[string]int{key: http.StatusConflict}
	e.api.mu.Unlock()

	p := b.Get("/sets/" + setID + "/restore")
	if strings.Contains(p.Body, `name="force"`) {
		t.Error("the tick is shown before any refusal")
	}
	p = b.Submit(p, "restore-form", url.Values{"target": {"/nowhere"}})
	if !strings.Contains(p.Body, "mounted folders: /restore") || !strings.Contains(p.Body, `name="force"`) {
		t.Fatalf("the refusal and the tick are not shown (%d):\n%s", p.Status, p.Body)
	}
	e.api.mu.Lock()
	e.api.errs = nil
	e.api.mu.Unlock()
	e.api.Calls()
	p = b.Submit(p, "restore-form", url.Values{"target": {"/nowhere"}, "force": {"1"}})
	if !strings.Contains(p.URL, "/restores/"+jobID) {
		t.Fatalf("after forcing: %d at %s", p.Status, p.URL)
	}
	for _, c := range e.api.Calls() {
		if c.Method == "POST" && strings.HasSuffix(c.Path, "/restore") && !strings.Contains(c.Body, `"force":true`) {
			t.Errorf("the request lacks force: %s", c.Body)
		}
	}
}
