package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// Every set's destinations are chosen, never defaulted (contracts §26.2).

// lastCall returns the body of the last request method path, or "".
func lastCall(calls []call, method, path string) (string, bool) {
	body, found := "", false
	for _, c := range calls {
		if c.Method == method && c.Path == path {
			body, found = c.Body, true
		}
	}
	return body, found
}

// nothingTicked fails when a form would send all_friends or dest unchanged.
func nothingTicked(t *testing.T, fields url.Values, what string) {
	t.Helper()
	if fields.Has("all_friends") || fields.Has("dest") {
		t.Errorf("%s: ticked by default: all_friends=%q dest=%q", what, fields["all_friends"], fields["dest"])
	}
}

func TestSetNewNothingTicked(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/sets/new")
	f, ok := p.Forms()["set-form"]
	if !ok || !strings.Contains(p.Body, `name="dest"`) || !strings.Contains(p.Body, `value="`+partnerID+`"`) {
		t.Fatalf("/sets/new: %d, the friend is not offered", p.Status)
	}
	nothingTicked(t, f.Fields, "/sets/new")
	if n, _ := p.ByID("destinations-note"); !strings.Contains(n, "stays on this server only until you choose friends") {
		t.Errorf("note %q", n)
	}
	// Posting it unchanged makes a home-only set.
	e.api.Calls()
	p = b.Submit(p, "set-form", url.Values{"label": {"Docs"}, "sources": {"/srv/docs"}})
	body, ok := lastCall(e.api.Calls(), "POST", "/v1/sets")
	if !ok {
		t.Fatalf("no POST /v1/sets (%d)", p.Status)
	}
	var req struct {
		AllFriends   *bool     `json:"all_friends"`
		Destinations *[]string `json:"destinations"`
	}
	json.Unmarshal([]byte(body), &req)
	if req.AllFriends == nil || *req.AllFriends || req.Destinations == nil || len(*req.Destinations) != 0 {
		t.Errorf("create request %s", body)
	}
	// "Every friend" ticked explicitly is sent.
	e.api.Calls()
	b.Submit(b.Get("/sets/new"), "set-form", url.Values{"label": {"Docs"}, "sources": {"/srv/docs"}, "all_friends": {"1"}})
	body, _ = lastCall(e.api.Calls(), "POST", "/v1/sets")
	if !strings.Contains(body, `"all_friends":true`) || strings.Contains(body, `"destinations"`) {
		t.Errorf("every friend: %s", body)
	}
}

// TestSetFormBothTicked: "Every friend" and a friend together are a 400
// with the user's input, and nothing is created or changed.
func TestSetFormBothTicked(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	both := url.Values{"label": {"Docs"}, "sources": {"/srv/docs"}, "all_friends": {"1"}, "dest": {partnerID}}
	for _, tc := range []struct{ path, form, api string }{
		{"/sets/new", "set-form", "POST /v1/sets"},
		{"/sets/" + setID + "/edit", "set-form", "PUT /v1/sets/" + setID},
	} {
		p := b.Get(tc.path)
		e.api.Calls()
		p = b.Submit(p, tc.form, both)
		method, path, _ := strings.Cut(tc.api, " ")
		if _, called := lastCall(e.api.Calls(), method, path); called {
			t.Errorf("%s: %s was called", tc.path, tc.api)
		}
		msg, _ := p.ByID("form-error")
		if p.Status != http.StatusBadRequest || !strings.Contains(msg, "not both") {
			t.Errorf("%s: %d %q", tc.path, p.Status, msg)
		}
		if v := p.Forms()["set-form"].Fields; v.Get("label") != "Docs" || v.Get("dest") != partnerID || v.Get("all_friends") == "" {
			t.Errorf("%s: the input is not shown again: %v", tc.path, v)
		}
	}
}

// wizardEnv is a box in the wizard, at the folders step; with friends
// when the box was set up with the command line.
func wizardEnv(t *testing.T, friends bool) (*env, *webtest.Browser) {
	t.Helper()
	e := newEnv(t, envOpts{})
	e.admin.UpdateAdmin(func(a *AdminRecord) error { a.WizardDoneAt = time.Time{}; return nil })
	e.api.mu.Lock()
	e.api.status.Sets = []localapi.Set{}
	if !friends {
		e.api.status.Partners = []localapi.Partner{}
	}
	e.api.mu.Unlock()
	b := e.browser()
	e.login(b)
	return e, b
}

