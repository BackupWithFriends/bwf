package daemon

import (
	"testing"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/state"
)

// A confirmed replace and the removal notices of the new box (review of the owner follow-ups, contracts §22.5.5, §23.2.5).

// TestReplaceForgetsPartnerRemoval: a confirmed replace drops what the
// lost box said about removals and its set limit (contracts §22.5.5).
// The new box numbers its removals from 1, so its first notice must be
// learned and raise a notice, whatever id the old box reached (also the
// largest one, which a compromised old box could send to mute every
// later notice).
func TestReplaceForgetsPartnerRemoval(t *testing.T) {
	t.Parallel()
	for _, oldID := range []int64{2, control.MaxRemovalID} {
		d := bareFriend(t, func(s *state.State, p *state.Pairing) {
			s.Settings.Alerts.WebhookURL = state.SecretString("http://127.0.0.1:9/hook")
			p.PartnerMaxSets = 200
		})
		now := d.now().UTC()
		old := control.RemovalNotice{ID: oldID, At: now, Kind: state.RemovalHeld, Files: 1, Bytes: 1, Overrode: []string{}}
		if err := d.receiveRemoval(aliceID, old); err != nil {
			t.Fatal(err)
		}
		if q, _ := d.store.Get().Pairing(aliceID); q.PartnerRemoval == nil || q.PartnerRemoval.ID != oldID {
			t.Fatalf("setup: the old server's notice was not learned: %+v", q.PartnerRemoval)
		}
		// Fill the rate bound with the old box's ids: the new box's
		// notices start again.
		for range MaxRemovalNoticesPerDay {
			d.takeRemovalSlot(aliceID, now)
		}
		if err := d.store.Update(func(s *state.State) error {
			p, _ := s.Pairing(aliceID)
			_, err := swapPairing(s, p, d.now(), "replaced")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		d.forgetRemovalSlots(aliceID)
		q, _ := d.store.Get().Pairing(aliceID)
		if q.PartnerRemoval != nil || q.PartnerMaxSets != 0 {
			t.Fatalf("old id %d: kept after the replace: partner_removal %+v, partner_max_sets %d", oldID, q.PartnerRemoval, q.PartnerMaxSets)
		}
		before := noticesOfDaemon(d)
		first := control.RemovalNotice{ID: 1, At: d.now(), Kind: state.RemovalArea, Files: 10, Bytes: 1 << 30, Overrode: []string{state.OverrodeGrace}, PairingEnded: true}
		if err := d.receiveRemoval(aliceID, first); err != nil {
			t.Fatalf("old id %d: the new server's first notice: %v", oldID, err)
		}
		q, _ = d.store.Get().Pairing(aliceID)
		if noticesOfDaemon(d) != before+1 || q.PartnerRemoval == nil || q.PartnerRemoval.ID != 1 || q.PartnerRemoval.Kind != state.RemovalArea {
			t.Errorf("old id %d: the new server's notice id 1 was not learned: notices %d -> %d, partner_removal %+v", oldID, before, noticesOfDaemon(d), q.PartnerRemoval)
		}
	}
}

// noticesOfDaemon counts the removal notices in d's outbox.
func noticesOfDaemon(d *Daemon) int {
	n := 0
	for _, a := range d.store.Get().AlertOutbox {
		if a.Condition == alert.RemovedMyData {
			n++
		}
	}
	return n
}
