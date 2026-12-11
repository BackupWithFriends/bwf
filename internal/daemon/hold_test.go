package daemon

import (
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic/restictest"
	"github.com/backupwithfriends/bwf/internal/storage"
)

// holdPair pairs Alice and Bob (Bob stores 1 MB for Alice) and waits for
// the connection; it returns Alice's forwarder to Bob's storage.
func holdPair(t *testing.T) (a, b *testBox, fwd string) {
	t.Helper()
	w := newEchoWorld(t)
	// Reports every 2 s, so that each side sees the other's changes soon.
	cfg := func(c *Config) {
		fastConfig(c)
		c.Timing.StatusPoll = 2 * time.Second
	}
	a = w.newBox("Alice", cfg)
	b = w.newBox("Bob", cfg)
	inv, err := a.api.CreateInvite(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 1_000_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	fwd = a.onlyPartner().Forwarder
	if code, st := call(t, fwd, "POST", "/?create=true", nil); code != 200 {
		t.Fatalf("create: %s", st)
	}
	return a, b, fwd
}

// TestHoldApproveFreezeAndPush: Alice's setting reaches Bob's box (the
// push); a delete waits for Bob's approval there; a freeze blocks the
// approval; each side clears only its own freeze; an approval deletes
// at once (contracts §21.2, §21.5, §21.6).
func TestHoldApproveFreezeAndPush(t *testing.T) {
	t.Parallel()
	a, b, fwd := holdPair(t)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID

	// Alice asks for "until approved": longer than the default 30 days,
	// so it applies at once, here and (pushed) on Bob's box.
	h, err := a.api.SetHold(ctx, bob, localapi.HoldValue{UntilApproved: true})
	if err != nil {
		t.Fatal(err)
	}
	if !h.Mine.Value.UntilApproved || h.Mine.Pending != nil {
		t.Fatalf("Alice's setting: %+v", h.Mine)
	}
	pollUntil(t, 30*time.Second, "Bob's server has Alice's setting", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Theirs.Known && p.Hold.Theirs.Value.UntilApproved && p.Hold.Here.Effective.UntilApproved
	})

	// A delete moves the object into the hold; it waits for Bob.
	data, name := blob("held", 3000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	if code, st := call(t, fwd, "DELETE", "/data/"+name, nil); code != 200 {
		t.Fatalf("delete: %s", st)
	}
	p, _ := b.api.Partner(ctx, alice)
	if p.Hold.Here.HeldFiles != 1 || !p.Hold.Here.WaitingApproval || !p.Hold.Here.NextPurgeAt.IsZero() {
		t.Fatalf("Bob's hold of Alice's data: %+v", p.Hold.Here)
	}

	// Bob freezes it: no approval while frozen.
	if _, err := b.api.FreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	if _, err := approveShown(t, b, alice, false); !hasCode(err, http.StatusConflict) {
		t.Fatalf("approve while frozen: %v", err)
	}
	// Alice freezes her data there too; Bob's unfreeze clears only Bob's
	// flag, Alice's clears only hers.
	if _, err := a.api.FreezeHold(ctx, bob, localapi.WhereThere); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's server has Alice's freeze", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Here.FrozenByOwner && p.Hold.Here.FrozenByStorer
	})
	v, err := b.api.UnfreezeHold(ctx, alice, localapi.WhereHere)
	if err != nil {
		t.Fatal(err)
	}
	if v.Here.FrozenByStorer || !v.Here.FrozenByOwner {
		t.Fatalf("Bob's unfreeze: %+v", v.Here)
	}
	if _, err := approveShown(t, b, alice, false); !hasCode(err, http.StatusConflict) {
		t.Fatalf("approve while Alice's freeze stands: %v", err)
	}
	if _, err := a.api.UnfreezeHold(ctx, bob, localapi.WhereThere); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Alice's freeze cleared on Bob's server", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return !p.Hold.Here.Frozen()
	})
	// Still held: nothing purges a frozen area, and nothing was approved.
	if p, _ := b.api.Partner(ctx, alice); p.Hold.Here.HeldFiles != 1 {
		t.Fatalf("held after the freezes: %+v", p.Hold.Here)
	}

	// Bob approves: deleted at once, the quota is free again.
	res, err := approveShown(t, b, alice, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Released != 1 || res.Hold.Here.HeldFiles != 0 {
		t.Fatalf("approve: %+v", res)
	}
	if p := b.onlyPartner(); p.StorageUsedBytes != 0 {
		t.Fatalf("Bob still counts %d bytes for Alice", p.StorageUsedBytes)
	}
	// Alice's report of her data there follows.
	pollUntil(t, 30*time.Second, "Alice sees nothing held there", func() bool {
		p, _ := a.api.Partner(ctx, bob)
		return p.Hold.There.Supported && p.Hold.There.HeldFiles == 0 && !p.Hold.There.Frozen()
	})
}

