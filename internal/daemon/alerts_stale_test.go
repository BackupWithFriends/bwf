package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// unpairedEdges returns the "unpaired" edges among an evaluation's.
func unpairedEdges(es []recordedEdge) []string {
	var out []string
	for _, e := range es {
		if e.edge.Key.Condition == alert.Unpaired {
			out = append(out, e.edge.State)
		}
	}
	return out
}

// unpairedActive reports whether the pairing's "unpaired" alert is active
// in the stored state.
func unpairedActive(d *Daemon, id string) bool {
	p, ok := d.store.Get().Pairing(id)
	return ok && slices.ContainsFunc(p.Health.ActiveAlerts, func(a state.ActiveAlert) bool { return a.Condition == alert.Unpaired })
}

// TestAlertRoundStaleSnapshot: an evaluation observes from a snapshot and
// applies in a later state write. An unpair (or a resume) written in
// between applies its own "unpaired" edge; the evaluation must not undo
// it from its stale observations (before: the unpaired alert was cleared
// and started again by the next round, so a receiver saw
// started,cleared,started,cleared — e2e TestUnpairGraceReachable under
// load). The pairing is evaluated again next round.
func TestAlertRoundStaleSnapshot(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	b := w.newBox("Bob", nil)
	pairBoxes(t, a, b)
	ctx := context.Background()
	bob := a.onlyPartner()
	// As if it had connected: a pairing that never connected is removed
	// at once by an unpair (contracts §22.3.8).
	if err := a.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(bob.ID)
		p.FirstConnectedAt = a.d.now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Observed while the pairing is active; the unpair lands before the
	// evaluation is stored.
	stale := a.d.observeAlerts()
	if _, err := a.api.Unpair(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	if !unpairedActive(a.d, bob.ID) {
		t.Fatal("the unpair did not start the unpaired alert")
	}
	if es := unpairedEdges(a.d.applyAlertRound(stale)); len(es) != 0 {
		t.Errorf("a stale evaluation after the unpair recorded unpaired edges %v, want none", es)
	}
	if !unpairedActive(a.d, bob.ID) {
		t.Error("a stale evaluation cleared the unpaired alert the unpair had started")
	}
	// A fresh evaluation leaves it on, with no edge.
	if es := unpairedEdges(a.d.applyAlertRound(a.d.observeAlerts())); len(es) != 0 {
		t.Errorf("a fresh evaluation recorded unpaired edges %v, want none", es)
	}

	// The mirror case: observed while unpaired; a resume lands before the
	// evaluation is stored.
	stale = a.d.observeAlerts()
	if _, err := a.d.resume(bob.ID, true); err != nil {
		t.Fatal(err)
	}
	if unpairedActive(a.d, bob.ID) {
		t.Fatal("the resume did not clear the unpaired alert")
	}
	if es := unpairedEdges(a.d.applyAlertRound(stale)); len(es) != 0 {
		t.Errorf("a stale evaluation after the resume recorded unpaired edges %v, want none", es)
	}
	if unpairedActive(a.d, bob.ID) {
		t.Error("a stale evaluation started the unpaired alert again on an active pairing")
	}

	// An unchanged pairing is still evaluated: a condition set by hand
	// with nothing written in between is cleared by the next round.
	if err := a.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(bob.ID)
		p.Health.ActiveAlerts = append(p.Health.ActiveAlerts,
			state.ActiveAlert{Condition: alert.Unpaired, Since: a.d.now().UTC(), Message: "by hand"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// (The daemon's own loop may run that round first.)
	es := unpairedEdges(a.d.applyAlertRound(a.d.observeAlerts()))
	if unpairedActive(a.d, bob.ID) || (len(es) > 0 && !slices.Equal(es, []string{alert.Cleared})) {
		t.Errorf("an unchanged active pairing's stray unpaired alert: still active %v, edges %v; want it cleared",
			unpairedActive(a.d, bob.ID), es)
	}
}

// TestAlertRoundStaleSnapshotSet: the same for a set's own alerts. A
// write that clears a set's alert itself between an evaluation's
// snapshot and its write (as a device's revoke does, clearDeviceAlert)
// is not undone by the stale observations (before: the alert started
// again, and the next round cleared it once more).
func TestAlertRoundStaleSnapshotSet(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	ctx := context.Background()
	set, err := box.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("docs"), Sources: &[]string{sourceDir(t, "x")}, Paused: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	corruptActive := func() bool {
		b, ok := box.d.store.Get().BackupSet(set.ID)
		return ok && slices.ContainsFunc(b.Run.ActiveAlerts, func(a state.ActiveAlert) bool { return a.Condition == alert.LocalCorrupt })
	}
	corruptEdges := func(es []recordedEdge) []string {
		var out []string
		for _, e := range es {
			if e.edge.Key.Condition == alert.LocalCorrupt {
				out = append(out, e.edge.State)
			}
		}
		return out
	}
	if err := box.d.store.Update(func(s *state.State) error {
		b, _ := s.BackupSet(set.ID)
		b.Run.LocalCorrupt = 3
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	box.d.applyAlertRound(box.d.observeAlerts())
	if !corruptActive() {
		t.Fatal("local_corrupt did not start")
	}

	// Observed while on; another write repairs and clears it itself.
	stale := box.d.observeAlerts()
	if err := box.d.store.Update(func(s *state.State) error {
		b, _ := s.BackupSet(set.ID)
		b.Run.LocalCorrupt = 0
		_, err := applySetAlerts(s, b, []alert.Observation{{Key: alert.Key{Condition: alert.LocalCorrupt, Repository: set.ID}, Reading: alert.Off}}, box.d.now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if es := corruptEdges(box.d.applyAlertRound(stale)); len(es) != 0 {
		t.Errorf("a stale evaluation recorded local_corrupt edges %v, want none", es)
	}
	if corruptActive() {
		t.Error("a stale evaluation started local_corrupt again after it was cleared")
	}
}
