package storage

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeClock is a settable clock for the hold tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

const day = 24 * time.Hour

// holdArea makes a service with one partner area whose clock is clk and
// whose hold rule is rule; it records OnHold calls in *held.
func holdArea(t *testing.T, clk *fakeClock, rule HoldRule, quota uint64, held *[]string) (*Service, *Repo, string) {
	t.Helper()
	s, dir := newService(t)
	var mu sync.Mutex
	r, err := s.Add(context.Background(), idA, addrA, Policy{QuotaBytes: quota}, rule, Hooks{
		Now: clk.Now,
		OnHold: func(repo, object string) {
			mu.Lock()
			defer mu.Unlock()
			if held != nil {
				*held = append(*held, repo+":"+object)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	initRepo(t, s, addrA)
	if w := do(t, s, addrA, "POST", "/config", []byte("cfg"), 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	return s, r, filepath.Join(dir, idA)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestDeleteMovesToHold: a delete moves the object into the hold (not
// served, still counted), config is never deleted, locks go at once, a
// repeated delete is a no-op (contracts §21.4.2-§21.4.5).
func TestDeleteMovesToHold(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	var held []string
	s, r, area := holdArea(t, clk, HoldRule{Hold: 30 * day}, 1<<24, &held)
	_, data := upload(t, s, addrA, "", "data", "d", 300)
	_, snap := upload(t, s, addrA, "", "snapshots", "s", 300)
	_, lock := upload(t, s, addrA, "", "locks", "l", 10)
	usedBefore, filesBefore := r.ledger.usage()

	for _, p := range []string{"/data/" + data, "/snapshots/" + snap} {
		if w := do(t, s, addrA, "DELETE", p, nil, 0); w.Code != 200 {
			t.Fatalf("DELETE %s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := do(t, s, addrA, "DELETE", "/config", nil, 0); w.Code != http.StatusForbidden ||
		w.Body.String() != "bwf: a repository config is never deleted\n" {
		t.Fatalf("DELETE /config: %d %q", w.Code, w.Body)
	}
	if w := do(t, s, addrA, "DELETE", "/locks/"+lock, nil, 0); w.Code != 200 {
		t.Fatalf("DELETE of a lock: %d", w.Code)
	}
	if exists(filepath.Join(area, "locks", lock)) || exists(filepath.Join(area, HoldDir, DefaultRepoID, "locks")) {
		t.Fatal("a lock went to the hold or stayed")
	}
	if !exists(filepath.Join(area, "config")) {
		t.Fatal("config deleted")
	}
	if got := list(t, s, addrA, "snapshots"); len(got) != 0 {
		t.Fatalf("held snapshot still served: %v", got)
	}
	if w := do(t, s, addrA, "GET", "/data/"+data, nil, 0); w.Code != http.StatusNotFound {
		t.Fatalf("held data readable: %d", w.Code)
	}
	hp := filepath.Join(area, HoldDir, DefaultRepoID, "data", data[:2], data)
	fi, err := os.Stat(hp)
	if err != nil || !fi.ModTime().Equal(clk.Now()) {
		t.Fatalf("held file %v, time %v", err, fi)
	}
	if !exists(filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", snap)) {
		t.Fatal("snapshot not held")
	}
	// The quota still counts the held files; only the lock left.
	used, files := r.ledger.usage()
	if used != usedBefore-AllocUnit || files != filesBefore-1 {
		t.Fatalf("after the deletes: %d bytes in %d files, before %d in %d", used, files, usedBefore, filesBefore)
	}
	as := r.Status()
	if as.HeldFiles != 2 || as.HeldBytes != 2*AllocUnit || as.MovedSnapshots != 1 || as.MovedBytes != 2*AllocUnit ||
		!as.OldestHeldAt.Equal(clk.Now()) || !as.NextPurgeAt.Equal(clk.Now().Add(30*day)) {
		t.Fatalf("area status %+v", as)
	}
	if st := as.Repositories[0]; st.HeldFiles != 2 || st.Files != 1 || st.AppendOnly {
		t.Fatalf("repository status %+v", st)
	}
	if len(held) != 2 || held[0] != "default:data/"+data || held[1] != "default:snapshots/"+snap {
		t.Fatalf("OnHold calls %v", held)
	}
	// A repeated delete is a no-op and calls nothing.
	if w := do(t, s, addrA, "DELETE", "/data/"+data, nil, 0); w.Code != 200 || len(held) != 2 {
		t.Fatalf("repeated delete: %d, %v", w.Code, held)
	}
	// A restart counts the held files the same.
	used2, files2 := r.ledger.usage()
	if c, err := scanArea(context.Background(), area, nil, false, nil); err != nil || c.total.used != used2 || c.total.files != files2 ||
		c.held[DefaultRepoID].files != 2 {
		t.Fatalf("walk %+v %v vs ledger %d/%d", c, err, used2, files2)
	}
}

// TestRefuseDeletes: the test hook plays an older box.
func TestRefuseDeletes(t *testing.T) {
	s, _ := newService(t)
	mustAddP := func() *Repo {
		r, err := s.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 20, RefuseDeletes: true}, HoldRule{}, Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := mustAddP()
	initRepo(t, s, addrA)
	_, data := upload(t, s, addrA, "", "data", "d", 300)
	_, lock := upload(t, s, addrA, "", "locks", "l", 10)
	if w := do(t, s, addrA, "DELETE", "/data/"+data, nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := do(t, s, addrA, "DELETE", "/locks/"+lock, nil, 0); w.Code != 200 {
		t.Fatalf("lock delete: %d", w.Code)
	}
	if !r.Status().Repositories[0].AppendOnly {
		t.Fatal("not reported append-only")
	}
}

// TestPurgeTiming: a held file goes exactly when its hold has passed;
// freeze blocks it; until approved waits for an approval; a hold below
// MinPurgeHold purges nothing (contracts §21.5.1).
func TestPurgeTiming(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	rule := HoldRule{Hold: 7 * day, NotBefore: start.Add(-day)}
	s, r, area := holdArea(t, clk, rule, 1<<24, nil)
	_, a := upload(t, s, addrA, "", "data", "a", 300)
	_, b := upload(t, s, addrA, "", "snapshots", "b", 300)
	do(t, s, addrA, "DELETE", "/data/"+a, nil, 0)
	clk.Advance(time.Hour)
	do(t, s, addrA, "DELETE", "/snapshots/"+b, nil, 0)
	ha := filepath.Join(area, HoldDir, DefaultRepoID, "data", a[:2], a)
	hb := filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", b)
	used0 := r.UsedBytes()
	ctx := context.Background()

	purge := func(at time.Time) PurgeResult {
		t.Helper()
		res, err := r.Purge(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := purge(start.Add(7*day - time.Second)); res.Purged != 0 || !res.NextPurgeAt.Equal(start.Add(7*day)) {
		t.Fatalf("a second early: %+v", res)
	}
	// Frozen: nothing, at any time.
	r.SetHoldRule(HoldRule{Hold: 7 * day, Frozen: true, NotBefore: rule.NotBefore})
	if res := purge(start.Add(400 * day)); res.Purged != 0 || !res.NextPurgeAt.IsZero() {
		t.Fatalf("frozen: %+v", res)
	}
	if r.Status().NextPurgeAt != (time.Time{}) {
		t.Fatal("frozen area reports a next purge")
	}
	// Below MinPurgeHold: nothing, approvals included.
	r.SetHoldRule(HoldRule{Hold: time.Hour, ApprovedThrough: start.Add(10 * day)})
	if res := purge(start.Add(400 * day)); res.Purged != 0 {
		t.Fatalf("zero rule purged: %+v", res)
	}
	// Until approved: time alone does nothing; an approval releases what
	// was held at or before it.
	r.SetHoldRule(HoldRule{UntilApproved: true, NotBefore: rule.NotBefore})
	if res := purge(start.Add(400 * day)); res.Purged != 0 {
		t.Fatalf("until approved, no approval: %+v", res)
	}
	r.SetHoldRule(HoldRule{UntilApproved: true, ApprovedThrough: start.Add(time.Minute), NotBefore: rule.NotBefore})
	if res := purge(start.Add(2 * time.Minute)); res.Purged != 1 || exists(ha) || !exists(hb) {
		t.Fatalf("approval through the first delete: %+v", res)
	}
	if r.UsedBytes() != used0-AllocUnit {
		t.Fatalf("used %d, want %d", r.UsedBytes(), used0-AllocUnit)
	}
	// Back to seven days: b goes at exactly its time.
	r.SetHoldRule(rule)
	if res := purge(start.Add(time.Hour + 7*day - time.Nanosecond)); res.Purged != 0 {
		t.Fatalf("b early: %+v", res)
	}
	if res := purge(start.Add(time.Hour + 7*day)); res.Purged != 1 || exists(hb) || !res.NextPurgeAt.IsZero() {
		t.Fatalf("b on time: %+v", res)
	}
	if used, files := r.ledger.heldTotal(); used != 0 || files != 0 {
		t.Fatalf("held after purging all: %d/%d", used, files)
	}
	// The repository's hold directory stays (the slot release needs it).
	if !exists(filepath.Join(area, HoldDir, DefaultRepoID)) {
		t.Fatal("default hold directory removed")
	}
}

// TestPurgeClockFloor: a held time before the pairing existed restarts
// the hold instead of purging (contracts §21.4.4).
func TestPurgeClockFloor(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: time.Unix(0, 0)} // the box's clock started at 1970
	s, r, area := holdArea(t, clk, HoldRule{Hold: 7 * day, NotBefore: start}, 1<<24, nil)
	_, a := upload(t, s, addrA, "", "data", "a", 300)
	do(t, s, addrA, "DELETE", "/data/"+a, nil, 0)
	res, err := r.Purge(context.Background(), start.Add(time.Hour))
	if err != nil || res.Purged != 0 || res.FloorReset != 1 || !res.NextPurgeAt.Equal(start.Add(time.Hour+7*day)) {
		t.Fatalf("%+v %v", res, err)
	}
	if fi, _ := os.Stat(filepath.Join(area, HoldDir, DefaultRepoID, "data", a[:2], a)); !fi.ModTime().Equal(start.Add(time.Hour)) {
		t.Fatalf("time %v", fi.ModTime())
	}
}

// TestReuploadFromHold: an upload of a held object is accepted and drops
// the held copy (contracts §21.4.6); a refused upload keeps it.
func TestReuploadFromHold(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	s, r, area := holdArea(t, clk, HoldRule{Hold: 30 * day}, 1<<24, nil)
	body, a := object("a", 300)
	do(t, s, addrA, "POST", "/data/"+a, body, 0)
	used0, files0 := r.ledger.usage()
	do(t, s, addrA, "DELETE", "/data/"+a, nil, 0)
	ha := filepath.Join(area, HoldDir, DefaultRepoID, "data", a[:2], a)
	// A body that does not match the name: rest-server refuses it, the
	// held copy stays.
	if w := do(t, s, addrA, "POST", "/data/"+a, []byte("not the object"), 0); w.Code == 200 {
		t.Fatal("a wrong body was accepted")
	}
	if !exists(ha) {
		t.Fatal("a refused upload dropped the held copy")
	}
	if w := do(t, s, addrA, "POST", "/data/"+a, body, 0); w.Code != 200 {
		t.Fatalf("re-upload: %d %s", w.Code, w.Body)
	}
	if exists(ha) {
		t.Fatal("held copy kept after the re-upload")
	}
	if used, files := r.ledger.usage(); used != used0 || files != files0 {
		t.Fatalf("after the re-upload %d/%d, want %d/%d", used, files, used0, files0)
	}
	if h, n := r.ledger.heldUsage(DefaultRepoID); h != 0 || n != 0 {
		t.Fatalf("held %d/%d", h, n)
	}
}

// TestHeldFilesCountAgainstQuota: a full area stays full after deletes
// until the purge (product-model §5).
func TestHeldFilesCountAgainstQuota(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	s, r, _ := holdArea(t, clk, HoldRule{Hold: 7 * day}, 4*AllocUnit, nil)
	// config (1 unit) + 3 objects = 4 units: full.
	var names []string
	for _, seed := range []string{"a", "b", "c"} {
		_, n := upload(t, s, addrA, "", "data", seed, 300)
		names = append(names, n)
	}
	b, n := object("x", 300)
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("over quota: %d", w.Code)
	}
	do(t, s, addrA, "DELETE", "/data/"+names[0], nil, 0)
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("a held file freed its space: %d", w.Code)
	}
	clk.Advance(7 * day)
	if res, err := r.Purge(context.Background(), clk.Now()); err != nil || res.Purged != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != 200 {
		t.Fatalf("after the purge: %d", w.Code)
	}
}

// TestPendingRecoveredAtAdd: a move cut off by a crash is finished at the
// next start with that start's time (a hold only gets longer).
func TestPendingRecoveredAtAdd(t *testing.T) {
	s, dir := newService(t)
	area := filepath.Join(dir, idA)
	id := sid(1) + sid(1)
	p := filepath.Join(area, HoldDir, DefaultRepoID, "keys", id+pendingSuffix)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(p, old, old)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	r, err := s.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 20}, HoldRule{}, Hooks{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(area, HoldDir, DefaultRepoID, "keys", id))
	if err != nil || !fi.ModTime().Equal(now) || exists(p) {
		t.Fatalf("recovered %v %v", fi, err)
	}
	if st := r.Status(); st.HeldFiles != 1 || st.Files != 1 {
		t.Fatalf("status %+v", st)
	}
}

// TestPutBack: only while frozen; an intact file goes back, a damaged one
// stays, one that is served again is dropped (contracts §21.5.4).
func TestPutBack(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	floor := start.Add(-10 * day)
	s, r, area := holdArea(t, clk, HoldRule{Hold: 7 * day, NotBefore: floor}, 1<<24, nil)
	var names []string
	for _, seed := range []string{"a", "b", "c"} {
		_, n := upload(t, s, addrA, "", "snapshots", seed, 300)
		names = append(names, n)
		do(t, s, addrA, "DELETE", "/snapshots/"+n, nil, 0)
	}
	used0, files0 := r.ledger.usage()
	ctx := context.Background()
	if _, err := r.PutBack(ctx, nil); !errors.Is(err, ErrNotFrozen) {
		t.Fatalf("not frozen: %v", err)
	}
	r.SetHoldRule(HoldRule{Hold: 7 * day, NotBefore: floor, Frozen: true})
	// Damage b; upload c again.
	hb := filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", names[1])
	os.WriteFile(hb, []byte("damaged"), 0o600)
	bodyC, _ := object("c", 300)
	if w := do(t, s, addrA, "POST", "/snapshots/"+names[2], bodyC, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	res, err := r.PutBack(ctx, []string{DefaultRepoID, "ffffffffffffffffffffffffffffffff"})
	if err != nil || res.PutBack != 1 || res.Damaged != 1 || res.Remaining != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	got := list(t, s, addrA, "snapshots")
	if len(got) != 2 {
		t.Fatalf("served snapshots %v", got)
	}
	fi, _ := os.Stat(filepath.Join(area, "snapshots", names[0]))
	if !fi.ModTime().Equal(floor) {
		t.Fatalf("put back with time %v, want the floor %v", fi.ModTime(), floor)
	}
	if !exists(hb) {
		t.Fatal("damaged file not kept")
	}
	// Held: only the damaged b (it was 1 unit, now 1 unit "damaged").
	if h, n := r.ledger.heldUsage(DefaultRepoID); n != 1 || h != AllocUnit {
		t.Fatalf("held %d/%d", h, n)
	}
	if used, files := r.ledger.usage(); used != used0 || files != files0 {
		t.Fatalf("total %d/%d, want %d/%d", used, files, used0, files0)
	}
}

// TestSlotRelease: a set whose files were all deleted and purged releases
// its slot; one with a held file, or never deleted, does not (contracts
// §21.6.1). A restart releases one the purge left behind.
func TestSlotRelease(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	s, r, area := holdArea(t, clk, HoldRule{Hold: 7 * day}, 1<<24, nil)
	gone, kept := sid(1), sid(2)
	for _, set := range []string{gone, kept} {
		initSet(t, s, addrA, set)
		do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("c"), 0)
	}
	var objs []string
	for _, typ := range []string{"keys", "data", "index", "snapshots"} {
		_, n := upload(t, s, addrA, "/sets/"+gone, typ, typ, 200)
		objs = append(objs, typ+"/"+n)
		upload(t, s, addrA, "/sets/"+kept, typ, typ+"k", 200)
	}
	_, lock := upload(t, s, addrA, "/sets/"+gone, "locks", "lock", 10)
	// Keep one object: no release.
	for _, o := range objs[1:] {
		do(t, s, addrA, "DELETE", "/sets/"+gone+"/"+o, nil, 0)
	}
	clk.Advance(8 * day)
	if res, err := r.Purge(context.Background(), clk.Now()); err != nil || len(res.Released) != 0 {
		t.Fatalf("released with a key served: %+v %v", res, err)
	}
	// Delete the last; while it is held: no release.
	do(t, s, addrA, "DELETE", "/sets/"+gone+"/"+objs[0], nil, 0)
	if res, err := r.Purge(context.Background(), clk.Now()); err != nil || len(res.Released) != 0 {
		t.Fatalf("released while held: %+v %v", res, err)
	}
	clk.Advance(8 * day)
	used0, files0 := r.ledger.usage()
	res, err := r.Purge(context.Background(), clk.Now())
	if err != nil || len(res.Released) != 1 || res.Released[0] != gone {
		t.Fatalf("%+v %v", res, err)
	}
	if exists(filepath.Join(area, SetsDir, gone)) || exists(filepath.Join(area, HoldDir, gone)) {
		t.Fatal("released set's directories remain")
	}
	if ids := r.SetIDs(); len(ids) != 1 || ids[0] != kept {
		t.Fatalf("sets %v", ids)
	}
	// config + lock left with it (2 units, 2 files) and the purged key.
	if used, files := r.ledger.usage(); used != used0-3*AllocUnit || files != files0-3 {
		t.Fatalf("total %d/%d, before %d/%d", used, files, used0, files0)
	}
	_ = lock
	if c, err := scanArea(context.Background(), area, r.SetIDs(), false, nil); err != nil ||
		c.total.used != int64(r.UsedBytes()) {
		t.Fatalf("walk %+v vs ledger %d", c, r.UsedBytes())
	}
	if w := do(t, s, addrA, "GET", "/sets/"+gone+"/config", nil, 0); w.Code == 200 {
		t.Fatal("released set still served")
	}
}

// TestSlotReleaseAtStartAndFindSetsYields: a set dir with no files but a
// held file is kept at start; one with an empty hold dir is released.
func TestSlotReleaseAtStartAndFindSetsYields(t *testing.T) {
	s, dir := newService(t)
	area := filepath.Join(dir, idA)
	withHeld, released := sid(1), sid(2)
	for _, set := range []string{withHeld, released} {
		os.MkdirAll(filepath.Join(area, SetsDir, set, "data"), 0o700)
		os.MkdirAll(filepath.Join(area, HoldDir, set, "data"), 0o700)
	}
	os.WriteFile(filepath.Join(area, SetsDir, withHeld, "config"), []byte("c"), 0o600)
	os.WriteFile(filepath.Join(area, SetsDir, released, "config"), []byte("c"), 0o600)
	key := sid(3) + sid(3)
	os.MkdirAll(filepath.Join(area, HoldDir, withHeld, "keys"), 0o700)
	os.WriteFile(filepath.Join(area, HoldDir, withHeld, "keys", key), []byte("k"), 0o600)
	r, err := s.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 20}, HoldRule{}, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := r.SetIDs(); len(ids) != 1 || ids[0] != withHeld {
		t.Fatalf("sets %v", ids)
	}
	if exists(filepath.Join(area, SetsDir, released)) {
		t.Fatal("releasable set kept")
	}
	// An empty set dir (no config) with a held file is not deleted.
	os.Remove(filepath.Join(area, SetsDir, withHeld, "config"))
	s2, _ := New(dir, nil)
	defer s2.Close()
	s.Remove(idA)
	r2, err := s2.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 20}, HoldRule{}, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := r2.SetIDs(); len(ids) != 1 {
		t.Fatalf("set with a held file removed at start: %v", ids)
	}
}

// TestBurstWindow: moves count within the window and drop out after it,
// and survive a restart (rebuilt from the held files' times).
func TestBurstWindow(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	s, r, _ := holdArea(t, clk, HoldRule{Hold: 30 * day, Window: day}, 1<<24, nil)
	for _, seed := range []string{"a", "b", "c"} {
		_, n := upload(t, s, addrA, "", "snapshots", seed, 300)
		do(t, s, addrA, "DELETE", "/snapshots/"+n, nil, 0)
		clk.Advance(time.Hour)
	}
	if as := r.Status(); as.MovedSnapshots != 3 || as.MovedBytes != 3*AllocUnit {
		t.Fatalf("%+v", as)
	}
	// Restart (a new service on the same directory): the same.
	dir := filepath.Dir(r.dir)
	s.Remove(idA)
	s2, _ := New(dir, nil)
	defer s2.Close()
	r2, err := s2.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24}, HoldRule{Hold: 30 * day, Window: day}, Hooks{Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if as := r2.Status(); as.MovedSnapshots != 3 || as.HeldFiles != 3 {
		t.Fatalf("after a restart %+v", as)
	}
	clk.Advance(day)
	if as := r2.Status(); as.MovedSnapshots != 0 || as.MovedBytes != 0 || as.HeldFiles != 3 {
		t.Fatalf("after the window %+v", as)
	}
}

// TestDeleteRacesReupload: concurrent deletes and re-uploads of one id
// never lose both copies and keep the ledger exact.
func TestDeleteRacesReupload(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	s, r, area := holdArea(t, clk, HoldRule{Hold: 30 * day}, 1<<26, nil)
	body, n := object("race", 3000)
	do(t, s, addrA, "POST", "/data/"+n, body, 0)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				do(t, s, addrA, "DELETE", "/data/"+n, nil, 0)
			} else {
				do(t, s, addrA, "POST", "/data/"+n, body, 0)
			}
		}()
	}
	wg.Wait()
	served := exists(filepath.Join(area, "data", n[:2], n))
	held := exists(filepath.Join(area, HoldDir, DefaultRepoID, "data", n[:2], n))
	if !served && !held {
		t.Fatal("both copies lost")
	}
	c, err := scanArea(context.Background(), area, r.SetIDs(), false, nil)
	used, files := r.ledger.usage()
	if err != nil || c.total.used != used || c.total.files != files {
		t.Fatalf("walk %+v vs ledger %d/%d", c, used, files)
	}
	hu, hf := r.ledger.heldUsage(DefaultRepoID)
	if hc := c.held[DefaultRepoID]; hc.used != hu || hc.files != hf {
		t.Fatalf("held walk %+v vs ledger %d/%d", hc, hu, hf)
	}
}