// TestControlHoldResendIsNoOp: the owner re-sends its setting on every
// connection (contracts §21.3.2); the same setting changes nothing (rule
// C1: no pending change restarted, no event).
func TestControlHoldResendIsNoOp(t *testing.T) {
	t.Parallel()
	a, b, _ := holdPair(t)
	alice := b.onlyPartner().ID
	seven := control.HoldValue{Days: 7}
	no := false
	req := control.HoldRequest{Setting: &seven, Freeze: &no}
	// Alice's own push of her 30 days comes first; once Bob's box holds
	// data of hers, a shorter one is pending (before, it would apply at
	// once, contracts §25.6).
	pollUntil(t, 30*time.Second, "Bob's server knows Alice's setting", func() bool {
		p, _ := b.d.store.Get().Pairing(alice)
		return p.Hold.Theirs.Known
	})
	// Alice's box is stopped: it pushes its own 30 days every 2 s, and one
	// push between the two sends below cancels the pending change (C2),
	// so that the second send starts a new delay (seen on a slow Windows
	// runner). The sends here stand in for her.
	a.stop()
	b.d.recordFirstData(alice)
	if _, err := b.d.controlHold(alice, req); err != nil {
		t.Fatal(err)
	}
	before, _ := b.d.store.Get().Pairing(alice)
	if before.Hold.Theirs.Pending == nil || before.Hold.Theirs.Pending.EffectiveAt.IsZero() {
		t.Fatalf("a shorter setting is not pending: %+v", before.Hold.Theirs)
	}
	holdEvents := func() int {
		n := 0
		for _, e := range b.d.events.list(0) {
			if e.Kind == evHold {
				n++
			}
		}
		return n
	}
	events := holdEvents()
	time.Sleep(10 * time.Millisecond)
	if _, err := b.d.controlHold(alice, req); err != nil {
		t.Fatal(err)
	}
	after, _ := b.d.store.Get().Pairing(alice)
	if !after.Hold.Theirs.Pending.EffectiveAt.Equal(before.Hold.Theirs.Pending.EffectiveAt) {
		t.Fatalf("the re-send restarted the delay: %v -> %v", before.Hold.Theirs.Pending.EffectiveAt, after.Hold.Theirs.Pending.EffectiveAt)
	}
	if got := holdEvents(); got != events {
		t.Fatalf("the re-send recorded %d events", got-events)
	}
	// A bad setting is refused.
	bad := control.HoldValue{Days: 3}
	if _, err := b.d.controlHold(alice, control.HoldRequest{Setting: &bad, Freeze: &no}); err != control.ErrBadHold {
		t.Fatalf("3 days: %v", err)
	}
}

// TestHoldBurstAlertOnce: deleting most snapshots within the window
// starts the burst alerts once on both boxes (contracts §21.7); later
// checks keep them, they do not start again.
func TestHoldBurstAlertOnce(t *testing.T) {
	t.Parallel()
	a, b, fwd := holdPair(t)
	ctx := context.Background()
	var names []string
	for i := range 4 {
		data, name := blob(string(rune('a'+i))+"snap", 200)
		if code, st := call(t, fwd, "POST", "/snapshots/"+name, data); code != 200 {
			t.Fatalf("save: %s", st)
		}
		names = append(names, name)
	}
	for _, name := range names[:3] {
		if code, st := call(t, fwd, "DELETE", "/snapshots/"+name, nil); code != 200 {
			t.Fatalf("delete: %s", st)
		}
	}
	pollUntil(t, 30*time.Second, "Bob's burst alert", func() bool {
		return activeAlert(t, b, alert.HoldBurstTheirData, "") && activeAlert(t, b, alert.HoldBurstTheirData, defaultRepo)
	})
	pollUntil(t, 60*time.Second, "Alice's burst alert", func() bool {
		return activeAlert(t, a, alert.HoldBurstMyData, "")
	})
	since := func(bx *testBox, cond string) (time.Time, int) {
		l, err := bx.api.Alerts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var at time.Time
		n := 0
		for _, al := range l.Active {
			if al.Condition == cond && al.Repository == "" {
				at, n = al.Since, n+1
			}
		}
		return at, n
	}
	b0, _ := since(b, alert.HoldBurstTheirData)
	a0, _ := since(a, alert.HoldBurstMyData)
	// Several alert checks later (every 5 s with the fast schedule).
	b.d.wakeAlertCheck()
	time.Sleep(11 * time.Second)
	if at, n := since(b, alert.HoldBurstTheirData); n != 1 || !at.Equal(b0) {
		t.Fatalf("Bob's burst alert: %d active, since %v (was %v)", n, at, b0)
	}
	if at, n := since(a, alert.HoldBurstMyData); n != 1 || !at.Equal(a0) {
		t.Fatalf("Alice's burst alert: %d active, since %v (was %v)", n, at, a0)
	}
	// A threshold of 0 turns it off.
	zero := 0
	if _, err := b.api.UpdateSettings(ctx, localapi.Settings{Alerts: &localapi.AlertSettings{HoldBurstPercent: &zero}}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's burst alert off", func() bool {
		return !activeAlert(t, b, alert.HoldBurstTheirData, "")
	})
}

