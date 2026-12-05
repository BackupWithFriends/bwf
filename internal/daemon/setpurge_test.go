package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
)

// TestPurgeRecordDone: a purge record is dropped only when a report asked
// for after the purge was recorded no longer lists the set (contracts
// §21.6.2). A report from before the request (the set may have reached
// the friend after it) keeps the record; a listed set always keeps it.
func TestPurgeRecordDone(t *testing.T) {
	req := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		listed bool
		asked  time.Time
		want   bool
	}{
		{"stale report without the set", false, req.Add(-time.Second), false},
		{"report asked at the same instant", false, req, false},
		{"newer report without the set", false, req.Add(time.Second), true},
		{"newer report listing the set", true, req.Add(time.Second), false},
		{"stale report listing the set", true, req.Add(-time.Second), false},
		{"no report time", false, time.Time{}, false},
	} {
		if got := purgeRecordDone(c.listed, c.asked, req); got != c.want {
			t.Errorf("%s: purgeRecordDone = %v, want %v", c.name, got, c.want)
		}
	}
}

// randomSetID is a fresh 32-hex set id.
func randomSetID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestAddPurgesCap: at most state.MaxSetPurgesPerPairing purge records per
// friend (contracts §21.6.1, §21.13); the one past the cap is a 409, an
// existing record is kept (no duplicate, not counted again), another
// friend is not affected.
func TestAddPurgesCap(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	s := &state.State{}
	var first string
	for i := 0; i < state.MaxSetPurgesPerPairing; i++ {
		id := randomSetID(t)
		if i == 0 {
			first = id
		}
		if err := addPurges(s, id, []string{"p1"}, now); err != nil {
			t.Fatalf("purge %d: %v", i+1, err)
		}
	}
	// Recording an existing purge again at the cap: kept, no error.
	if err := addPurges(s, first, []string{"p1"}, now.Add(time.Hour)); err != nil {
		t.Fatalf("an existing record at the cap: %v", err)
	}
	if sp, _ := s.SetPurge(first, "p1"); !sp.RequestedAt.Equal(now) {
		t.Errorf("the existing record changed: %+v", sp)
	}
	if len(s.SetPurges) != state.MaxSetPurgesPerPairing {
		t.Fatalf("%d records, want %d", len(s.SetPurges), state.MaxSetPurgesPerPairing)
	}
	err := addPurges(s, randomSetID(t), []string{"p1"}, now)
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != http.StatusConflict {
		t.Fatalf("the 17th purge for one friend: %v, want 409", err)
	}
	// Another friend still takes purges.
	if err := addPurges(s, first, []string{"p2"}, now); err != nil {
		t.Fatalf("another friend: %v", err)
	}
	if _, ok := s.SetPurge(first, "p2"); !ok {
		t.Error("the record for the other friend is missing")
	}
}

// TestSetPurgeCapThroughAPI: the cap through the local API (contracts
// §21.10): POST /v1/set-purges past 16 records for one friend is a 409
// and records nothing (not even for the friends before it in the list);
// DELETE /v1/sets/{id}?purge_friends=true at the cap is a 409 and keeps
// the set's definition; after a cancel, a purge is accepted again. Bob is
// stopped first, so that no newer report of his can end a record (§21.6.2)
// during the test.
func TestSetPurgeCapThroughAPI(t *testing.T) {
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	c := w.newBox("Carol", fastConfig)
	a.setBind("127.77.1.11")
	b.setBind("127.77.1.12")
	c.setBind("127.77.1.13")
	ctx := context.Background()
	for _, friend := range []*testBox{b, c} {
		inv, err := a.api.CreateInvite(ctx, 1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := friend.api.Accept(ctx, inv.Invite, 1_000_000); err != nil {
			t.Fatal(err)
		}
		friend.waitConnected(30 * time.Second)
	}
	if _, err := a.api.RecoveryInit(ctx); err != nil {
		t.Fatal(err)
	}
	b.stop()
	c.stop()

	var first string
	for i := 0; i < state.MaxSetPurgesPerPairing; i++ {
		id := randomSetID(t)
		if i == 0 {
			first = id
		}
		if _, err := a.api.PurgeSet(ctx, id, []string{"Bob"}); err != nil {
			t.Fatalf("purge %d: %v", i+1, err)
		}
	}
	count := func() (bob, carol int) {
		l, err := a.api.SetPurges(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range l.Purges {
			switch p.Partner {
			case "Bob":
				bob++
			case "Carol":
				carol++
			}
		}
		return
	}
	if n, _ := count(); n != state.MaxSetPurgesPerPairing {
		t.Fatalf("%d purges for Bob, want %d", n, state.MaxSetPurgesPerPairing)
	}
	// Carol first in the list, Bob full: nothing is recorded.
	if _, err := a.api.PurgeSet(ctx, randomSetID(t), []string{"Carol", "Bob"}); apiStatus(err) != http.StatusConflict {
		t.Fatalf("a purge past the cap: %v, want 409", err)
	}
	if bob, carol := count(); bob != state.MaxSetPurgesPerPairing || carol != 0 {
		t.Fatalf("after the 409: Bob %d, Carol %d", bob, carol)
	}
	// The same set again is not a new record.
	if _, err := a.api.PurgeSet(ctx, first, []string{"Bob"}); err != nil {
		t.Fatalf("an existing purge again: %v", err)
	}

	// Deleting a set that goes to Bob with --purge-friends at the cap.
	src := t.TempDir()
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Photos"), Sources: &[]string{src}, Destinations: &[]string{"Bob"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.DeleteSetPurgingFriends(ctx, set.ID); apiStatus(err) != http.StatusConflict {
		t.Fatalf("delete --purge-friends at the cap: %v, want 409", err)
	}
	if _, err := a.api.Set(ctx, set.ID); err != nil {
		t.Fatalf("the set's definition is gone after the 409: %v", err)
	}

	// A cancel frees one place.
	if _, err := a.api.CancelSetPurge(ctx, first, "Bob"); err != nil {
		t.Fatal(err)
	}
	res, err := a.api.DeleteSetPurgingFriends(ctx, set.ID)
	if err != nil {
		t.Fatalf("delete --purge-friends after a cancel: %v", err)
	}
	if len(res.Purges) != 1 || res.Purges[0].Partner != "Bob" {
		t.Errorf("purges %+v", res.Purges)
	}
	if _, err := a.api.Set(ctx, set.ID); apiStatus(err) != http.StatusNotFound {
		t.Errorf("the set's definition after the delete: %v", err)
	}
}
