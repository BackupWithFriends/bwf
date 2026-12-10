package daemon

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// The owner follow-ups after M7 (contracts §23): removals by the storer's
// owner and their notice, the burst additions, the set limit and the
// overrides.

// followPair is holdPair with a change to each box's configuration (nil:
// none): Alice (a) owns the data that her forwarder fwd writes to Bob's
// box (b).
func followPair(t *testing.T, modA, modB func(*Config)) (a, b *testBox, fwd string) {
	t.Helper()
	w := newEchoWorld(t)
	cfg := func(mod func(*Config)) func(*Config) {
		return func(c *Config) {
			fastConfig(c)
			c.Timing.StatusPoll = 2 * time.Second
			c.Timing.UnpairRetry = time.Second
			if mod != nil {
				mod(c)
			}
		}
	}
	a = w.newBox("Alice", cfg(modA))
	b = w.newBox("Bob", cfg(modB))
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

// holdOne makes Alice's setting "until approved" (so that Bob's box holds
// what her box deletes until Bob approves) and deletes n objects through
// her forwarder; it returns once Bob's box holds them.
func holdOne(t *testing.T, a, b *testBox, fwd string, seed string, n int64) {
	t.Helper()
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{UntilApproved: true}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's server holds until approved", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Here.Effective.UntilApproved
	})
	before, _ := b.api.Partner(ctx, alice)
	for i := range n {
		data, name := blob(seed+string(rune('a'+i)), 3000)
		if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
			t.Fatalf("save: %s", st)
		}
		if code, st := call(t, fwd, "DELETE", "/data/"+name, nil); code != 200 {
			t.Fatalf("delete: %s", st)
		}
	}
	if p, _ := b.api.Partner(ctx, alice); p.Hold.Here.HeldFiles != before.Hold.Here.HeldFiles+n {
		t.Fatalf("held: %+v", p.Hold.Here)
	}
}

// withWebhook points box x's alerts at a new receiver.
func withWebhook(t *testing.T, x *testBox) *webhookReceiver {
	t.Helper()
	wr := newWebhookReceiver(t, 0)
	url := wr.URL
	if _, err := x.api.UpdateSettings(context.Background(), localapi.Settings{Alerts: &localapi.AlertSettings{WebhookURL: &url}}); err != nil {
		t.Fatal(err)
	}
	return wr
}

func partnerWarned(p localapi.Partner, code string) bool {
	return slices.ContainsFunc(p.Warnings, func(w localapi.Warning) bool { return w.Code == code })
}

// noticesOf counts the removal notices in box x's outbox.
func noticesOf(x *testBox) int {
	n := 0
	for _, a := range x.d.store.Get().AlertOutbox {
		if a.Condition == alert.RemovedMyData {
			n++
		}
	}
	return n
}