func TestWizardFoldersNothingTicked(t *testing.T) {
	// No friend yet: only "every friend", not ticked, and the note.
	e, b := wizardEnv(t, false)
	p := b.Get("/welcome/folders")
	f := p.Forms()["folders-form"]
	nothingTicked(t, f.Fields, "W2")
	if strings.Contains(p.Body, `name="dest"`) {
		t.Error("W2 lists friends on a server without friends")
	}
	if n, _ := p.ByID("destinations-note"); !strings.Contains(n, "stays on this server only") || !strings.Contains(n, "every friend you add") {
		t.Errorf("note %q", n)
	}
	e.api.Calls()
	b.Submit(p, "folders-form", url.Values{"label": {"Home"}, "sources": {"/home/me"}})
	body, ok := lastCall(e.api.Calls(), "POST", "/v1/sets")
	if !ok || !strings.Contains(body, `"all_friends":false`) || !strings.Contains(body, `"destinations":[]`) {
		t.Errorf("W2 with nothing ticked: %s", body)
	}

	// A box that has friends lists them, none ticked; a friend ticked is
	// its destination; both is a 400 without a set.
	e, b = wizardEnv(t, true)
	p = b.Get("/welcome/folders")
	f = p.Forms()["folders-form"]
	nothingTicked(t, f.Fields, "W2 with friends")
	if !strings.Contains(p.Body, `id="dest-`+partnerID+`"`) {
		t.Fatal("W2 does not list the friend")
	}
	e.api.Calls()
	p2 := b.Submit(p, "folders-form", url.Values{"label": {"Home"}, "sources": {"/home/me"}, "all_friends": {"1"}, "dest": {partnerID}})
	if _, called := lastCall(e.api.Calls(), "POST", "/v1/sets"); called || p2.Status != http.StatusBadRequest {
		t.Errorf("W2 both ticked: %d", p2.Status)
	}
	if v := p2.Forms()["folders-form"].Fields; v.Get("dest") != partnerID || v.Get("sources") != "/home/me" {
		t.Errorf("W2 both ticked: input not shown again: %v", v)
	}
	b.Submit(p, "folders-form", url.Values{"label": {"Home"}, "sources": {"/home/me"}, "dest": {partnerID}})
	body, _ = lastCall(e.api.Calls(), "POST", "/v1/sets")
	if !strings.Contains(body, `"all_friends":false`) || !strings.Contains(body, `"destinations":["`+partnerID+`"]`) {
		t.Errorf("W2 with a friend ticked: %s", body)
	}
}

// TestWizardSkipErrorNothingTicked: the skip path's error page has
// nothing ticked either.
func TestWizardSkipErrorNothingTicked(t *testing.T) {
	e, b := wizardEnv(t, false)
	e.api.mu.Lock()
	e.api.status.Recovery.Initialized = false
	e.api.errs["POST /v1/recovery/init"] = localapi.ErrorBody{Error: "conflict", Message: "no"}
	e.api.errStatus["POST /v1/recovery/init"] = http.StatusConflict
	e.api.mu.Unlock()
	p := b.Submit(b.Get("/welcome/folders"), "folders-skip-form", nil)
	if p.Status != http.StatusConflict {
		t.Fatalf("skip with a failing init: %d", p.Status)
	}
	nothingTicked(t, p.Forms()["folders-form"].Fields, "the skip path's error page")
}

// TestWizardFriendHomeOnlyNote: W4 names the box's home-only set.
func TestWizardFriendHomeOnlyNote(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	if n, ok := b.Get("/welcome/friend").ByID("home-only-note"); ok {
		t.Errorf("W4 with the fixture's every-friend set: %q", n)
	}
	e.api.editSet(func(s *localapi.Set) { s.AllFriends = false; s.Destinations = []localapi.SetDestination{} })
	n, _ := b.Get("/welcome/friend").ByID("home-only-note")
	if !strings.Contains(n, `Your backup "`+xssLabel+`" is kept on this server only`) || !strings.Contains(n, "Backup sets, "+xssLabel+", Edit") {
		t.Errorf("W4: %q", n)
	}
	e.api.mu.Lock()
	two := e.api.status.Sets[0]
	two.ID, two.Label = oldSetID, "Second"
	dev := two
	dev.ID, dev.Label, dev.Source = oldSetID2, "Client", "device"
	e.api.status.Sets = append(e.api.status.Sets, two, dev)
	e.api.mu.Unlock()
	n, _ = b.Get("/welcome/friend").ByID("home-only-note")
	if !strings.Contains(n, `"`+xssLabel+`" and 1 more are kept on this server only`) {
		t.Errorf("W4 with two server sets and a client set: %q", n)
	}
}

