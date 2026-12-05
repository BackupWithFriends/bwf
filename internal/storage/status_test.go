package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRepoStatus: Status reports the ledger's numbers, whether a config
// exists, and the newest file in snapshots/ (plan §8.2), and follows new
// snapshots and deletions.
func TestRepoStatus(t *testing.T) {
	s, dir := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 20})

	// defaultStatus is the default repository's entry; with no sets it is
	// the only one, and its counts are the area's.
	defaultStatus := func() Status {
		t.Helper()
		as := r.Status()
		if len(as.Repositories) != 1 || as.Repositories[0].ID != DefaultRepoID ||
			as.UsedBytes != as.Repositories[0].UsedBytes || as.Files != as.Repositories[0].Files {
			t.Fatalf("area status %+v", as)
		}
		return as.Repositories[0]
	}
	st := defaultStatus()
	if st.Initialized || !st.LastSnapshotAt.IsZero() || st.UsedBytes != 0 || st.Files != 0 ||
		st.QuotaBytes != 1<<20 || st.MaxFiles != MaxFiles(1<<20) || !st.AppendOnly {
		t.Fatalf("empty repository: %+v", st)
	}

	initRepo(t, s, addrA)
	if w := do(t, s, addrA, "POST", "/config", []byte("config"), 0); w.Code != 200 {
		t.Fatalf("config: %d", w.Code)
	}
	snap1, name1 := object("snapshot one", 300)
	if w := do(t, s, addrA, "POST", "/snapshots/"+name1, snap1, 0); w.Code != 200 {
		t.Fatalf("snapshot: %d %s", w.Code, w.Body)
	}
	p1 := filepath.Join(dir, idA, "snapshots", name1)
	t1 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p1, t1, t1); err != nil {
		t.Fatal(err)
	}
	// A temporary upload file never counts.
	tmp := filepath.Join(dir, idA, "snapshots", name1+uploadTempMarker+"123")
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	os.Chtimes(tmp, future, future)
	// Changing a file's time does not change the directory, so expire the
	// cache explicitly by making the directory look changed.
	touchDir(t, filepath.Join(dir, idA, "snapshots"))

	st = defaultStatus()
	if !st.Initialized || !st.LastSnapshotAt.Equal(t1) || st.Files != 2 || st.UsedBytes != 2*AllocUnit {
		t.Fatalf("after config and one snapshot: %+v (want last snapshot %v)", st, t1)
	}

	// A newer snapshot is seen at once (the directory changed).
	snap2, name2 := object("snapshot two", 300)
	if w := do(t, s, addrA, "POST", "/snapshots/"+name2, snap2, 0); w.Code != 200 {
		t.Fatalf("snapshot 2: %d", w.Code)
	}
	st = defaultStatus()
	if !st.LastSnapshotAt.After(t1) || time.Since(st.LastSnapshotAt) > time.Minute {
		t.Fatalf("second snapshot not seen: %v", st.LastSnapshotAt)
	}

	// The config disappears (by hand, or a prune window delete): not
	// initialised any more.
	if err := os.Remove(filepath.Join(dir, idA, "config")); err != nil {
		t.Fatal(err)
	}
	if defaultStatus().Initialized {
		t.Fatal("still initialised without a config")
	}
}

// TestSnapshotCacheUsesDirectoryTime: an unchanged snapshots/ directory is
// not listed again until snapshotRecheck has passed.
func TestSnapshotCacheUsesDirectoryTime(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(f, t1, t1)
	var c snapshotCache
	now := time.Now()
	if got := c.newestIn(dir, now); !got.Equal(t1) {
		t.Fatalf("first listing %v", got)
	}
	// The file's time changes but the directory's does not: cached.
	t2 := t1.Add(time.Hour)
	os.Chtimes(f, t2, t2)
	if got := c.newestIn(dir, now.Add(time.Second)); !got.Equal(t1) {
		t.Fatalf("cached listing %v, want %v", got, t1)
	}
	// After snapshotRecheck it lists again.
	if got := c.newestIn(dir, now.Add(snapshotRecheck+time.Second)); !got.Equal(t2) {
		t.Fatalf("relisted %v, want %v", got, t2)
	}
	// No directory: zero.
	if got := c.newestIn(filepath.Join(dir, "none"), now); !got.IsZero() {
		t.Fatalf("missing directory: %v", got)
	}
}

// touchDir moves a directory's modification time forward by a second.
func touchDir(t *testing.T, dir string) {
	t.Helper()
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := fi.ModTime().Add(time.Second)
	if err := os.Chtimes(dir, m, m); err != nil {
		t.Fatal(err)
	}
}
