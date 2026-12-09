package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The restore form sends exactly what was chosen, for the set of the page:
// with three sets the middle one is restored (so neither "first" nor
// "last" set mutants pass), from the friend's copy, a given snapshot, a
// target and two include paths.
func TestRestoreFormFullRequest(t *testing.T) {
	e := newEnv(t, envOpts{})
	const first, mid, last = "11111111111111111111111111111111", "22222222222222222222222222222222", "33333333333333333333333333333333"
	e.api.mu.Lock()
	base := e.api.status.Sets[0]
	var sets []localapi.Set
	for _, id := range []string{first, mid, last} {
		s := base
		s.ID, s.Label = id, "Set "+id[:2]
		sets = append(sets, s)
	}
	e.api.status.Sets = sets
	e.api.mu.Unlock()

	b := e.browser()
	e.login(b)
	p := b.Get("/sets/" + mid + "/restore?from=" + partnerID)
	if p.Status != http.StatusOK {
		t.Fatalf("restore form: %d", p.Status)
	}
	if got := p.Forms()["restore-form"].Fields.Get("from"); got != partnerID {
		t.Errorf("the form's from is %q, want the friend from the link", got)
	}
	e.api.Calls()
	p = b.Submit(p, "restore-form", url.Values{"from": {partnerID}, "snapshot": {"abcdef12"},
		"target": {"/restore/here"}, "include": {"/a/b\n/c d\n"}})
	if !strings.Contains(p.URL, "/restores/"+jobID) {
		t.Fatalf("after the restore form: %d at %s", p.Status, p.URL)
	}
	var got localapi.RestoreRequest
	n := 0
	for _, c := range e.api.Calls() {
		if c.Method == "POST" && strings.HasSuffix(c.Path, "/restore") {
			n++
			if c.Path != "/v1/sets/"+mid+"/restore" {
				t.Errorf("restore went to %s, want set %s", c.Path, mid)
			}
			if err := json.Unmarshal([]byte(c.Body), &got); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d restore calls", n)
	}
	if got.From != partnerID || got.Snapshot != "abcdef12" || got.Target != "/restore/here" ||
		strings.Join(got.Include, "|") != "/a/b|/c d" {
		t.Errorf("restore request %+v", got)
	}
	// No include paths: the field is left out (the whole snapshot).
	b.Submit(b.Get("/sets/"+mid+"/restore"), "restore-form", url.Values{"target": {"/restore/two"}})
	for _, c := range e.api.Calls() {
		if c.Method == "POST" && strings.HasSuffix(c.Path, "/restore") {
			var r2 localapi.RestoreRequest
			json.Unmarshal([]byte(c.Body), &r2)
			if r2.From != "local" || r2.Snapshot != "latest" || r2.Include != nil {
				t.Errorf("default restore request %+v", r2)
			}
		}
	}
}