// TestSetPurgeRealRestic: a set deleted with purge_friends is deleted on
// the friend's box into its hold (real restic, the mirror's delete
// order); the friend approves, the slot is released and the owner's
// record is dropped; adopting the set meanwhile is refused (contracts
// §21.6).
func TestSetPurgeRealRestic(t *testing.T) {
	t.Parallel()
	bin := restictest.Find(t)
	cfg := func(c *Config) {
		m5Config(nil)(c)
		c.ResticPath = bin
		c.Timing.MirrorInterval = time.Second
		c.Timing.MirrorRetry = time.Second
		c.Timing.ScrubInterval = time.Hour
		c.Timing.HoldPurge = time.Second
	}
	w := newEchoWorld(t)
	a := w.newBox("Alice", cfg)
	b := w.newBox("Bob", cfg)
	ctx := context.Background()
	inv, err := a.api.CreateInvite(ctx, 200_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(ctx, inv.Invite, 200_000_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	if _, err := a.api.RecoveryInit(ctx); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	buf := make([]byte, 300_000)
	rand.Read(buf)
	os.WriteFile(filepath.Join(src, "f.bin"), buf, 0o644)
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Gone"), Sources: &[]string{src}, Destinations: &[]string{"Bob"}})
	if err != nil {
		t.Fatal(err)
	}
	prev, _ := a.api.Set(ctx, set.ID)
	if _, err := a.api.RunSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	if s := waitRun(t, a, set.ID, prev.Run.LastRunAt); s.Run.LastError != "" {
		t.Fatalf("run = %+v", s.Run)
	}
	pollUntil(t, 60*time.Second, "the copy on Bob", func() bool {
		l, err := a.api.Snapshots(ctx, set.ID, "Bob")
		return err == nil && len(l.Snapshots) == 1
	})
	alice := b.onlyPartner().ID
	area := filepath.Join(b.cfg.DataDir, ReposDir, alice)
	objects := func(dir string) int {
		n := 0
		filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() && filepath.Base(path) != "config" {
				n++
			}
			return nil
		})
		return n
	}
	served := filepath.Join(area, "sets", set.ID)
	if objects(served) == 0 {
		t.Fatal("nothing served on Bob")
	}

	res, err := a.api.DeleteSetPurgingFriends(ctx, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Purges) != 1 || res.Purges[0].Partner != "Bob" {
		t.Fatalf("purges = %+v", res.Purges)
	}
	pollUntil(t, 60*time.Second, "the copy deleted into Bob's hold", func() bool {
		l, _ := a.api.SetPurges(ctx)
		return len(l.Purges) == 1 && l.Purges[0].State == localapi.PurgeHeld
	})
	if n := objects(served); n != 0 {
		t.Errorf("%d objects still served on Bob", n)
	}
	held := filepath.Join(area, storage.HoldDir, set.ID)
	if objects(held) == 0 {
		t.Fatal("nothing held on Bob")
	}
	// Adopting the set while it is purged is refused.
	if _, err := a.api.RecoveryAdopt(ctx, "Bob", set.ID); !hasCode(err, http.StatusConflict) {
		t.Errorf("adopt while purging: %v", err)
	}
	// Bob approves: the held copy goes, the slot is released, and
	// Alice's record goes once Bob's report no longer lists the set.
	// (Deleting the whole set may have started the burst alert: Bob
	// confirms it, as the page and the prompt ask him to.)
	if _, err := approveShown(t, b, alice, true); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "the slot released on Bob", func() bool {
		_, err1 := os.Stat(served)
		_, err2 := os.Stat(held)
		return os.IsNotExist(err1) && os.IsNotExist(err2)
	})
	pollUntil(t, 30*time.Second, "Alice's purge record dropped", func() bool {
		l, _ := a.api.SetPurges(ctx)
		return len(l.Purges) == 0
	})
}

