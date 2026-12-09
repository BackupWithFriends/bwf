package daemon

// Regression tests of the slice 3 review: an approval covers only what
// the user was shown, and needs a confirmation while the burst alert is
// on (contracts §21.5.2).

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// approveShown approves on bx what its hold view for ref shows now, as
// the approve page and "bwf hold FRIEND approve" do.
func approveShown(t *testing.T, bx *testBox, ref string, confirmBurst bool) (localapi.HoldActionResult, error) {
	t.Helper()
	p, err := bx.api.Partner(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return bx.api.ApproveHold(context.Background(), ref, localapi.HoldApprove{Through: p.Hold.AsOf, ConfirmBurst: confirmBurst})
}

// TestApproveBoundToShownView: the storer's owner is shown one held file;
// the owner box then deletes four more and asks for a shorter hold. The
// approval through the shown view's as_of releases the one file only and
// leaves the later shortening pending; a second approval of a fresh view
// releases the rest and completes it (review finding: a compromised owner
// box could get a fresh mass deletion approved and purged at once).
func TestApproveBoundToShownView(t *testing.T) {
	t.Parallel()
	a, b, fwd := holdPair(t)
	ctx := context.Background()
	bob, alice := a.onlyPartner().ID, b.onlyPartner().ID
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{UntilApproved: true}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob applies Alice's until approved", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Theirs.Value.UntilApproved && p.Hold.Here.Effective.UntilApproved
	})
	var names []string
	for i := range 5 {
		data, name := blob(fmt.Sprint("bound", i), 3000)
		if code, st := call(t, fwd, "POST", "/data/"+name, data); code != 200 {
			t.Fatalf("save: %s", st)
		}
		names = append(names, name)
	}
	call(t, fwd, "DELETE", "/data/"+names[0], nil)
	shown, err := b.api.Partner(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if shown.Hold.Here.HeldFiles != 1 || shown.Hold.AsOf.IsZero() || shown.Hold.BurstHere {
		t.Fatalf("shown: %+v as of %v", shown.Hold.Here, shown.Hold.AsOf)
	}
	// After the page was shown: a shortening and more deletes.
	if _, err := a.api.SetHold(ctx, bob, localapi.HoldValue{Days: 7}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob records Alice's shortening", func() bool {
		p, _ := b.api.Partner(ctx, alice)
		return p.Hold.Theirs.Pending != nil && p.Hold.Theirs.Pending.EffectiveAt == nil
	})
	for _, n := range names[1:] {
		call(t, fwd, "DELETE", "/data/"+n, nil)
	}
	res, err := b.api.ApproveHold(ctx, alice, localapi.HoldApprove{Through: shown.Hold.AsOf})
	if err != nil {
		t.Fatal(err)
	}
	if res.Released != shown.Hold.Here.HeldFiles || res.StillHeld != 4 {
		t.Fatalf("shown %d held files; the approval released %d, %d still held: %s", shown.Hold.Here.HeldFiles, res.Released, res.StillHeld, res.Message)
	}
	if res.Hold.Theirs.Pending == nil || !res.Hold.Here.Effective.UntilApproved {
		t.Fatalf("the shortening recorded after the shown view was completed: %+v", res.Hold.Theirs)
	}
	// A through in the future counts as now.
	res, err = b.api.ApproveHold(ctx, alice, localapi.HoldApprove{Through: time.Now().Add(time.Hour)})
	if err != nil || res.Released != 4 || res.StillHeld != 0 || res.Hold.Theirs.Pending != nil || res.Hold.Theirs.Value.Days != 7 {
		t.Fatalf("second approval: %+v %v", res, err)
	}
	// No through: refused.
	if _, err := b.api.ApproveHold(ctx, alice, localapi.HoldApprove{}); !hasCode(err, http.StatusBadRequest) {
		t.Fatalf("approval without through: %v", err)
	}
}

// TestApproveNeedsBurstConfirm: while the burst alert is on for the
// partner, an approval without confirm_burst is refused (409); with it,
// it goes through.
func TestApproveNeedsBurstConfirm(t *testing.T) {
	t.Parallel()
	_, b, fwd := holdPair(t)
	ctx := context.Background()
	alice := b.onlyPartner().ID
	var names []string
	for i := range 4 {
		data, name := blob(fmt.Sprint("burst", i), 200)
		if code, st := call(t, fwd, "POST", "/snapshots/"+name, data); code != 200 {
			t.Fatalf("save: %s", st)
		}
		names = append(names, name)
	}
	for _, n := range names[:3] {
		call(t, fwd, "DELETE", "/snapshots/"+n, nil)
	}
	pollUntil(t, 30*time.Second, "Bob's burst alert", func() bool {
		return activeAlert(t, b, alert.HoldBurstTheirData, "")
	})
	if p, _ := b.api.Partner(ctx, alice); !p.Hold.BurstHere {
		t.Fatal("burst_here is not set while the alert is on")
	}
	if _, err := approveShown(t, b, alice, false); !hasCode(err, http.StatusConflict) {
		t.Fatalf("approval during a burst without confirming it: %v", err)
	}
	if p, _ := b.api.Partner(ctx, alice); p.Hold.Here.HeldFiles != 3 {
		t.Fatalf("a refused approval released files: %+v", p.Hold.Here)
	}
	res, err := approveShown(t, b, alice, true)
	if err != nil || res.Released != 3 {
		t.Fatalf("confirmed approval: %+v %v", res, err)
	}
}