// TestHomeOnlySets: Home lists the home-only sets, the box's and the
// devices', while the box has an active friend.
func TestHomeOnlySets(t *testing.T) {
	e := newEnv(t, envOpts{})
	e.api.mu.Lock()
	e.api.status.Partners[0].Status = localapi.StatusActive
	home := e.api.status.Sets[0]
	home.ID, home.Label, home.AllFriends, home.Destinations = oldSetID, "Docs", false, []localapi.SetDestination{}
	dev := home
	dev.ID, dev.Label, dev.Source = oldSetID2, "Client", "device"
	e.api.status.Sets = append(e.api.status.Sets, home, dev)
	e.api.mu.Unlock()
	b := e.browser()
	e.login(b)
	p := b.Get("/")
	n, ok := p.ByID("home-only-sets")
	if !ok || !strings.Contains(n, "Kept on this server only: Docs, Client") || strings.Contains(n, xssLabel) {
		t.Fatalf("Home: %q", n)
	}
	if !strings.Contains(p.Body, `href="/sets/`+oldSetID+`/edit"`) || !strings.Contains(p.Body, `href="/sets/`+oldSetID2+`/edit"`) {
		t.Error("the labels do not link to the sets' edit pages")
	}
	// Not a warning: the Home page counts no new warning for it.
	if strings.Contains(n, "Warning") {
		t.Errorf("worded as a warning: %q", n)
	}
	// Without an active friend, nothing is said.
	e.api.mu.Lock()
	e.api.status.Partners[0].Status = localapi.StatusUnpaired
	e.api.mu.Unlock()
	if n, ok := b.Get("/").ByID("home-only-sets"); ok {
		t.Errorf("Home without an active friend: %q", n)
	}
}

// One friend is pre-selected (owner decision 2026-12-09): the new-set
// form, the add-client form and the wizard's folders step show the only
// friend's box ticked; two friends, or a friend that is not active,
// leave nothing ticked; editing a set shows its real destinations.
func TestSoleFriendPreselected(t *testing.T) {
	ticked := func(p *webtest.Page, form string) bool {
		return p.Forms()[form].Fields.Get("dest") == partnerID
	}
	set := func(e *env, f func(ps []localapi.Partner) []localapi.Partner) {
		e.api.mu.Lock()
		e.api.status.Partners = f(e.api.status.Partners)
		e.api.mu.Unlock()
	}
	one := func(ps []localapi.Partner) []localapi.Partner {
		ps[0].Status = localapi.StatusActive
		return ps[:1]
	}
	for _, tc := range []struct {
		name string
		mod  func(ps []localapi.Partner) []localapi.Partner
		want bool
	}{
		{"one active friend", one, true},
		{"two friends", func(ps []localapi.Partner) []localapi.Partner {
			ps = one(ps)
			other := ps[0]
			other.ID, other.Name = "aaaa0000aaaa0000aaaa0000aaaa0000", "Other"
			return append(ps, other)
		}, false},
		{"one friend ending", func(ps []localapi.Partner) []localapi.Partner {
			ps[0].Status = localapi.StatusUnpaired
			return ps[:1]
		}, false},
		{"one friend blocked", func(ps []localapi.Partner) []localapi.Partner {
			ps = one(ps)
			ps[0].BlockedAt = time.Now()
			return ps
		}, false},
	} {
		e := newEnv(t, envOpts{})
		set(e, tc.mod)
		b := e.browser()
		e.login(b)
		if got := ticked(b.Get("/sets/new"), "set-form"); got != tc.want {
			t.Errorf("%s: new set ticked %v, want %v", tc.name, got, tc.want)
		}
		if got := ticked(b.Get("/clients/new"), "device-new-form"); got != tc.want {
			t.Errorf("%s: add client ticked %v, want %v", tc.name, got, tc.want)
		}
	}

	// The wizard's folders step.
	e, b := wizardEnv(t, true)
	set(e, one)
	p := b.Get("/welcome/folders")
	if !ticked(p, "folders-form") {
		t.Error("wizard: the only friend is not ticked")
	}
	if p.Forms()["folders-form"].Fields.Has("all_friends") {
		t.Error("wizard: every friend is ticked")
	}

	// Editing a set that goes to nobody shows nobody ticked.
	e = newEnv(t, envOpts{})
	set(e, one)
	e.api.mu.Lock()
	e.api.status.Sets[0].AllFriends = false
	e.api.status.Sets[0].Destinations = []localapi.SetDestination{}
	e.api.mu.Unlock()
	b = e.browser()
	e.login(b)
	if ticked(b.Get("/sets/"+setID+"/edit"), "set-form") {
		t.Error("edit: a friend is ticked on a home-only set")
	}
}