// TestOlderFriendWithoutHold: a friend whose bwf has no delete hold
// (Config.HoldUnsupported plays it): its storage refuses deletes, the
// owner sees "cannot delete yet", the set notes that copies there only
// grow, and a set purge waits as unsupported (contracts §21.3.3, §21.7).
func TestOlderFriendWithoutHold(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	cfg := func(c *Config) {
		fastConfig(c)
		c.Timing.StatusPoll = 2 * time.Second
	}
	a := w.newBox("Alice", cfg)
	b := w.newBox("Bob", func(c *Config) { cfg(c); c.HoldUnsupported = true })
	ctx := context.Background()
	inv, err := a.api.CreateInvite(ctx, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(ctx, inv.Invite, 1_000_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	fwd := a.onlyPartner().Forwarder
	if code, st := call(t, fwd, "POST", "/?create=true", nil); code != 200 {
		t.Fatalf("create: %s", st)
	}
	data, name := blob("old", 2000)
	if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	if code, _ := call(t, fwd, "DELETE", "/data/"+name, nil); code != http.StatusForbidden {
		t.Errorf("delete on an older friend: %d", code)
	}
	bob := a.onlyPartner().ID
	var p localapi.Partner
	pollUntil(t, 30*time.Second, "Alice's report from Bob", func() bool {
		p, _ = a.api.Partner(ctx, bob)
		return !p.MyData.FetchedAt.IsZero()
	})
	if p.Hold.There.Supported || !slices.ContainsFunc(p.Warnings, func(w localapi.Warning) bool { return w.Code == localapi.WarnHoldUnsupported }) {
		t.Errorf("Alice's view of an older Bob: %+v, warnings %+v", p.Hold.There, p.Warnings)
	}
	// Alice's setting is kept here and not refused.
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 60}); err != nil {
		t.Fatal(err)
	}
	// A set to Bob notes that its copies there only grow.
	if _, err := a.api.RecoveryInit(ctx); err != nil {
		t.Fatal(err)
	}
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("S"), Sources: &[]string{t.TempDir()}, Destinations: &[]string{"Bob"}, Paused: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := a.api.Set(ctx, set.ID)
	if !hasWarning(s, localapi.WarnMirrorsGrow) {
		t.Errorf("no mirrors_grow note for an older friend: %+v", s.Warnings)
	}
	res, err := a.api.DeleteSetPurgingFriends(ctx, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Purges) != 1 || res.Purges[0].State != localapi.PurgeUnsupported {
		t.Errorf("purge on an older friend: %+v", res.Purges)
	}

	// Without a report (Alice restarted while Bob is down) it is not
	// known whether Bob's bwf can delete: neither the set's mirrors_grow
	// note nor hold_unsupported may claim it cannot (§21.7).
	set2, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("S2"), Sources: &[]string{t.TempDir()}, Destinations: &[]string{"Bob"}, Paused: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	b.stop()
	a.stop()
	a.start()
	if s, err := a.api.Set(ctx, set2.ID); err != nil || hasWarning(s, localapi.WarnMirrorsGrow) {
		t.Errorf("mirrors_grow note before any report from Bob: %+v, %v", s.Warnings, err)
	}
	if st := a.status(); slices.ContainsFunc(st.Warnings, func(w localapi.Warning) bool { return w.Code == localapi.WarnMirrorsGrow }) {
		t.Errorf("box-wide mirrors_grow before any report from Bob: %+v", st.Warnings)
	}
	if p, _ := a.api.Partner(ctx, bob); slices.ContainsFunc(p.Warnings, func(w localapi.Warning) bool { return w.Code == localapi.WarnHoldUnsupported }) {
		t.Errorf("hold_unsupported before any report from Bob: %+v", p.Warnings)
	}
}