// TestBurstOn: the burst condition's thresholds (contracts §21.7): the
// percentage strictly above p of bytes and of snapshot files, each with
// its minimum, any key file, and p 0 turning everything off (review
// findings: only 0 and the default were tested; deleting the keys alone
// raised nothing).
func TestBurstOn(t *testing.T) {
	t.Parallel()
	const MiB = 1 << 20
	for _, c := range []struct {
		name                                   string
		p                                      int
		movedB, servedB, movedS, servedS, movK int64
		want                                   bool
	}{
		{"bytes 19% at 20", 20, 19 * MiB, 81 * MiB, 0, 0, 0, false},
		{"bytes 20% at 20", 20, 20 * MiB, 80 * MiB, 0, 0, 0, false},
		{"bytes 21% at 20", 20, 21 * MiB, 79 * MiB, 0, 0, 0, true},
		{"bytes 49% at 50", 50, 49 * MiB, 51 * MiB, 0, 0, 0, false},
		{"bytes 51% at 50", 50, 51 * MiB, 49 * MiB, 0, 0, 0, true},
		{"bytes 75% at 90", 90, 75 * MiB, 25 * MiB, 0, 0, 0, false},
		{"bytes 100% below the minimum", 20, holdBurstMinBytes - 1, 0, 0, 0, 0, false},
		{"bytes at the minimum", 20, holdBurstMinBytes, 0, 0, 0, 0, true},
		{"snapshots 2 of 2: below the minimum", 20, 0, 0, 2, 0, 0, false},
		{"snapshots 3 of 3", 20, 0, 0, holdBurstMinSnapshots, 0, 0, true},
		{"snapshots 3 of 15 (20%)", 20, 0, 0, 3, 12, 0, false},
		{"snapshots 4 of 19 (21%)", 20, 0, 0, 4, 15, 0, true},
		{"snapshots 51 of 100 at 50", 50, 0, 0, 51, 49, 0, true},
		{"snapshots 49 of 100 at 50", 50, 0, 0, 49, 51, 0, false},
		{"one key file", 20, 4096, 1 << 40, 0, 1000, 1, true},
		{"one key file at 100", 100, 0, 0, 0, 0, 1, true},
		{"off", 0, 100 * MiB, 0, 100, 0, 5, false},
	} {
		// Only the percentage: the other criteria off (contracts §23.3.2;
		// TestBurstCriteria covers them).
		cfg := state.AlertSettings{HoldBurstPercent: c.p}
		cnt := burstCounts{movedB: c.movedB, servedB: c.servedB, movedS: c.movedS, servedS: c.servedS, movedK: c.movK, repo: true}
		if got := burstOn(cfg, cnt); got != c.want {
			t.Errorf("%s: burstOn = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestHoldBurstThreshold: the configured threshold is the one applied: a
// 75 % burst raises the alert at the default 20 % and clears at 90 %.
func TestHoldBurstThreshold(t *testing.T) {
	t.Parallel()
	_, b, fwd := holdPair(t)
	ctx := context.Background()
	var names []string
	for i := range 4 {
		data, name := blob(fmt.Sprint("thr", i), 200)
		if code, st := call(t, fwd, "POST", "/snapshots/"+name, data); code != 200 {
			t.Fatalf("save: %s", st)
		}
		names = append(names, name)
	}
	for _, n := range names[:3] {
		call(t, fwd, "DELETE", "/snapshots/"+n, nil)
	}
	pollUntil(t, 30*time.Second, "Bob's burst alert at 20 %", func() bool {
		return activeAlert(t, b, alert.HoldBurstTheirData, "")
	})
	ninety := 90
	if _, err := b.api.UpdateSettings(ctx, localapi.Settings{Alerts: &localapi.AlertSettings{HoldBurstPercent: &ninety}}); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 30*time.Second, "Bob's burst alert off at 90 %", func() bool {
		return !activeAlert(t, b, alert.HoldBurstTheirData, "")
	})
}

// TestHoldBurstKeys: deleting only a key file (a few hundred bytes, no
// snapshot) raises the burst alert on the storer.
func TestHoldBurstKeys(t *testing.T) {
	t.Parallel()
	_, b, fwd := holdPair(t)
	data, name := blob("onlykey", 300)
	if code, st := call(t, fwd, "POST", "/keys/"+name, data); code != 200 {
		t.Fatalf("save: %s", st)
	}
	call(t, fwd, "DELETE", "/keys/"+name, nil)
	pollUntil(t, 30*time.Second, "Bob's burst alert for a key", func() bool {
		return activeAlert(t, b, alert.HoldBurstTheirData, "") && activeAlert(t, b, alert.HoldBurstTheirData, defaultRepo)
	})
	l, err := b.api.Alerts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range l.Active {
		if a.Condition == alert.HoldBurstTheirData && a.Repository == "" && !strings.Contains(a.Message, "1 key files") {
			t.Errorf("the alert does not name the key: %q", a.Message)
		}
	}
}
