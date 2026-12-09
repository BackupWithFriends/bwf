package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/state"
)

// Tests of the M7 review fixes on a daemon that is not running (the
// state, the deletion and the lifecycle handlers only).

const aliceID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// bareFriend is a bare daemon whose state holds swapState's pairings
// and household key (no sets), modified by mod.
func bareFriend(t *testing.T, mod func(s *state.State, alice *state.Pairing)) *Daemon {
	t.Helper()
	d := newBareDaemon(t, t.TempDir(), io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.runCtx = ctx // for the mailbox deletions of cancelled invites
	src, _ := swapState(t, d.now())
	err := d.store.Update(func(s *state.State) error {
		s.Pairings, s.Recovery = src.Pairings, src.Recovery
		alice, _ := s.Pairing(aliceID)
		alice.BlockedAt = time.Time{}
		if mod != nil {
			mod(s, alice)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// endedByAlice makes Alice's pairing unpaired by her, long enough ago
// that its grace period is over, and gives it an area with one file.
func endedByAlice(t *testing.T, d *Daemon, p *state.Pairing) {
	p.Status = state.StatusUnpaired
	p.Unpair = &state.Unpair{At: d.now().Add(-100 * d.timing.HoldDay), By: state.UnpairByPartner, Reason: state.ReasonUnpaired, GraceDays: 30}
	p.Hold = state.NewHold(p.CreatedAt)
	dir := filepath.Join(d.cfg.DataDir, ReposDir, p.ID, "data", "00")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "00aa"), []byte("Alice's data"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func replaceInvite(pid string, now time.Time) state.PendingInvite {
	id, _ := state.NewID()
	return state.PendingInvite{ID: id, Kind: state.KindReplace, ReplacesPairingID: pid, InviteSecret: state.InviteSecret{1},
		SecretShare: state.SecretShare{1}, Rendezvous: "https://127.0.0.1:1", CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
}

func areaThere(d *Daemon, id string) bool {
	_, err := os.Stat(filepath.Join(d.cfg.DataDir, ReposDir, id))
	return err == nil
}

// TestDeletionWaitsForReplacement: the grace-end deletion of a pairing
// the partner ended waits while a replacement is in progress (a waiting
// candidate or a pending replace invite): the area and the record stay
// as they are, and nothing is half done. Then it happens, in the order
// "record, then remove".
func TestDeletionWaitsForReplacement(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, nil)
	if err := d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(aliceID)
		endedByAlice(t, d, p)
		p.ReplaceCandidate.ReceivedAt = d.now()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.deleteArea(aliceID); !errors.Is(err, errNotDue) {
		t.Fatalf("deletion with a waiting candidate: %v, want %v", err, errNotDue)
	}
	p, _ := d.store.Get().Pairing(aliceID)
	if !areaThere(d, aliceID) || !p.Unpair.DeletedAt.IsZero() || p.ReplaceCandidate == nil {
		t.Fatalf("after the deferred deletion: area %v, deleted_at %v, candidate %v", areaThere(d, aliceID), p.Unpair.DeletedAt, p.ReplaceCandidate != nil)
	}
	// The candidate goes; a replace invite is still pending.
	if _, err := d.dropCandidate(aliceID, p.ReplaceCandidate.PublicKey, "x"); err != nil {
		t.Fatal(err)
	}
	if err := d.store.Update(func(s *state.State) error {
		s.PendingInvites = append(s.PendingInvites, replaceInvite(aliceID, d.now()))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.deleteArea(aliceID); !errors.Is(err, errNotDue) || !areaThere(d, aliceID) {
		t.Fatalf("deletion with a pending replace invite: %v (area %v)", err, areaThere(d, aliceID))
	}
	if err := d.store.Update(func(s *state.State) error { s.PendingInvites = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	size, err := d.deleteArea(aliceID)
	if err != nil || size == 0 {
		t.Fatalf("deletion: %d %v", size, err)
	}
	p, _ = d.store.Get().Pairing(aliceID)
	if areaThere(d, aliceID) || p.Unpair.DeletedAt.IsZero() {
		t.Fatalf("after the deletion: area %v, deleted_at %v", areaThere(d, aliceID), p.Unpair.DeletedAt)
	}
	if err := canReplace(p); err == nil {
		t.Error("a pairing whose data here was deleted can still be replaced")
	}
}

// TestResumeRefusedAfterDeletion: a pairing whose partner's data here was
// deleted is never resumed (an undo answered late, a partner that never
// learned the unpair).
func TestResumeRefusedAfterDeletion(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"deleted", "approved"} {
		d := bareFriend(t, func(s *state.State, p *state.Pairing) {
			p.ReplaceCandidate = nil
			p.Status = state.StatusUnpaired
			p.Unpair = &state.Unpair{At: d0(), By: state.UnpairByMe, Reason: state.ReasonUnpaired, GraceDays: 30}
			if field == "deleted" {
				p.Unpair.DeletedAt = d0().Add(time.Hour)
			} else {
				p.Unpair.ApprovedAt = d0().Add(time.Hour)
			}
		})
		if _, err := d.resume(aliceID, true); !errors.Is(err, errResumeDeleted) {
			t.Errorf("%s: resume: %v", field, err)
		}
		if p, _ := d.store.Get().Pairing(aliceID); p.Unpair == nil || p.Status != state.StatusUnpaired {
			t.Errorf("%s: resumed over a deletion", field)
		}
	}
}

func d0() time.Time { return time.Now().Add(-time.Hour) }

// TestPartnerUnpairKeepsReplaceWaiting: an unpair from the partner keeps
// a waiting replacement, and so its replace_waiting alert (no "cleared"
// notice while it still waits); a local unpair drops both.
func TestPartnerUnpairKeepsReplaceWaiting(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	d := lcDaemon()
	for _, local := range []bool{false, true} {
		s, _ := swapState(t, now)
		p, _ := s.Pairing(aliceID)
		ch, err := d.markUnpaired(s, p, state.UnpairByPartner, state.ReasonUnpaired, now, local)
		if err != nil {
			t.Fatal(err)
		}
		cleared := slices.ContainsFunc(ch.edges, func(e lcEdge) bool {
			return e.edge.Key.Condition == alert.ReplaceWaiting && e.edge.State == alert.Cleared
		})
		active := slices.ContainsFunc(p.Health.ActiveAlerts, func(a state.ActiveAlert) bool { return a.Condition == alert.ReplaceWaiting })
		if cleared == !local || active == local || (p.ReplaceCandidate != nil) == local {
			t.Errorf("local=%v: replace_waiting cleared %v, still active %v, candidate kept %v", local, cleared, active, p.ReplaceCandidate != nil)
		}
	}
}

// TestUnpairClockFloor: an unpair recorded while this box's clock is
// behind (before the pairing was made, or before it last heard from the
// partner) counts from then, not from the wrong time.
func TestUnpairClockFloor(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	d := lcDaemon()
	s, _ := swapState(t, now)
	p, _ := s.Pairing(aliceID)
	p.CreatedAt = now.Add(400 * 24 * time.Hour) // the clock is far behind now
	p.Health.LastSeenAt = now.Add(401 * 24 * time.Hour)
	if _, err := d.markUnpaired(s, p, state.UnpairByMe, state.ReasonUnpaired, now, true); err != nil {
		t.Fatal(err)
	}
	if !p.Unpair.At.Equal(p.Health.LastSeenAt) {
		t.Errorf("unpair.at %v, want the last contact %v", p.Unpair.At, p.Health.LastSeenAt)
	}
}

// TestConfirmReplaceChecks: confirm refuses an expired candidate (also
// before the hold loop dropped it) and a candidate without a proof once
// the pairing has a registered recovery identity; nothing changes.
func TestConfirmReplaceChecks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		mod  func(d *Daemon, c *state.ReplaceCandidate)
		want string
	}{
		{"expired", func(d *Daemon, c *state.ReplaceCandidate) {
			c.ReceivedAt = d.now().Add(-d.timing.ReplaceConfirm - time.Minute)
		}, "expired"},
		{"no proof, identity registered", func(d *Daemon, c *state.ReplaceCandidate) {
			c.ReceivedAt, c.Proof = d.now(), state.ProofNone
		}, "registered its recovery identity"},
	}
	for _, tc := range cases {
		d := bareFriend(t, nil)
		if err := d.store.Update(func(s *state.State) error {
			p, _ := s.Pairing(aliceID)
			tc.mod(d, p.ReplaceCandidate)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		before, _ := d.store.Get().Pairing(aliceID)
		err := func() (err error) {
			// A bare daemon has no tunnel: a confirm that goes ahead
			// panics at the swap; that is the failure this test looks for.
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("the confirm went ahead (%v)", r)
				}
			}()
			return d.confirmReplace(aliceID, before.ReplaceCandidate.PublicKey.String(), true)
		}()
		var ae *apiError
		if !errors.As(err, &ae) || ae.status != 409 || !strings.Contains(ae.msg, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if after, _ := d.store.Get().Pairing(aliceID); after.PartnerPublicKey != before.PartnerPublicKey || after.ReplaceCandidate == nil {
			t.Errorf("%s: the pairing changed", tc.name)
		}
	}
}

// TestIdentityDropsProoflessCandidate: a candidate that came without a
// proof is dropped when the partner's box registers its identity.
func TestIdentityDropsProoflessCandidate(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, func(_ *state.State, p *state.Pairing) {
		p.PartnerIdentity = nil
		p.ReplaceCandidate.Proof = state.ProofNone
	})
	pub := bytes.Repeat([]byte{7}, state.IdentityKeySize)
	if _, err := d.controlRegisterIdentity(aliceID, pub); err != nil {
		t.Fatal(err)
	}
	p, _ := d.store.Get().Pairing(aliceID)
	if p.PartnerIdentity == nil || p.ReplaceCandidate != nil {
		t.Errorf("identity %v, candidate %v", p.PartnerIdentity != nil, p.ReplaceCandidate != nil)
	}
	if slices.ContainsFunc(p.Health.ActiveAlerts, func(a state.ActiveAlert) bool { return a.Condition == alert.ReplaceWaiting }) {
		t.Error("replace_waiting is still on")
	}
	// Write-once (contracts §22.4.2): another key is refused and changes
	// nothing; the same key again is accepted.
	other := bytes.Repeat([]byte{8}, state.IdentityKeySize)
	if _, err := d.controlRegisterIdentity(aliceID, other); !errors.Is(err, control.ErrIdentityConflict) {
		t.Errorf("another key: %v, want ErrIdentityConflict", err)
	}
	if q, _ := d.store.Get().Pairing(aliceID); !bytes.Equal(q.PartnerIdentity.PublicKey[:], pub) {
		t.Error("the registered identity changed")
	}
	if _, err := d.controlRegisterIdentity(aliceID, pub); err != nil {
		t.Errorf("the same key again: %v", err)
	}
}

// TestStaleReportDiscarded: a status answer to a request sent before the
// cached report was dropped (a resume) is not stored, and an unpair from
// a report that was dropped is not recorded.
func TestStaleReportDiscarded(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, nil)
	m := &manager{d: d, id: aliceID}
	stale := &control.StatusResponse{Unpair: &control.UnpairReport{By: control.UnpairByStorer}}
	gen := m.reportGen.Load()
	m.dropReport()
	m.mu.Lock()
	stored := m.storeReportLocked(stale, gen, d.now(), d.now())
	m.mu.Unlock()
	if stored || m.report != nil {
		t.Error("a report asked for before the drop was stored")
	}
	if _, err := d.receiveUnpair(aliceID, state.ReasonUnpaired, false, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if p, _ := d.store.Get().Pairing(aliceID); p.Unpair != nil {
		t.Error("an unpair from a dropped report was recorded")
	}
}

// TestSetPurgeNotToEndedPairing: no set purge goes to a friend whose
// pairing ended (its whole area is deleted anyway; contracts §22.3.4).
func TestSetPurgeNotToEndedPairing(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, nil)
	if err := d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(aliceID)
		endedByAlice(t, d, p)
		p.ReplaceCandidate = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/set-purges", bytes.NewBufferString(`{"set_id":"`+strings.Repeat("9", 32)+`","partners":["`+aliceID+`"]}`))
	_, err := d.handleCreateSetPurge(httptest.NewRecorder(), r)
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != 409 || !strings.Contains(ae.msg, "has ended") {
		t.Errorf("a set purge to an ended pairing: %v", err)
	}
	if len(d.store.Get().SetPurges) != 0 {
		t.Error("a set purge was recorded")
	}
}

// TestUnpairCancelsMirrorRound: an unpair made here cancels the mirror
// round to that friend that is in flight (contracts §22.3.1: "a round
// in flight is cancelled"), so nothing more is sent to an area that is
// read-only from now on.
func TestUnpairCancelsMirrorRound(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, func(_ *state.State, p *state.Pairing) { p.ReplaceCandidate = nil })
	round, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &manager{d: d, id: aliceID}
	m.setMirrorCancel(cancel)
	d.mu.Lock()
	d.managers[aliceID] = m
	d.mu.Unlock()
	t.Cleanup(func() {
		d.mu.Lock()
		delete(d.managers, aliceID)
		d.mu.Unlock()
	})
	if _, err := d.unpairLocal(aliceID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-round.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the mirror round in flight was not cancelled by the unpair")
	}
}
