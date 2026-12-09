package e2e

// Delete propagation (contracts §21.8) and the hold it lands in (§21.4,
// §21.5), with real restic.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// TestPropagateDeletesToFriend: A's box runs a set that goes to B. A's own
// retention (the runner's forget --prune, which needs a later local day:
// A's clock is moved by 25 h) removes old snapshots and packs. The mirror
// then deletes them on B:
//   - B's listing no longer shows them (restic on B's copy sees exactly
//     A's snapshots) and the copy passes `restic check --read-data`;
//   - B's disk holds them in the holding area, outside the repository;
//   - the quota still counts them (their_data.used_bytes does not drop);
//   - A and B show what is held; A's set no longer says "copies only grow";
//   - after the hold (90 days of 500 ms = 45 s) they are purged, the quota
//     drops, and the copy is still valid and restores the newest snapshot.
func TestPropagateDeletesToFriend(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	clockA := &fakeClock{}
	a := w.startHoldBox("alice-nas", 2, func(c *daemon.Config) { c.Now = clockA.Now })
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)

	// A asks for 90 days (a lengthening, at once): a 45 s hold in these
	// tests, long enough to look at the held files before the purge.
	a.mustSetHold(b.name, map[string]any{"days": 90})
	b.waitHoldArea(a.name, "here", 60*time.Second, "B applies A's 90 days", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "90d"
	})

	src := filepath.Join(t.TempDir(), "src")
	genTree(t, src, 1_500_000, 41)
	id := setID(t, a.mustAPI("POST", "/v1/sets", map[string]any{
		"label": "Churn", "sources": []string{src}, "destinations": []string{b.name},
		"retention": map[string]any{"keep_daily": 1, "keep_weekly": 0, "keep_monthly": 0, "keep_yearly": 0},
	}))
	remote := remoteSet(b, a.name, id)
	area := areaOf(b, a.name)

	a.backupNow(id)
	a.waitMirrored(id, remote, 90*time.Second)
	replaceSource(t, src, 1_500_000, 42)
	a.backupNow(id)
	a.waitMirrored(id, remote, 90*time.Second)
	before := objectNames(remote)

	// The retention runs after the first success of a later local day.
	clockA.Advance(25 * time.Hour)
	addFile(t, src, "late.bin", 300_000)
	a.backupNow(id)
	waitFor(t, 3*time.Minute, "A's own retention (run.last_prune_at)", func() string {
		if asTime(runOf(a.getSet(id)).Raw["last_prune_at"]).IsZero() {
			return dump(runOf(a.getSet(id)).Raw)
		}
		return ""
	})
	local := a.localRestic(t, id)
	localNames := objectNames(a.localRepo(id))
	gone := removedData(before, localNames)
	if len(gone) == 0 {
		t.Fatal("A's retention removed nothing; the test cannot show propagation")
	}

	// The deletes reach B: its served copy equals A's repository, and every
	// removed object is in the holding area of this set.
	var movedAt time.Time
	waitFor(t, 3*time.Minute, "the deletes to reach B", func() string {
		served := objectNames(remote)
		if extra := missingFrom(served, localNames); len(extra) > 0 {
			return itoa(len(extra)) + " objects on B are not in A's repository any more"
		}
		if m := missingFrom(localNames, served); len(m) > 0 {
			return itoa(len(m)) + " of A's objects are not on B yet"
		}
		movedAt = time.Now()
		return ""
	})
	held := heldNames(area, id)
	for n, rel := range gone {
		if _, ok := held[n]; !ok {
			t.Errorf("object %s (%s) deleted on B is not in the holding area %s/.bwf-hold/%s", n, rel, area, id)
		}
	}
	heldBytes := dirSize(t, filepath.Join(area, ".bwf-hold"))
	if heldBytes == 0 {
		t.Fatalf("the holding area is empty")
	}
	// The holding area is outside the served tree: nothing in the set's
	// directory (the repository restic sees) is named like a held file.
	if m := missingFrom(held, objectNames(remote)); len(m) != len(held) {
		t.Errorf("held objects are still served: %d of %d held names are not served", len(m), len(held))
	}

	// B's copy is a valid repository with exactly A's snapshots.
	mirror := a.setRestic(t, b.name, id)
	mirror.must(3*time.Minute, "check", "--read-data")
	if nm, nl := len(snapshotsJSON(t, mirror)), len(snapshotsJSON(t, local)); nm != nl {
		t.Errorf("B's copy lists %d snapshots, A's repository %d", nm, nl)
	}

	// The quota still counts the held files.
	pb := b.rawPartner(a.name)
	used := view(pb, "their_data").Used
	if min := uint64(dirSize(t, remote) + heldBytes); used < min {
		t.Errorf("their_data used_bytes = %d, below served + held = %d: held files must count against the quota", used, min)
	}
	ha := b.holdArea(a.name, "here")
	if asInt(ha["held_files"]) < int64(len(held)) || asInt(ha["held_bytes"]) < heldBytes {
		t.Errorf("B's hold.here reports %d files, %d bytes; the holding area has %d files, %d bytes: %s",
			asInt(ha["held_files"]), asInt(ha["held_bytes"]), len(held), heldBytes, dump(ha))
	}
	// A sees what its friend holds, and that the mirror deleted.
	a.waitHoldArea(b.name, "there", 30*time.Second, "A sees the held files on B", func(h map[string]any) bool {
		return asInt(h["held_files"]) >= int64(len(held))
	})
	// deleted_files is the last round's count (§21.8.3), so a later idle
	// round shows 0 again; what lasts is last_propagated_at and the
	// "mirror" events of the rounds that deleted ("Deleted N objects ...
	// after the local prune"), which together name every removed object.
	dest := destOf(a.getSet(id), a.partner(b.name).ID, b.name)
	deletedRe := regexp.MustCompile(`Deleted (\d+) objects \([^)]*\) from the copy of .{1,300}? after the local prune`)
	waitFor(t, 30*time.Second, "A's mirror state and events for B", func() string {
		dest = destOf(a.getSet(id), a.partner(b.name).ID, b.name)
		if mirrorTime(dest, "last_propagated_at").IsZero() {
			return dump(dest)
		}
		total := 0
		ev := a.eventsText()
		for _, m := range deletedRe.FindAllStringSubmatch(ev, -1) {
			n, _ := strconv.Atoi(m[1])
			total += n
		}
		if total < len(gone) {
			return "the mirror events name " + itoa(total) + " deleted objects, want at least " + itoa(len(gone)) + ":\n" + ev
		}
		return ""
	})
	// "Copies only grow" is gone for a friend that can hold.
	if w := warningOf(a.getSet(id), "mirrors_grow"); w != nil {
		t.Errorf("the set still carries mirrors_grow although the friend holds deletes: %v", w)
	}

	// Nothing is purged before the hold has passed (45 s from the move).
	if d := time.Since(movedAt); d < 20*time.Second {
		time.Sleep(2 * time.Second)
		if n := len(heldNames(area, id)); n != len(held) {
			t.Errorf("%d held files left %v after the move, before the hold of 45 s", len(held)-n, time.Since(movedAt).Round(time.Second))
		}
	}

	// After the hold they are purged and the quota drops.
	waitFor(t, 3*time.Minute, "the held files to be purged", func() string {
		if n := len(heldNames(area, id)); n > 0 {
			return itoa(n) + " files still held"
		}
		return ""
	})
	waitFor(t, 30*time.Second, "the quota to drop after the purge", func() string {
		if u := view(b.rawPartner(a.name), "their_data").Used; u >= used {
			return "their_data used_bytes " + itoa(int(u)) + " has not dropped below " + itoa(int(used))
		}
		return ""
	})
	if ha := b.holdArea(a.name, "here"); asInt(ha["held_files"]) != 0 {
		t.Errorf("hold.here still reports held files after the purge: %s", dump(ha))
	}
	// The copy is still a valid repository, and restores the newest data.
	mirror.must(3*time.Minute, "check", "--read-data")
	mirror.restoreAndCompare(src)
}
