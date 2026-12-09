package e2e

// The ransomware scenario of plan §15.5 as replaced by §21: a compromised
// box deletes everything it stored on its friend.

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// TestHoldRansomware: A's box (compromised, or a careless script) runs
// restic forget --prune on every snapshot of its default repository on B,
// through the forwarder with bring-your-own restic. restic sees the
// deletes work (the repository is empty), but:
//   - every deleted snapshot, index and pack is in B's holding area,
//     byte-identical to what was uploaded, and the quota still counts it;
//   - nothing is purged (A asked for "until approved");
//   - the burst alert starts exactly once for the default repository on B
//     (hold_burst_their_data) and on A (hold_burst_my_data);
//   - B's owner recovers: freeze, put back (the procedure of §21.5.4),
//     after which restic check --read-data passes and the newest snapshot
//     restores byte for byte; approval is refused while frozen;
//   - the alerts clear once the window has passed.
func TestHoldRansomware(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	hookA, hookB := newS2Webhook(t), newS2Webhook(t)
	a.alertsOn(hookA, nil)
	b.alertsOn(hookB, nil)

	// So that no purge timing matters for what is checked below.
	a.mustSetHold(b.name, map[string]any{"until_approved": true})
	b.waitHoldArea(a.name, "here", 60*time.Second, "B applies until-approved", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "until_approved"
	})

	area := areaOf(b, a.name)
	src := filepath.Join(t.TempDir(), "src")
	r := a.byoRestic(t, b.name, "pw-ransom")
	byoChurn(t, r, src, true, 5, 500)
	pre := objectNames(area)
	usedBefore := view(b.rawPartner(a.name), "their_data").Used
	// What the held files must still contain: their hashes are their names.
	hashOK := func(dir string, names map[string]string) (bad []string) {
		for n, rel := range names {
			if sha256File(filepath.Join(dir, rel)) != n {
				bad = append(bad, n)
			}
		}
		return
	}

	n := byoForgetAll(t, r)
	t.Logf("A's server forgot %d snapshots", n)
	if ids := byoSnapshotIDs(t, r); len(ids) != 0 {
		t.Fatalf("restic still lists %d snapshots after forget --prune (the delete was not accepted)", len(ids))
	}

	// B keeps everything it was told to delete.
	post := objectNames(area)
	gone := removedData(pre, post)
	if len(gone) == 0 {
		t.Fatal("the forget removed nothing from the served tree")
	}
	held := heldNames(area, "default")
	for name, rel := range gone {
		if _, ok := held[name]; !ok {
			t.Errorf("deleted object %s (%s) is not in the holding area", name, rel)
		}
	}
	if bad := hashOK(filepath.Join(area, ".bwf-hold", "default"), held); len(bad) > 0 {
		t.Errorf("held files whose content does not match their name: %v", bad)
	}
	if used := view(b.rawPartner(a.name), "their_data").Used; used < usedBefore {
		t.Errorf("their_data used_bytes fell from %d to %d: held files must still count", usedBefore, used)
	}

	// The burst alert: once per repository and once for the area (""),
	// on both boxes (contracts §23.3). Both of a box's alerts start in
	// one evaluation but are delivered one after the other, so the wait
	// covers both before the stability check takes its baseline.
	waitFor(t, 90*time.Second, "the burst alerts", func() string {
		if hookB.countRepo("hold_burst_their_data", "started", "default") < 1 ||
			hookA.countRepo("hold_burst_my_data", "started", "default") < 1 ||
			hookB.countRepo("hold_burst_their_data", "started", "") < 1 ||
			hookA.countRepo("hold_burst_my_data", "started", "") < 1 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
	stable(t, 8*time.Second, "burst alert deliveries", func() string { return hookA.dump() + hookB.dump() })
	for _, c := range []struct {
		who  string
		h    *s2Webhook
		cond string
	}{{"B", hookB, "hold_burst_their_data"}, {"A", hookA, "hold_burst_my_data"}} {
		for repo, n := range c.h.perRepo(c.cond, "started") {
			if n != 1 {
				t.Errorf("%s: %s started %d times for repository %q, want once", c.who, c.cond, n, repo)
			}
		}
	}

	// Nothing is purged without B's approval; nothing on A's side changes that.
	time.Sleep(20 * time.Second)
	if now := heldNames(area, "default"); len(now) != len(held) {
		t.Errorf("%d held files left the holding area without an approval", len(held)-len(now))
	}

	// --- Recovery by B's owner (§21.5.4): freeze, put back.
	if code, m := b.holdAction(a.name, "put-back", map[string]any{"where": "here"}); code != http.StatusConflict {
		t.Errorf("put back on an unfrozen area = %d %v, want 409", code, m)
	}
	b.mustHoldAction(a.name, "freeze", map[string]any{"where": "here"})
	if code, m := b.holdAction(a.name, "approve", b.approval(a.name, true)); code != http.StatusConflict {
		t.Errorf("approve while frozen = %d %v, want 409", code, m)
	}
	putBack, damaged := b.putBackAll(a.name, "here")
	if damaged != 0 || putBack < int64(len(gone)) {
		t.Errorf("put back: %d files back, %d damaged; want at least %d and none damaged", putBack, damaged, len(gone))
	}
	if m := missingFrom(pre, objectNames(area)); len(m) > 0 {
		t.Errorf("%d objects are still missing from the served tree after the put back: %v", len(m), m)
	}
	if left := heldNames(area, "default"); len(left) != 0 {
		t.Errorf("%d files are still held after the put back", len(left))
	}
	// A can see its snapshots again with restic, and restore them.
	if ids := byoSnapshotIDs(t, r); len(ids) != n {
		t.Errorf("restic lists %d snapshots after the put back, want %d", len(ids), n)
	}
	r.must(3*time.Minute, "check", "--read-data")
	r.restoreAndCompare(src)

	// The alerts clear after the window (30 s here), once.
	waitFor(t, 3*time.Minute, "the burst alerts to clear", func() string {
		if hookB.countRepo("hold_burst_their_data", "cleared", "default") != 1 ||
			hookA.countRepo("hold_burst_my_data", "cleared", "default") != 1 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
	for _, c := range []struct {
		h    *s2Webhook
		cond string
	}{{hookB, "hold_burst_their_data"}, {hookA, "hold_burst_my_data"}} {
		for repo, n := range c.h.perRepo(c.cond, "started") {
			if n != 1 {
				t.Errorf("%s started %d times for %q at the end, want once", c.cond, n, repo)
			}
		}
	}
}
