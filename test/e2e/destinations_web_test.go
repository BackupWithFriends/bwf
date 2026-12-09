package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestDestinationsChosenWeb (contracts §26.2): the wizard with nothing
// ticked makes a home-only set; W4 says so; after pairing the set is
// still home only and Home lists it; ticking "every friend" on the set's
// page sends it to the friend.
func TestDestinationsChosenWeb(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startWebBox("alice", 2, true)
	b := w.startWebBox("bob", 3, true)
	br, _ := w.uiSetup(a)

	// The name is the box's, so that w.pair finds the partner by it.
	p := w.uiWizardName(br, br.get("/"), "alice")
	f := p.formOf("folders-form")
	if fl := f.field("all_friends"); fl == nil || fl.checked {
		t.Fatalf("W2: all_friends is ticked or missing: %+v", fl)
	}
	if n, ok := p.textOf("destinations-note"); !ok || !strings.Contains(n, "stays on this server only") {
		t.Errorf("W2 note %q", n)
	}
	p = p.submit("folders-form", url.Values{"label": {"Photos"}, "sources": {uiSetFolder(t, 71)}})
	_, p = w.uiWizardSheet(p)
	if !strings.HasSuffix(p.URL, "/welcome/friend") {
		t.Fatalf("after the sheet: %s", p.URL)
	}
	if n, ok := p.textOf("home-only-note"); !ok || !strings.Contains(n, `Your backup "Photos" is kept on this server only`) {
		t.Errorf("W4 note %q", n)
	}
	st := a.status()
	if len(st.Sets) != 1 || st.Sets[0].AllFriends || len(st.Sets[0].Destinations) != 0 {
		t.Fatalf("the wizard's set is not home only: %+v", st.Sets)
	}
	setID := st.Sets[0].ID
	p.submit("finish-form", nil)

	// Pairing does not change it; Home says so.
	w.pair(a, b, 1<<30, 1<<30)
	if s := a.status().Sets[0]; s.AllFriends || len(s.Destinations) != 0 {
		t.Errorf("after pairing the set has destinations: %+v", s)
	}
	home := br.get("/")
	if n, ok := home.textOf("home-only-sets"); home.Status != 200 || !ok || !strings.Contains(n, "Kept on this server only: Photos") {
		t.Errorf("Home: %s (%d) %q", home.URL, home.Status, n)
	}

	// Every friend, ticked on the set's page: the set goes to bob.
	edit := br.get("/sets/" + setID + "/edit")
	if fl := edit.formOf("set-form").field("all_friends"); fl == nil || fl.checked {
		t.Fatalf("edit form: all_friends %+v", fl)
	}
	if done := edit.submit("set-form", url.Values{"all_friends": {"1"}}); done.Status != http.StatusOK {
		t.Fatalf("edit: %d %s", done.Status, done.notice())
	}
	waitFor(t, 30*time.Second, "the set to reach bob", func() string {
		s := a.status().Sets[0]
		if !s.AllFriends || len(s.Destinations) != 1 {
			return fmt.Sprintf("all_friends %v, %d destinations", s.AllFriends, len(s.Destinations))
		}
		return ""
	})
	// The set's page shows its copy on bob (as webui_donewhen reads it).
	bob := a.status().Partners[0].ID
	br.until(br.get("/sets/"+setID), 60*time.Second, "the set's copy on bob", func(p *wpage) bool {
		return len(p.all("data-mirror-partner", bob)) == 1
	})
	if _, ok := br.get("/").textOf("home-only-sets"); ok {
		t.Error("Home still lists the set as kept on this server only")
	}
}
