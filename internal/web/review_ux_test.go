package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
)

// setFake replaces the fake's first set by fn's result.
func (f *fakeAPI) editSet(fn func(*localapi.Set)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.status.Sets[0])
}

// The wizard's folders step starts the first backup (a POST, so no GET
// changes anything); a set never backed up is never shown with a check
// mark, and Home says when no copy is off-site yet.
func TestFirstBackupAndNeverBackedUp(t *testing.T) {
	e := newEnv(t, envOpts{noAdmin: true, empty: true})
	b := e.browser()
	p := b.Submit(b.Get("/setup"), "setup-form", url.Values{"token": {e.setupToken()}, "password": {testPassword}, "password2": {testPassword}})
	p = b.Submit(p, "name-form", url.Values{"display_name": {"Kitchen"}})
	e.api.Calls()
	b.Submit(p, "folders-form", url.Values{"sources": {"/home/me"}, "label": {"Home"}})
	if !apiCalled(e, "POST", "/v1/sets/"+setID+"/run") {
		t.Error("the folders step did not start the first backup")
	}

	e2 := newEnv(t, envOpts{})
	e2.api.editSet(func(s *localapi.Set) {
		s.Run.LastSuccessAt = time.Time{}
		s.Run.State = localapi.RunIdle
		for i := range s.Destinations {
			s.Destinations[i].Mirror = localapi.MirrorState{State: localapi.MirrorWaiting}
		}
	})
	b2 := e2.browser()
	e2.login(b2)
	for _, path := range []string{"/", "/sets", "/sets/" + setID} {
		txt := b2.Get(path).Body
		if strings.Contains(txt, "✓ Idle") || !strings.Contains(txt, "Not backed up yet") {
			t.Errorf("%s: a set never backed up is not shown as such", path)
		}
	}
	if txt := b2.Get("/").Body; !strings.Contains(txt, "no copy of this set is on a friend") {
		t.Error("Home does not say that no copy is off-site yet")
	}
	// While a backup runs, no "Back up now" (it would only answer 409).
	e2.api.editSet(func(s *localapi.Set) { s.Run.State = localapi.RunRunning })
	if p := b2.Get("/sets/" + setID); p.Forms()["run-form"].Fields != nil || !strings.Contains(p.Body, "first backup") {
		t.Error("the set page offers Back up now while running, or does not say it is the first backup")
	}
}