// TestRemovalHeldOverFreeze: (a), contracts §23.2.2. Refused while frozen
// without the override (each freeze), allowed with it; the freeze stays
// and a later delete stays held; the record is pushed once; Alice's box
// alerts once (also across a restart), shows removed_by_partner, and
// dismisses it; a second push of the same id changes nothing.
func TestRemovalHeldOverFreeze(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	wr := withWebhook(t, a)
	holdOne(t, a, b, fwd, "held", 2)

	// Bob's freeze: refused without the override.
	if _, err := b.api.FreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	if _, err := approveShown(t, b, alice, false); !hasCode(err, http.StatusConflict) || !strings.Contains(err.Error(), "--override-freeze") {
		t.Fatalf("approve over Bob's freeze without the override: %v", err)
	}
	// Alice's freeze as well (Bob's lifted): still refused.
	if _, err := a.api.FreezeHold(ctx, bob, localapi.WhereThere); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's server has Alice's freeze", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Here.FrozenByOwner
	})
	if _, err := b.api.UnfreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	if _, err := approveShown(t, b, alice, false); !hasCode(err, http.StatusConflict) || !strings.Contains(err.Error(), "froze") {
		t.Fatalf("approve over Alice's freeze without the override: %v", err)
	}
	if _, err := b.api.FreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}

	// With the override: both held files go, the freezes stay.
	p, _ := b.api.Partner(ctx, alice)
	res, err := b.api.ApproveHold(ctx, alice, localapi.HoldApprove{Through: p.Hold.AsOf, OverrideFreeze: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Released != 2 || !slices.Equal(res.Overrode, []string{state.OverrodeOwnerFreeze, state.OverrodeStorerFreeze}) ||
		!res.Hold.Here.FrozenByOwner || !res.Hold.Here.FrozenByStorer || !strings.Contains(res.Message, "although") {
		t.Fatalf("approve with the override: %+v", res)
	}
	// A later delete stays held: the freeze still stands.
	data, name := blob("later", 3000)
	call(t, fwd, "POST", "/data/"+name, data)
	call(t, fwd, "DELETE", "/data/"+name, nil)
	if p, _ := b.api.Partner(ctx, alice); p.Hold.Here.HeldFiles != 1 || len(p.Removals) != 1 || p.Removals[0].Kind != state.RemovalHeld || p.Removals[0].Files != 2 {
		t.Fatalf("after the removal: held %+v, records %+v", p.Hold.Here, p.Removals)
	}

	// The notice: told once, alerted once.
	pollUntil(t, 30*time.Second, "Bob's record delivered", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return len(p.Removals) == 1 && p.Removals[0].Notified == localapi.RemovalNotifiedYes
	})
	pa, _ := a.api.Partner(ctx, bob)
	if r := pa.RemovedByPartner; r == nil || r.Files != 2 || !strings.Contains(r.Message, "although you and Bob had frozen it") || !partnerWarned(pa, localapi.WarnRemovedByPartner) {
		t.Fatalf("Alice's view: %+v", pa.RemovedByPartner)
	}
	pollUntil(t, 30*time.Second, "Alice's webhook got the notice", func() bool { return wr.count(alert.RemovedMyData, state.AlertNoticeState) == 1 })

	// The same id again (a retried push, a report): nothing changes.
	q, _ := a.d.store.Get().Pairing(bob)
	learned := q.PartnerRemoval.LearnedAt
	if err := a.d.receiveRemoval(bob, noticeOf(b.d.store.Get().Pairings[0].Removals[0])); err != nil {
		t.Fatal(err)
	}
	if q, _ := a.d.store.Get().Pairing(bob); !q.PartnerRemoval.LearnedAt.Equal(learned) || noticesOf(a) > 1 {
		t.Fatalf("a repeated notice changed the state: %+v", q.PartnerRemoval)
	}

	// A restart does not send the notice again.
	a.stop()
	a.start()
	a.waitConnected(60 * time.Second)
	pollUntil(t, 30*time.Second, "Alice's outbox empty", func() bool { return noticesOf(a) == 0 })
	if n := wr.count(alert.RemovedMyData, state.AlertNoticeState); n != 1 {
		t.Fatalf("%d notices after a restart", n)
	}

	// Dismiss: the warning goes, the record stays (for the id).
	pa, err = a.api.DismissRemoval(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	if partnerWarned(pa, localapi.WarnRemovedByPartner) || pa.RemovedByPartner == nil || pa.RemovedByPartner.DismissedAt.IsZero() {
		t.Fatalf("after dismiss: %+v", pa.RemovedByPartner)
	}
}

// TestRemovalNoticeFromReport: a push that fails leaves the record
// pending on the storer; the owner learns it from the status report
// (removals), once.
func TestRemovalNoticeFromReport(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, func(c *Config) { c.hooks.refuseRemovalPush = true }, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	holdOne(t, a, b, fwd, "report", 1)
	if _, err := approveShown(t, b, alice, false); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Alice learns the removal from the report", func() bool {
		p, _ := a.api.Partner(ctx, bob)
		return p.RemovedByPartner != nil && p.RemovedByPartner.Files == 1
	})
	if p, _ := b.api.Partner(ctx, alice); len(p.Removals) != 1 || p.Removals[0].Notified != localapi.RemovalNotifiedPending || !partnerWarned(p, localapi.WarnRemovalNotTold) {
		t.Fatalf("Bob's record: %+v", p.Removals)
	}
}

