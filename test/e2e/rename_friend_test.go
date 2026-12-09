package e2e

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestRenameFriend (contracts §33): after pairing, the owner of one server
// gives the friend another name on the friend page. The friend's id stays;
// the new name is the friend's name in lists, a set's destinations and the
// recovery sheet, and the old name still finds the friend; it survives a
// restart; and the friend changing its own display name does not rename it.
func TestRenameFriend(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startWebBox("alice", 2, false)
	b := w.startWebBox("bob", 3, false)
	br, _ := w.uiSetup(a)
	w.pair(a, b, 1<<30, 1<<30)
	id := a.partnerID("bob")
	friend := "/friends/" + id

	page := br.get(friend)
	if page.Status != 200 || page.formOf("rename-form").field("name") == nil {
		t.Fatalf("friend page: %d, no rename form\n%s", page.Status, page.notice())
	}
	done := page.submit("rename-form", url.Values{"name": {"Server B"}})
	if done.Status != http.StatusOK || !strings.Contains(done.URL, friend) || !strings.Contains(done.notice(), "Server B") {
		t.Fatalf("rename: %d %s %s", done.Status, done.URL, done.notice())
	}

	check := func(when string) {
		t.Helper()
		ps := a.status().Partners
		if len(ps) != 1 || ps[0].ID != id || ps[0].Name != "Server B" || ps[0].DisplayName != "bob" {
			t.Fatalf("%s: partners %+v", when, ps)
		}
		for _, ref := range []string{"Server B", "server b", "bob", id} {
			if p, err := a.api.Partner(ctx(t), ref); err != nil || p.ID != id {
				t.Errorf("%s: Partner(%q) = %q, %v", when, ref, p.ID, err)
			}
		}
	}
	check("after the rename")

	// Sets name their destinations by the new name.
	photos := "Photos"
	set, err := a.api.CreateSet(ctx(t), localapi.SetRequest{
		Label: &photos, Sources: &[]string{uiSetFolder(t, 5)}, Destinations: &[]string{"Server B"},
	})
	if err != nil || len(set.Destinations) != 1 || set.Destinations[0].Partner != "Server B" || set.Destinations[0].PartnerID != id {
		t.Fatalf("set: %+v, %v", set, err)
	}
	sheet, err := a.api.RecoverySheet(ctx(t))
	if err != nil || !slices.Equal(sheet.Partners, []string{"Server B"}) {
		t.Errorf("recovery sheet friends: %v, %v", sheet.Partners, err)
	}
	ev, err := a.api.Events(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, e := range ev.Events {
		seen = seen || (e.Kind == "friend" && e.PartnerID == id && strings.Contains(e.Message, "bob is now called Server B"))
	}
	if !seen {
		t.Errorf("no rename event: %+v", ev.Events)
	}

	// Bob changes its own name: nothing is renamed here.
	nm := "Bob's new name"
	if _, err := b.api.UpdateSettings(ctx(t), localapi.Settings{DisplayName: &nm}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // nothing tells alice; the name stays
	if p, err := a.api.Partner(ctx(t), id); err != nil || p.Name != "Server B" || p.DisplayName != "bob" {
		t.Errorf("after bob renamed itself: %+v, %v", p, err)
	}
	w.pair(a, w.startWebBox("carol", 4, false), 1<<20, 1<<20) // a second friend: names stay apart
	if _, err := a.api.RenamePartner(ctx(t), "carol", "Server B"); err == nil {
		t.Error("two friends got the same name")
	} else if ae := apiError(t, err); ae.Status != http.StatusConflict {
		t.Errorf("duplicate name: %v", err)
	}

	// A restart keeps the name.
	a.stop()
	a.start()
	if p, err := a.api.Partner(ctx(t), id); err != nil || p.Name != "Server B" {
		t.Errorf("after a restart: %+v, %v", p, err)
	}
}
