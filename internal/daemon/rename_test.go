package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// errOf is the error of a call that also returns a value.
func errOf(_ localapi.Partner, err error) error { return err }

// TestRenamePartner: renaming a friend changes its name everywhere the
// owner sees it and keeps its id (contracts §33).
func TestRenamePartner(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	b := w.newBox("Bob", nil)
	c := w.newBox("Carol", nil)
	pairBoxes(t, a, b)
	pairBoxes(t, a, c)
	ctx := context.Background()
	var bob, carol string
	for _, p := range a.status().Partners {
		switch p.DisplayName {
		case "Bob":
			bob = p.ID
		case "Carol":
			carol = p.ID
		}
	}
	if bob == "" || carol == "" {
		t.Fatalf("friends: %+v", a.status().Partners)
	}

	// By the old name; the id stays.
	p, err := a.api.RenamePartner(ctx, "bob", "  Robert  ")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != bob || p.Name != "Robert" || p.DisplayName != "Bob" {
		t.Fatalf("after rename: id %s name %q display %q", p.ID, p.Name, p.DisplayName)
	}
	for _, ref := range []string{"Robert", "robert", "Bob", bob} {
		if got, err := a.api.Partner(ctx, ref); err != nil || got.ID != bob {
			t.Errorf("Partner(%q) = %q, %v", ref, got.ID, err)
		}
	}
	// A friend's destinations and the recovery sheet use the new name.
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{
		Label: ptr("Photos"), Sources: &[]string{t.TempDir()}, Destinations: &[]string{"Robert"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Destinations) != 1 || set.Destinations[0].Partner != "Robert" || set.Destinations[0].PartnerID != bob {
		t.Errorf("destinations: %+v", set.Destinations)
	}
	hl, err := a.api.Hold(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, hp := range hl.Partners {
		if hp.PartnerID == bob && hp.Partner != "Robert" {
			t.Errorf("hold list names the friend %q", hp.Partner)
		}
	}
	// A hold change speaks of the friend by the new name.
	if _, err := a.api.SetHold(ctx, "Robert", localapi.HoldValue{UntilApproved: true}); err != nil {
		t.Fatal(err)
	}
	ev, err := a.api.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range ev.Events {
		found = found || (e.Kind == evFriend && e.PartnerID == bob && strings.Contains(e.Message, "Bob is now called Robert"))
	}
	if !found {
		t.Errorf("no rename event: %+v", ev.Events)
	}
	for _, e := range ev.Events {
		if e.Kind == "hold" && e.PartnerID == bob && !strings.Contains(e.Message, "Robert") {
			t.Errorf("hold event with the old name: %q", e.Message)
		}
	}

	// Refused: another friend's name or alias (any case), an empty or
	// control-character name, something that reads as an id.
	for name, code := range map[string]int{"bob": 409, "ROBERT": 409, "": 400, "a\nb": 400, "ab12cd": 400, strings.Repeat("x", 65): 400} {
		_, err := a.api.RenamePartner(ctx, carol, name)
		if st, _ := apiCode(err); st != code {
			t.Errorf("rename to %q: status %d (%v), want %d", name, st, err, code)
		}
	}
	if st, _ := apiCode(errOf(a.api.RenamePartner(ctx, "nobody", "X"))); st != 404 {
		t.Errorf("unknown friend: %d", st)
	}
	// The same name again changes nothing; the original display name goes
	// back without an alias.
	if p, err = a.api.RenamePartner(ctx, bob, "Robert"); err != nil || p.Name != "Robert" {
		t.Fatalf("same name: %+v %v", p, err)
	}
	if p, err = a.api.RenamePartner(ctx, bob, "Bob"); err != nil || p.Name != "Bob" {
		t.Fatalf("back to the display name: %+v %v", p, err)
	}
	if q, _ := a.d.store.Get().Pairing(bob); q.Alias != "" {
		t.Errorf("alias %q left", q.Alias)
	}
	// Unknown keys in the body are refused.
	if code, _ := a.rawCall("PUT", "/v1/partners/"+bob+"/name", `{"name":"Z","extra":1}`); code != 400 {
		t.Errorf("unknown key: %d", code)
	}
}

// TestRenameEndedPairing: only an active pairing can be renamed.
func TestRenameEndedPairing(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	b := w.newBox("Bob", nil)
	pairBoxes(t, a, b)
	err := a.d.store.Update(func(s *state.State) error {
		s.Pairings[0].Status = state.StatusUnpaired
		s.Pairings[0].Unpair = &state.Unpair{By: state.UnpairByMe, Reason: state.ReasonUnpaired, GraceDays: state.MinGraceDays, At: time.Now().UTC()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	id := a.status().Partners[0].ID
	if st, _ := apiCode(errOf(a.api.RenamePartner(context.Background(), id, "Robert"))); st != 409 {
		t.Errorf("ended pairing: %d", st)
	}
}

func TestRenameInAlerts(t *testing.T) {
	s := &state.State{
		Pairings: []state.Pairing{{ID: "p1", Health: state.Health{ActiveAlerts: []state.ActiveAlert{
			{Condition: "unreachable", Message: "B has not answered; Backup B is late."},
		}}}},
		AlertOutbox: []state.AlertNotice{
			{PartnerID: "p1", Partner: "B", Message: "B is back."},
			{PartnerID: "p2", Partner: "B", Message: "B is back."},
		},
	}
	renameInAlerts(s, "p1", "B", "Bob")
	if got := s.Pairings[0].Health.ActiveAlerts[0].Message; got != "Bob has not answered; Backup Bob is late." {
		t.Errorf("active: %q", got)
	}
	if n := s.AlertOutbox[0]; n.Partner != "Bob" || n.Message != "Bob is back." {
		t.Errorf("outbox: %+v", n)
	}
	if n := s.AlertOutbox[1]; n.Partner != "B" || n.Message != "B is back." {
		t.Errorf("another friend's notice changed: %+v", n)
	}
	if got := replaceName("Boxes and Box, Box's", "Box", "X"); got != "Boxes and X, X's" {
		t.Errorf("whole words: %q", got)
	}
}