// TestRemovalOlderFriend: with Alice's box playing M7 (M7Wire), Bob's
// removals are marked "unsupported" and nothing reaches Alice's box; her
// view of an ended pairing is M7's.
func TestRemovalOlderFriend(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, func(c *Config) { c.M7Wire = true }, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	wr := withWebhook(t, a)
	holdOne(t, a, b, fwd, "m7", 1)
	if _, err := approveShown(t, b, alice, false); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's record marked unsupported", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return len(p.Removals) == 1 && p.Removals[0].Notified == localapi.RemovalNotifiedUnsupported
	})
	if p, _ := b.api.Partner(ctx, alice); !partnerWarned(p, localapi.WarnRemovalUnsupported) {
		t.Errorf("no removal_unsupported warning: %+v", p.Warnings)
	}
	// (c) on the older friend: Alice's box learns the unpair as in M7.
	p, _ := b.api.Partner(ctx, alice)
	if _, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: &p.Hold.AsOf}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 60*time.Second, "Alice's server learns the unpair", func() bool {
		p, _ := a.api.Partner(ctx, bob)
		return p.Unpair != nil && p.Unpair.By == "partner"
	})
	if p, _ := a.api.Partner(ctx, bob); p.RemovedByPartner != nil || noticesOf(a) != 0 || wr.count(alert.RemovedMyData, state.AlertNoticeState) != 0 {
		t.Fatalf("an M7 server learned a removal: %+v", p.RemovedByPartner)
	}
}

// TestRemovalEndActive: (c), contracts §23.2.4. Bob ends an active
// pairing and deletes Alice's data at once: the area is gone, undo is
// refused, Alice's box learns the unpair and the removal.
func TestRemovalEndActive(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	data, name := blob("kept", 5000)
	call(t, fwd, "POST", "/data/"+name, data)
	area := filepath.Join(b.cfg.DataDir, "repos", alice)
	if _, err := os.Stat(area); err != nil {
		t.Fatal(err)
	}
	p, _ := b.api.Partner(ctx, alice)
	res, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: &p.Hold.AsOf})
	if err != nil {
		t.Fatal(err)
	}
	if u := res.Partner.Unpair; u == nil || u.By != "me" || !u.TheirDataDeleted || u.CanUndo || res.DeletedBytes == 0 {
		t.Fatalf("delete now of an active pairing: %+v", res)
	}
	if _, err := os.Stat(area); !os.IsNotExist(err) {
		t.Errorf("the area is still there: %v", err)
	}
	if _, err := b.api.UndoUnpair(ctx, alice); !hasCode(err, http.StatusConflict) {
		t.Errorf("undo after the deletion: %v", err)
	}
	if rs := res.Partner.Removals; len(rs) != 1 || rs[0].Kind != state.RemovalArea || !rs[0].PairingEnded {
		t.Errorf("Bob's record: %+v", rs)
	}
	for _, al := range res.Partner.Alerts {
		if al.Condition == alert.Unpaired && strings.Contains(al.Message, "will be deleted") {
			t.Errorf("the unpaired alert says the data will be deleted later: %q", al.Message)
		}
	}
	pollUntil(t, 60*time.Second, "Alice's server learns the unpair and the removal", func() bool {
		p, _ := a.api.Partner(ctx, bob)
		return p.Unpair != nil && p.Unpair.By == "partner" && p.RemovedByPartner != nil && p.RemovedByPartner.Kind == state.RemovalArea
	})
	if p, _ := a.api.Partner(ctx, bob); !strings.Contains(p.RemovedByPartner.Message, "the pairing has ended") {
		t.Errorf("Alice's message: %q", p.RemovedByPartner.Message)
	}
}

