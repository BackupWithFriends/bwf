package daemon

// Recovery of a device set (contracts §24.8.6): a box that adopts a set
// from a friend's copy recognises a device set by the bwf-device tag on
// any of its snapshots, not only on its newest.

import (
	"context"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
)

// TestRecoveryKeepsDeviceSetAfterForgery: before its revoke, a stolen
// laptop wrote one snapshot without the bwf-device tag, dated a year in
// the future, with paths of its choosing. The box keeps it (it is
// excluded from retention) and mirrors it to a friend. Recovery must
// still see a device set: adopted as a box set, the thief's paths would
// become its sources and restic's claimed-time retention would forget
// the genuine history in favour of the future-dated forgeries.
func TestRecoveryKeepsDeviceSetAfterForgery(t *testing.T) {
	needRestic(t)
	cfg := func(c *Config) {
		m5Config(nil)(c)
		c.Timing.MirrorInterval = time.Second
		c.Timing.MirrorRetry = time.Second
		c.Timing.StatusPoll = 2 * time.Second
	}
	ctx := context.Background()
	w := newEchoWorld(t)
	a := w.newBox("Alice", cfg)
	b := w.newBox("Bob", cfg)
	a.setBind("127.77.31.1")
	b.setBind("127.77.31.2")
	inv, err := a.api.CreateInvite(ctx, 200_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(ctx, inv.Invite, 200_000_000); err != nil {
		t.Fatal(err)
	}
	waitPartnersConnected(t, a, 1, 60*time.Second)
	bob := a.onlyPartner().ID

	// A device set going to Bob, whose device was revoked.
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("laptop-a"), Sources: &[]string{sourceDir(t, "x")},
		Destinations: &[]string{"Bob"}, Paused: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.d.store.Update(func(s *state.State) error {
		x, _ := s.BackupSet(set.ID)
		x.Source, x.Sources, x.Excludes, x.DeviceRevokedAt, x.Paused = state.SetSourceDevice, []string{}, []string{}, a.d.now().UTC(), false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, err := a.d.resticFor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.d.initDeviceRepoLocked(ctx, r, set.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	writeSnapshotTags(t, a, set.ID, now.Add(-time.Hour), now.Add(-55*time.Minute), "bwf-set", deviceTag, labelTag("laptop-a"))
	writeSnapshotTags(t, a, set.ID, now.AddDate(1, 0, 0), time.Time{}, "bwf-set", labelTag("Family"))
	a.d.wakeMirrors(set.ID)
	pollUntil(t, 90*time.Second, "the set copied to Bob", func() bool {
		s, err := a.api.Set(ctx, set.ID)
		if err != nil || len(s.Destinations) != 1 {
			return false
		}
		m := s.Destinations[0].Mirror
		return m.State == localapi.MirrorIdle && !m.LastCompleteAt.IsZero() && m.FilesBehind == 0
	})

	st := a.d.store.Get()
	p, _ := st.Pairing(bob)
	rs, paths, err := a.d.remoteSet(ctx, r, st, p, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rs.Source != state.SetSourceDevice || rs.Label != "laptop-a" || paths != nil || rs.Snapshots != 2 {
		t.Fatalf("remote set = %+v, paths %v; want a device set labelled laptop-a with no paths and 2 snapshots", rs, paths)
	}

	// The box loses the set's definition (as a new box would not have
	// it) and adopts it back from Bob's copy.
	if err := a.d.store.Update(func(s *state.State) error {
		s.Sets = []state.BackupSet{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob reports the set", func() bool {
		return len(a.d.reportedSets()[bob]) == 1
	})
	adopted, err := a.api.RecoveryAdopt(ctx, "Bob", set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Source != state.SetSourceDevice || len(adopted.Sources) != 0 || adopted.Label != "laptop-a" {
		t.Fatalf("adopted set: source %q, sources %v, label %q; want a device set with no sources", adopted.Source, adopted.Sources, adopted.Label)
	}
}
