package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// Undelivered removal records (review of the owner follow-ups, contracts §23.2.5).

// TestUndeliveredRemovalKept: a removal record the friend has not been
// told about is not dropped with age (the friend may be offline for
// longer than RemovalKeepDays); a delivered one is. The storer's warning
// says when the friend cannot be told: while blocked (contracts §23.2.5).
func TestUndeliveredRemovalKept(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, nil)
	now := d.now()
	if err := d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(aliceID)
		p.AddRemoval(state.Removal{At: now, Kind: state.RemovalHeld, Files: 5, Bytes: 5000, Overrode: []string{state.OverrodeOwnerFreeze, state.OverrodeHold}})
		p.AddRemoval(state.Removal{At: now, Kind: state.RemovalHeld, Files: 1, Bytes: 1000, NotifiedAt: now})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.expireRemovals(now.Add(time.Duration(state.RemovalKeepDays) * d.timing.HoldDay))
	p, _ := d.store.Get().Pairing(aliceID)
	if len(p.Removals) != 1 || p.Removals[0].ID != 1 || !p.UndeliveredRemoval() {
		t.Fatalf("records after %d hold days: %+v", state.RemovalKeepDays, p.Removals)
	}
	warning := func() string {
		q, _ := d.store.Get().Pairing(aliceID)
		var info localapi.Partner
		d.removalInfo(*q, &info, d.now())
		for _, w := range info.Warnings {
			if w.Code == localapi.WarnRemovalNotTold {
				return w.Message
			}
		}
		return ""
	}
	if w := warning(); !strings.Contains(w, "keeps trying") {
		t.Errorf("active pairing: %q", w)
	}
	if err := d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(aliceID)
		p.BlockedAt = now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := warning(); !strings.Contains(w, "blocked") || strings.Contains(w, "keeps trying") {
		t.Errorf("blocked pairing: %q", w)
	}
}