// TestRemovalDeleteNowCrash: (b) over a freeze, with the daemon stopped
// between the approving write and the deletion: the next start deletes
// the area (override_freeze persisted; grace() checks it before the
// freeze).
func TestRemovalDeleteNowCrash(t *testing.T) {
	t.Parallel()
	_, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	alice := b.onlyPartner().ID
	data, name := blob("crash", 5000)
	call(t, fwd, "POST", "/data/"+name, data)
	if _, err := b.api.Unpair(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.FreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.DeleteNow(ctx, alice, localapi.DeleteNowRequest{Through: ptr(time.Now())}); !hasCode(err, http.StatusConflict) || !strings.Contains(err.Error(), "--override-freeze") {
		t.Fatalf("delete now over a freeze without the override: %v", err)
	}
	// The approving write, then a "crash" before the deletion.
	b.stop()
	st, err := state.Open(b.cfg.DataDir, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(s *state.State) error {
		q, _ := s.Pairing(alice)
		q.Unpair.ApprovedAt, q.Unpair.OverrideFreeze = time.Now().UTC(), true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.start()
	pollUntil(t, 30*time.Second, "the area deleted at the next start", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Unpair != nil && p.Unpair.TheirDataDeleted
	})
	q, _ := b.d.store.Get().Pairing(alice)
	if len(q.Removals) != 1 || !slices.Contains(q.Removals[0].Overrode, state.OverrodeStorerFreeze) || !slices.Contains(q.Removals[0].Overrode, state.OverrodeGrace) {
		t.Fatalf("the record: %+v", q.Removals)
	}
	if _, err := os.Stat(filepath.Join(b.cfg.DataDir, "repos", alice)); !os.IsNotExist(err) {
		t.Errorf("the area is still there: %v", err)
	}
}

// TestBurstCriteria: contracts §23.3. Each criterion alone, each setting
// 0, the key rule off only when all four are 0, the week rule bytes only
// and only with a known window, the snapshot count per repository only.
func TestBurstCriteria(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	def := state.AlertSettings{HoldBurstPercent: 50, HoldBurstBytes: 10 << 30, HoldBurstSnapshots: 100, HoldBurstWeekPercent: 20}
	off := state.AlertSettings{}
	with := func(f func(*state.AlertSettings)) state.AlertSettings { c := def; f(&c); return c }
	cases := []struct {
		name string
		cfg  state.AlertSettings
		c    burstCounts
		want burstCriterion
	}{
		{"nothing", def, burstCounts{servedB: 100 * mib, repo: true}, burstNone},
		{"keys", def, burstCounts{movedK: 1, repo: true}, burstKeys},
		{"keys with only the size on", with(func(c *state.AlertSettings) { *c = state.AlertSettings{HoldBurstBytes: 1 << 30} }), burstCounts{movedK: 1}, burstKeys},
		{"keys with all four 0", off, burstCounts{movedK: 1, movedB: 100 << 30, repo: true}, burstNone},
		{"pct24", def, burstCounts{movedB: 60 * mib, servedB: 40 * mib, repo: true}, burstPct24},
		{"pct24 off", with(func(c *state.AlertSettings) { c.HoldBurstPercent = 0 }), burstCounts{movedB: 60 * mib, servedB: 40 * mib, repo: true}, burstNone},
		{"bytes24", def, burstCounts{movedB: 10 << 30, servedB: 1 << 40, repo: true}, burstBytes24},
		{"bytes24 just below", def, burstCounts{movedB: 10<<30 - 1, servedB: 1 << 40, repo: true}, burstNone},
		{"bytes24 off", with(func(c *state.AlertSettings) { c.HoldBurstBytes = 0 }), burstCounts{movedB: 10 << 30, servedB: 1 << 40, repo: true}, burstNone},
		{"bytes24 on the whole area", def, burstCounts{movedB: 10 << 30, servedB: 1 << 40}, burstBytes24},
		{"snaps24", def, burstCounts{movedS: 100, servedS: 10000, servedB: 1 << 40, repo: true}, burstSnaps24},
		{"snaps24 not on the whole area", def, burstCounts{movedS: 100, servedS: 10000, servedB: 1 << 40}, burstNone},
		{"snaps24 off", with(func(c *state.AlertSettings) { c.HoldBurstSnapshots = 0 }), burstCounts{movedS: 100, servedS: 10000, servedB: 1 << 40, repo: true}, burstNone},
		{"pct7", def, burstCounts{weekB: 30 * mib, servedB: 70 * mib, weekKnown: true, repo: true}, burstPct7},
		{"pct7 unknown window (an M7 storer)", def, burstCounts{weekB: 30 * mib, servedB: 70 * mib, repo: true}, burstNone},
		{"pct7 below 16 MiB", def, burstCounts{weekB: 15 * mib, servedB: 10 * mib, weekKnown: true, repo: true}, burstNone},
		{"pct7 off", with(func(c *state.AlertSettings) { c.HoldBurstWeekPercent = 0 }), burstCounts{weekB: 30 * mib, servedB: 70 * mib, weekKnown: true, repo: true}, burstNone},
		{"pct7 counts bytes only", def, burstCounts{movedS: 0, weekB: 0, servedS: 1, weekKnown: true, repo: true}, burstNone},
		{"pct24 chosen before bytes24", def, burstCounts{movedB: 20 << 30, servedB: 1 << 30, repo: true}, burstPct24},
	}
	for _, c := range cases {
		if got := burstWhich(c.cfg, c.c); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if !off.BurstOff() || def.BurstOff() || with(func(c *state.AlertSettings) { *c = state.AlertSettings{HoldBurstWeekPercent: 1} }).BurstOff() {
		t.Error("BurstOff")
	}
}

// TestSetLimitCallers: L = min(setting, callerMax − 1) for a capable and
// an older caller; the reason only after the caller was seen; M7Wire keeps
// M7's 15.
func TestSetLimitCallers(t *testing.T) {
	t.Parallel()
	d := &Daemon{limits: newSetLimits()}
	st := &state.State{}
	st.Settings.MaxSetsPerFriend = 64
	const pid = "p1"
	if l, r := d.setLimit(st, pid); l != 15 || r != "" {
		t.Errorf("not seen yet: %d %q", l, r)
	}
	d.limits.callerMax[pid] = control.LegacyMaxRepositories
	if l, r := d.setLimit(st, pid); l != 15 || r != localapi.MaxSetsReasonOlderPartner {
		t.Errorf("older caller: %d %q", l, r)
	}
	d.limits.callerMax[pid] = clampCallerMax(control.MaxRepositoriesCeiling)
	if l, r := d.setLimit(st, pid); l != 64 || r != "" {
		t.Errorf("capable caller: %d %q", l, r)
	}
	st.Settings.MaxSetsPerFriend = 1024
	if l, _ := d.setLimit(st, pid); l != 1024 {
		t.Errorf("the ceiling: %d", l)
	}
	st.Settings.MaxSetsPerFriend = 3
	if l, r := d.setLimit(st, pid); l != 3 || r != "" {
		t.Errorf("lowered: %d %q", l, r)
	}
	d.cfg.M7Wire = true
	st.Settings.MaxSetsPerFriend = 64
	if l, _ := d.setLimit(st, pid); l != 15 {
		t.Errorf("M7Wire: %d", l)
	}
	for in, want := range map[int]int{0: 16, -1: 16, 5: 16, 100: 100, 1025: 1025, 5000: 1025} {
		if got := clampCallerMax(in); got != want {
			t.Errorf("clampCallerMax(%d) = %d, want %d", in, got, want)
		}
	}
}

// freePort is a TCP port that was free a moment ago.
func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return uint16(l.Addr().(*net.TCPAddr).Port)
}

// TestOverrides: contracts §23.6. A flag wins over the stored setting
// without writing it; GET /v1/settings shows the value in force and lists
// the overridden paths; a forwarder port allocated under the flag stays
// after the flag is removed.
func TestOverrides(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	port := freePort(t)
	lead, unreach := 3, 2*time.Hour
	a := w.newBox("Alice", func(c *Config) {
		fastConfig(c)
		c.ForwarderFirstPort = &port
		c.ForwarderFirstPortSource = SourceFlag
		c.AlertOverrides = AlertOverrides{GraceLeadDays: &lead, GraceLeadSource: SourceFlag, UnreachableAfter: &unreach, UnreachableSource: SourceEnv}
	})
	b := w.newBox("Bob", fastConfig)
	ctx := context.Background()
	stored, nine := uint16(50000), 9
	set, err := a.api.UpdateSettings(ctx, localapi.Settings{ForwarderFirstPort: &stored, Alerts: &localapi.AlertSettings{GraceEndingLeadDays: &nine}})
	if err != nil {
		t.Fatal(err)
	}
	if *set.ForwarderFirstPort != port || *set.Alerts.GraceEndingLeadDays != 3 || *set.Alerts.UnreachableAfterS != 7200 ||
		!slices.Equal(set.Overridden, []string{"forwarder_first_port", "alerts.unreachable_after_s", "alerts.grace_ending_lead_days"}) {
		t.Fatalf("settings in force: port %d, lead %d, overridden %v", *set.ForwarderFirstPort, *set.Alerts.GraceEndingLeadDays, set.Overridden)
	}
	if s := a.d.store.Get().Settings; s.ForwarderFirstPort != 50000 || s.Alerts.GraceEndingLeadDays != 9 {
		t.Fatalf("stored: %+v", s)
	}
	if got := a.d.graceLead(a.d.store.Get()); got != 3*a.d.timing.HoldDay {
		t.Errorf("grace lead: %v", got)
	}
	pairBoxes(t, a, b)
	a.waitConnected(30 * time.Second)
	fwd := a.onlyPartner().Forwarder
	if !strings.HasSuffix(fwd, ":"+strconv.Itoa(int(port))) {
		t.Fatalf("forwarder %s, want port %d", fwd, port)
	}
	// Without the flags: the stored values apply; the port stays.
	a.stop()
	a.cfg.ForwarderFirstPort, a.cfg.ForwarderFirstPortSource, a.cfg.AlertOverrides = nil, "", AlertOverrides{}
	a.start()
	set, err = a.api.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if *set.ForwarderFirstPort != 50000 || *set.Alerts.GraceEndingLeadDays != 9 || len(set.Overridden) != 0 {
		t.Fatalf("settings without the flags: %+v", set)
	}
	if got := a.onlyPartner().Forwarder; got != fwd {
		t.Errorf("forwarder moved: %s -> %s", fwd, got)
	}
}

// TestFirstHoldValue: contracts §25.6 (which replaced §23.4's "first
// value"). While Bob's box stores nothing of Alice's, every value of hers
// applies at once, also a shortening; once data arrived the next
// shortening waits (C3). A box playing M7 (M7Wire) makes it pending as M7
// did. The partner is stopped so that its own push cannot come first.
func TestFirstHoldValue(t *testing.T) {
	t.Parallel()
	for _, m7 := range []bool{false, true} {
		t.Run(map[bool]string{false: "first-data", true: "m7"}[m7], func(t *testing.T) {
			a, b, _ := followPair(t, nil, nil)
			alice := b.onlyPartner().ID
			a.stop()
			b.stop()
			st, err := state.Open(b.cfg.DataDir, state.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Update(func(s *state.State) error {
				q, _ := s.Pairing(alice)
				q.Hold.Theirs = state.NewHoldRecord(time.Now())
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			b.cfg.M7Wire = m7
			b.start()
			// start returns once the local API answers; the area is
			// served a moment later, by the pairing's storage loop.
			pollUntil(t, 30*time.Second, "Bob's server serves Alice's area", func() bool { return b.d.storage.Repo(alice) != nil })
			first := control.HoldValue{Days: 14}
			if _, err := b.d.controlHold(alice, control.HoldRequest{Setting: &first, Freeze: new(bool)}); err != nil {
				t.Fatal(err)
			}
			q, _ := b.d.store.Get().Pairing(alice)
			r := q.Hold.Theirs
			if m7 {
				if r.Value.Days != 30 || r.Pending == nil || r.Pending.Value.Days != 14 {
					t.Fatalf("M7Wire: the first value is not pending: %+v", r)
				}
				return
			}
			if !r.Known || r.Value.Days != 14 || r.Pending != nil {
				t.Fatalf("the first value does not apply at once: %+v", r)
			}
			// Still no data: the next shortening applies at once too.
			next := control.HoldValue{Days: 7}
			if _, err := b.d.controlHold(alice, control.HoldRequest{Setting: &next, Freeze: new(bool)}); err != nil {
				t.Fatal(err)
			}
			q, _ = b.d.store.Get().Pairing(alice)
			if r := q.Hold.Theirs; r.Value.Days != 7 || r.Pending != nil {
				t.Fatalf("a shortening before any data: %+v", r)
			}
			if !q.Hold.FirstDataAt.IsZero() {
				t.Fatalf("first data recorded without data: %v", q.Hold.FirstDataAt)
			}
			// Data arrives: a lengthening applies at once (C2), the next
			// shortening waits for the 14 days (C3).
			b.d.recordFirstData(alice)
			longer := control.HoldValue{Days: 14}
			if _, err := b.d.controlHold(alice, control.HoldRequest{Setting: &longer, Freeze: new(bool)}); err != nil {
				t.Fatal(err)
			}
			if _, err := b.d.controlHold(alice, control.HoldRequest{Setting: &next, Freeze: new(bool)}); err != nil {
				t.Fatal(err)
			}
			q, _ = b.d.store.Get().Pairing(alice)
			if r := q.Hold.Theirs; r.Value.Days != 14 || r.Pending == nil || r.Pending.Value.Days != 7 {
				t.Fatalf("a shortening after the first data: %+v", r)
			}
		})
	}
}

// TestRemovalHeldThrough: (a) over a freeze removes only what was held at
// or before through (the view the owner saw), sets approved_through, and
// completes a shortening that waited for an approval (contracts §23.2.2).
func TestRemovalHeldThrough(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	holdOne(t, a, b, fwd, "through", 1)
	// Leaving "until approved" waits for the next approval on Bob's box.
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 30}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "the shortening pending on Bob's server", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Theirs.Pending != nil && p.Hold.Theirs.Pending.EffectiveAt == nil
	})
	if _, err := b.api.FreezeHold(ctx, alice, localapi.WhereHere); err != nil {
		t.Fatal(err)
	}
	shown, _ := b.api.Partner(ctx, alice)
	// A file deleted after the view was shown.
	data, name := blob("after", 3000)
	call(t, fwd, "POST", "/data/"+name, data)
	call(t, fwd, "DELETE", "/data/"+name, nil)
	res, err := b.api.ApproveHold(ctx, alice, localapi.HoldApprove{Through: shown.Hold.AsOf, OverrideFreeze: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Released != 1 || res.Hold.Here.HeldFiles != 1 || !res.Hold.Here.ApprovedThrough.Equal(shown.Hold.AsOf) {
		t.Fatalf("approve through the shown view: %+v", res)
	}
	if th := res.Hold.Theirs; th.Pending != nil || th.Value.UntilApproved || th.Value.Days != 30 {
		t.Errorf("the waiting shortening was not completed: %+v", th)
	}
}

// TestDeleteNowNeverConnected: (c) on an active pairing that never
// connected and stores nothing removes the pairing at once (204), with no
// record (contracts §23.2.4).
func TestDeleteNowNeverConnected(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", fastConfig)
	b := w.newBox("Bob", fastConfig)
	pairBoxes(t, a, b)
	alice := b.onlyPartner().ID
	a.stop()
	b.stop()
	st, err := state.Open(b.cfg.DataDir, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(s *state.State) error {
		q, _ := s.Pairing(alice)
		q.FirstConnectedAt = time.Time{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.start()
	res, err := b.api.DeleteNow(context.Background(), alice, localapi.DeleteNowRequest{Through: ptr(time.Now())})
	if err != nil || res.Partner.ID != "" {
		t.Fatalf("delete now of a never-connected pairing: %+v, %v", res, err)
	}
	if ps := b.status().Partners; len(ps) != 0 {
		t.Fatalf("the pairing is still there: %+v", ps)
	}
}

// TestMyBurstWeekNeedsWindow: the owner evaluates the 7-day rule only on
// a report that carries week_window_s; an M7 storer's report (none) is
// not evaluated for it, even with week bytes present (contracts §23.3.4).
func TestMyBurstWeekNeedsWindow(t *testing.T) {
	t.Parallel()
	cfg := state.AlertSettings{HoldBurstWeekPercent: 20}
	p := state.Pairing{ID: strings.Repeat("c", 32), PartnerDisplayName: "Bob"}
	report := func(window int64) *control.StatusResponse {
		return &control.StatusResponse{
			Hold:         &control.HoldReport{WindowS: 86400, WeekWindowS: window},
			Repositories: []control.RepoStatus{{ID: "default", UsedBytes: 40 << 20, WeekMovedBytes: 30 << 20}},
		}
	}
	on := func(obs []alert.Observation) int {
		n := 0
		for _, o := range obs {
			if o.Reading == alert.On {
				n++
			}
		}
		return n
	}
	if n := on(myBurstObservations(cfg, &state.State{}, p, report(604800), []string{"default"})); n != 2 {
		t.Errorf("with week_window_s: %d readings on, want 2 (the repository and the whole area)", n)
	}
	if n := on(myBurstObservations(cfg, &state.State{}, p, report(0), []string{"default"})); n != 0 {
		t.Errorf("an M7 storer's report: %d readings on, want 0", n)
	}
}

// TestRemovalNoticeRate: at most MaxRemovalNoticesPerDay new ids per
// pairing per HoldDay (ErrTooMany, answered 429); an id already learned
// costs nothing (contracts §23.2.5).
func TestRemovalNoticeRate(t *testing.T) {
	t.Parallel()
	a, _, _ := followPair(t, nil, nil)
	bob := a.onlyPartner().ID
	at := time.Now().UTC()
	for id := int64(1); id <= MaxRemovalNoticesPerDay; id++ {
		if err := a.d.receiveRemoval(bob, control.RemovalNotice{ID: id, At: at, Kind: state.RemovalHeld, Files: 1, Bytes: 1, Overrode: []string{}}); err != nil {
			t.Fatalf("notice %d: %v", id, err)
		}
	}
	if err := a.d.receiveRemoval(bob, control.RemovalNotice{ID: MaxRemovalNoticesPerDay, At: at, Kind: state.RemovalHeld, Overrode: []string{}}); err != nil {
		t.Errorf("a known id: %v", err)
	}
	err := a.d.receiveRemoval(bob, control.RemovalNotice{ID: MaxRemovalNoticesPerDay + 1, At: at, Kind: state.RemovalHeld, Overrode: []string{}})
	if !errors.Is(err, control.ErrTooMany) {
		t.Fatalf("the fifth new id in a day: %v, want ErrTooMany", err)
	}
	if q, _ := a.d.store.Get().Pairing(bob); q.PartnerRemoval.ID != MaxRemovalNoticesPerDay {
		t.Errorf("the refused notice was recorded: %+v", q.PartnerRemoval)
	}
}
