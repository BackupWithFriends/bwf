package e2e

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newestMtime is the modification time of the newest regular file in dir.
func newestMtime(t *testing.T, dir string) time.Time {
	t.Helper()
	var newest time.Time
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := os.Stat(p); err == nil && fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
		}
		return nil
	})
	return newest
}

// TestHealthDashboard is the M5 dashboard test (plan §10, §17 M5): after a
// restic backup through A's forwarder, A's status shows "my data on B"
// (fetched from B over the tunnel) and B's status shows "their data on my
// box" (from its local storage), and the two agree with each other and with
// the disk. Then the same in the other direction.
func TestHealthDashboard(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	// Different quotas each way, so that a swapped direction shows.
	const offeredByA, offeredByB = 30_000_000, 50_000_000
	w.pair(a, b, offeredByA, offeredByB)

	// Before anything is backed up B knows A's repository is not initialised.
	waitFor(t, 20*time.Second, "B's view of A before the first backup", func() string {
		v := view(b.rawPartner(a.name), "their_data")
		if len(v.Repos) != 1 {
			return "no repositories list: " + dump(v.Raw)
		}
		if v.Repos[0].Initialized {
			return "initialized before restic init"
		}
		return ""
	})

	// check backs up from one box to the other, whose quota for it is
	// quota, and compares both boxes' views.
	check := func(label string, from, to *box, repoURL string, quota uint64, seed int64) {
		t.Helper()
		src := filepath.Join(t.TempDir(), "src")
		genTree(t, src, 1_000_000, seed)
		r := newRestic(t, repoURL, "pw-"+label)
		r.must(time.Minute, "init")
		before := time.Now().Add(-2 * time.Second)
		r.must(time.Minute, "backup", src)

		pTo := to.partner(from.name) // the storing box's record of the backing-up box
		repo := to.repoDir(pTo.ID)
		wantSnap := newestMtime(t, filepath.Join(repo, "snapshots"))
		if wantSnap.IsZero() {
			t.Fatalf("%s: no snapshot file on the storing server", label)
		}

		// The storing box's own view ("their data on my server").
		var theirs repoView
		waitFor(t, 20*time.Second, label+": storing server's their_data", func() string {
			v := view(to.rawPartner(from.name), "their_data")
			if len(v.Repos) != 1 {
				return "no repositories list: " + dump(v.Raw)
			}
			theirs = v.Repos[0]
			switch {
			case !theirs.Initialized:
				return "not initialized"
			case theirs.Used == 0 || theirs.Used != to.partner(from.name).StorageUsedBytes:
				return "used does not match StorageUsedBytes"
			}
			return ""
		})
		if theirs.Quota != quota {
			t.Errorf("%s: quota on the storing server = %d, want %d", label, theirs.Quota, quota)
		}
		// The totals bwf status prints agree with the repository.
		if tv := view(to.rawPartner(from.name), "their_data"); tv.Quota != quota || tv.Used != tv.Repos[0].Used {
			t.Errorf("%s: storing server's their_data totals used %d quota %d; want %d and %d", label, tv.Used, tv.Quota, tv.Repos[0].Used, quota)
		}
		if d := theirs.LastSnapshot.Sub(wantSnap); d < -time.Second || d > time.Second {
			t.Errorf("%s: last snapshot %v, newest file on disk %v", label, theirs.LastSnapshot, wantSnap)
		}

		// The backing-up box's view ("my data on their server"), fetched over
		// the tunnel: wait for a poll that happened after the backup.
		var mine dataView
		waitFor(t, 90*time.Second, label+": backing-up server's my_data", func() string {
			mine = view(from.rawPartner(to.name), "my_data")
			switch {
			case len(mine.Repos) != 1:
				return "no repositories list: " + dump(mine.Raw)
			case mine.FetchedAt.Before(before):
				return "not fetched since the backup"
			case mine.Repos[0].Used != theirs.Used:
				return "used differs from the storing server's count"
			}
			return ""
		})
		m := mine.Repos[0]
		if mine.Stale {
			t.Errorf("%s: fresh data shown as stale", label)
		}
		if mine.Quota != quota || mine.Used != m.Used {
			t.Errorf("%s: backing-up server's my_data totals used %d quota %d; want %d and %d", label, mine.Used, mine.Quota, m.Used, quota)
		}
		if !m.Initialized || m.Quota != theirs.Quota || !m.LastSnapshot.Equal(theirs.LastSnapshot) || m.AppendOnly != theirs.AppendOnly {
			t.Errorf("%s: my data %+v disagrees with their data %+v", label, m, theirs)
		}
		if age := time.Since(m.LastSnapshot); age < 0 || age > 2*time.Minute {
			t.Errorf("%s: last snapshot is %v old, want about now", label, age)
		}
		// Contracts §21.15: append_only stays in the JSON but is always
		// false from a box with the delete hold (deletes go to the
		// holding area); the hold is described by the partner's "hold"
		// object instead.
		if theirs.AppendOnly {
			t.Errorf("%s: append_only true, want false (deletes go to the hold)", label)
		}
		if h, ok := from.rawPartner(to.name)["hold"].(map[string]any); !ok || h["here"] == nil || h["there"] == nil {
			t.Errorf("%s: friend has no hold object with here and there: %v", label, from.rawPartner(to.name)["hold"])
		}
	}

	pAB := a.partner(b.name)
	check("A->B", a, b, pAB.RepoURL, offeredByB, 41)
	pBA := b.partner(a.name)
	check("B->A", b, a, pBA.RepoURL, offeredByA, 42)

	// Both directions at once in one box: each side now has both views.
	for _, bx := range []*box{a, b} {
		other := a
		if bx == a {
			other = b
		}
		p := bx.rawPartner(other.name)
		if len(view(p, "my_data").Repos) != 1 || len(view(p, "their_data").Repos) != 1 {
			t.Errorf("%s: missing one direction: %v", bx.name, p)
		}
	}

	// B goes away: A keeps showing its last report of B, marked stale
	// once it is older than StatusStale (15 s here).
	before := view(a.rawPartner(b.name), "my_data")
	b.stop()
	waitFor(t, 60*time.Second, "A's report from B turns stale", func() string {
		v := view(a.rawPartner(b.name), "my_data")
		switch {
		case !v.Stale:
			return "not stale yet"
		case len(v.Repos) != 1 || v.Used != before.Used || v.Quota != offeredByB:
			return "the stale report lost its data: " + dump(v.Raw)
		case v.FetchedAt.After(before.FetchedAt.Add(5 * time.Second)):
			// (One poll may land between the read above and the stop.)
			return "fetched_at moved on without B: " + dump(v.Raw)
		}
		return ""
	})
}
