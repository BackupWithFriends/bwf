package e2e

// Freeze (contracts §21.5.3): two flags per area, one for each side, and
// each side clears only its own.

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stillHeld fails the test if any name of want left the holding area
// within d (checked every second).
func stillHeld(t *testing.T, area, repo string, want map[string]string, d time.Duration, why string) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(time.Second) {
		now := heldNames(area, repo)
		if m := missingFrom(want, now); len(m) > 0 {
			t.Fatalf("%d held files were purged %s", len(m), why)
		}
	}
}

// TestFreezeRules: A freezes its data on B before its box deletes
// everything there. The deletes still go to B's holding area (bring your
// own restic keeps working) but nothing is purged, though B's own hold of
// 30 days (15 s here) has passed. B cannot clear A's flag, and A cannot
// clear B's; both boxes show both flags; approval is refused while
// frozen; only when both flags are gone is the hold purged. Then A
// freezes again, its box deletes a second time, and A puts the files back
// through the control call (where "there"); restic sees them again.
func TestFreezeRules(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	b.waitHoldArea(a.name, "here", 60*time.Second, "B has A's first push", func(h map[string]any) bool {
		o, _ := h["owner_setting"].(map[string]any)
		return asBool(o["known"])
	})

	// --- A freezes (owner flag): B learns it, both show it.
	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	bh := b.waitHoldArea(a.name, "here", 30*time.Second, "B shows A's freeze", func(h map[string]any) bool {
		return asBool(h["frozen_by_owner"])
	})
	if asBool(bh["frozen_by_storer"]) || asTime(bh["frozen_by_owner_at"]).IsZero() {
		t.Errorf("B's flags after A's freeze: %s", dump(bh))
	}
	ah := a.waitHoldArea(b.name, "there", 30*time.Second, "A shows its own freeze", func(h map[string]any) bool {
		return asBool(h["frozen_by_owner"])
	})
	if asBool(ah["frozen_by_storer"]) {
		t.Errorf("A shows B's flag set: %s", dump(ah))
	}
	if warningOf(b.rawPartner(a.name), "hold_frozen") == nil || warningOf(a.rawPartner(b.name), "hold_frozen") == nil {
		t.Errorf("hold_frozen is not shown on both servers")
	}

	// --- A's box deletes everything; it goes to the hold, and stays.
	area := areaOf(b, a.name)
	src := filepath.Join(t.TempDir(), "src")
	r := a.byoRestic(t, b.name, "pw-freeze")
	byoChurn(t, r, src, true, 4, 600)
	pre := objectNames(area)
	byoForgetAll(t, r)
	gone := removedData(pre, objectNames(area))
	held := heldNames(area, "default")
	if len(gone) == 0 || len(missingFrom(gone, held)) > 0 {
		t.Fatalf("deleted %d objects, held %d of them", len(gone), len(gone)-len(missingFrom(gone, held)))
	}
	// More than the 15 s of B's own 30 days.
	stillHeld(t, area, "default", gone, 22*time.Second, "while A's freeze was set")
	if code, m := b.holdAction(a.name, "approve", b.approval(a.name, true)); code != http.StatusConflict {
		t.Errorf("approve while frozen by the owner = %d %v, want 409", code, m)
	}
	if h := b.holdArea(a.name, "here"); !asTime(h["approved_through"]).IsZero() {
		t.Errorf("a refused approval was recorded: %s", dump(h))
	}

	// --- B tries to clear A's flag (both of its own) and fails.
	b.mustHoldAction(a.name, "unfreeze", map[string]any{"where": "both"})
	if out, errOut, code := b.cli("", "unfreeze", a.name); code != 0 && !strings.Contains(out+errOut, a.name) {
		t.Errorf("bwf unfreeze printed nothing about the friend: %q %q (exit %d)", out, errOut, code)
	}
	time.Sleep(5 * time.Second)
	if h := b.holdArea(a.name, "here"); !asBool(h["frozen_by_owner"]) {
		t.Fatalf("B's unfreeze cleared A's flag: %s", dump(h))
	}
	stillHeld(t, area, "default", gone, 3*time.Second, "after B's unfreeze that cannot clear A's flag")

	// --- B freezes too: both flags, shown on both boxes.
	b.mustHoldAction(a.name, "freeze", map[string]any{"where": "here"})
	bh = b.holdArea(a.name, "here")
	if !asBool(bh["frozen_by_storer"]) || !asBool(bh["frozen_by_owner"]) || asTime(bh["frozen_by_storer_at"]).IsZero() {
		t.Errorf("B's flags after both froze: %s", dump(bh))
	}
	a.waitHoldArea(b.name, "there", 30*time.Second, "A shows B's flag", func(h map[string]any) bool {
		return asBool(h["frozen_by_storer"]) && asBool(h["frozen_by_owner"])
	})

	// --- A clears its own flag; B's keeps the area frozen. A's "both"
	// clears only A's own (the wish), never B's.
	a.mustHoldAction(b.name, "unfreeze", map[string]any{"where": "both"})
	b.waitHoldArea(a.name, "here", 30*time.Second, "B sees A's flag cleared", func(h map[string]any) bool {
		return !asBool(h["frozen_by_owner"])
	})
	if h := b.holdArea(a.name, "here"); !asBool(h["frozen_by_storer"]) {
		t.Errorf("A's unfreeze cleared B's flag: %s", dump(h))
	}
	if h := a.holdArea(b.name, "there"); !asBool(h["frozen_by_storer"]) {
		t.Errorf("A does not show B's flag: %s", dump(h))
	}
	stillHeld(t, area, "default", gone, 6*time.Second, "while B's freeze was set")

	// --- B clears its flag: now the old hold is purged.
	b.mustHoldAction(a.name, "unfreeze", map[string]any{"where": "here"})
	waitFor(t, 30*time.Second, "the purge after the last unfreeze", func() string {
		if n := len(heldNames(area, "default")); n > 0 {
			return itoa(n) + " files still held"
		}
		return ""
	})
	if h := b.holdArea(a.name, "here"); asBool(h["frozen_by_owner"]) || asBool(h["frozen_by_storer"]) {
		t.Errorf("a flag is still shown on B: %s", dump(h))
	}
	// A's view of "there" is B's report, fetched on A's status poll: it
	// shows no flag (and the purge) once a report after the unfreeze came.
	a.waitHoldArea(b.name, "there", 30*time.Second, "A shows no flag after the last unfreeze", func(h map[string]any) bool {
		return !asBool(h["frozen_by_owner"]) && !asBool(h["frozen_by_storer"]) && asInt(h["held_files"]) == 0
	})

	// --- A second deletion, and the owner's put back (where "there").
	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	b.waitHoldArea(a.name, "here", 30*time.Second, "B shows A's second freeze", func(h map[string]any) bool {
		return asBool(h["frozen_by_owner"])
	})
	byoChurn(t, r, src, false, 3, 700)
	pre = objectNames(area)
	n := byoForgetAll(t, r)
	gone = removedData(pre, objectNames(area))
	if len(gone) == 0 {
		t.Fatal("the second forget removed nothing")
	}
	if code, m := a.holdAction(b.name, "put-back", map[string]any{"where": "there", "repositories": []string{}}); code/100 != 2 {
		t.Fatalf("A's put back there = %d %v", code, m)
	}
	waitFor(t, 2*time.Minute, "the files to be back on B", func() string {
		if m := missingFrom(pre, objectNames(area)); len(m) > 0 {
			return itoa(len(m)) + " objects still missing from the served tree"
		}
		return ""
	})
	if ids := byoSnapshotIDs(t, r); len(ids) != n {
		t.Errorf("restic lists %d snapshots after the put back, want %d", len(ids), n)
	}
	r.must(3*time.Minute, "check", "--read-data")
	r.restoreAndCompare(src)
}
