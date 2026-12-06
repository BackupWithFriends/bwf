package storage

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests of the owner follow-ups after M7 (contracts §23.2.6, §23.3.4,
// §23.5).

// TestPurgeHeld: the storing owner's removal takes exactly the files held
// at or before through, whatever the rule says (frozen, until approved, a
// 365-day hold, the clock floor); .pending files stay; the ledger is
// exact; no slot is released while frozen.
func TestPurgeHeld(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	floor := start.Add(-time.Hour)
	rule := HoldRule{Hold: 365 * day, NotBefore: floor}
	s, r, area := holdArea(t, clk, rule, 1<<24, nil)

	// A set whose only object is deleted: its slot would be released
	// once the hold is empty, but not while frozen.
	set := sid(3)
	initSet(t, s, addrA, set)
	do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("c"), 0)
	_, sn := upload(t, s, addrA, "/sets/"+set, "snapshots", "s", 200)
	do(t, s, addrA, "DELETE", "/sets/"+set+"/snapshots/"+sn, nil, 0)

	var early []string
	for _, seed := range []string{"a", "b"} {
		_, n := upload(t, s, addrA, "", "data", seed, 5000)
		do(t, s, addrA, "DELETE", "/data/"+n, nil, 0)
		early = append(early, filepath.Join(area, HoldDir, DefaultRepoID, "data", n[:2], n))
	}
	// One held file with a time before the clock floor (a clock that
	// was wrong): PurgeHeld does not reset it, it removes it.
	_, k := upload(t, s, addrA, "", "keys", "k", 100)
	do(t, s, addrA, "DELETE", "/keys/"+k, nil, 0)
	hk := filepath.Join(area, HoldDir, DefaultRepoID, "keys", k)
	old := floor.Add(-day)
	// A move cut off by a crash: left for the recovery at the next Add.
	pending := filepath.Join(area, HoldDir, DefaultRepoID, "keys", strings.Repeat("e", 64)+pendingSuffix)
	if err := os.WriteFile(pending, []byte("p"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(pending, old, old)

	through := clk.Now()
	clk.Advance(time.Hour)
	_, late := upload(t, s, addrA, "", "snapshots", "late", 300)
	do(t, s, addrA, "DELETE", "/snapshots/"+late, nil, 0)
	hl := filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", late)

	for _, frozen := range []HoldRule{
		{UntilApproved: true, Frozen: true, NotBefore: floor},
		{Hold: 365 * day, Frozen: true, NotBefore: floor},
	} {
		r.SetHoldRule(frozen)
		// The rule purges nothing...
		if res, err := r.Purge(context.Background(), clk.Now().Add(400*day)); err != nil || res.Purged != 0 {
			t.Fatalf("rule purge while frozen: %+v %v", res, err)
		}
	}
	// (After the rule's passes, which would reset this time to now.)
	if err := os.Chtimes(hk, old, old); err != nil {
		t.Fatal(err)
	}
	before := r.Status()
	res, err := r.PurgeHeld(context.Background(), through)
	if err != nil {
		t.Fatal(err)
	}
	// ...the owner's removal takes the four files held at or before
	// through (two data packs, the key, the set's snapshot).
	if res.Purged != 4 || len(res.Released) != 0 || !res.NextPurgeAt.IsZero() {
		filepath.Walk(filepath.Join(area, HoldDir), func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() {
				t.Logf("held: %s %v", p, fi.ModTime())
			}
			return nil
		})
		t.Fatalf("PurgeHeld: %+v", res)
	}
	for _, p := range append(early, hk) {
		if exists(p) {
			t.Errorf("%s was not removed", p)
		}
	}
	if !exists(hl) || !exists(pending) {
		t.Fatal("a file held after through, or a .pending file, was removed")
	}
	if !exists(filepath.Join(area, SetsDir, set, "config")) {
		t.Fatal("a set was released while frozen")
	}
	after := r.Status()
	if after.HeldFiles != 1 || before.HeldFiles != 5 || after.Files != before.Files-4 {
		t.Fatalf("held files %d -> %d, files %d -> %d", before.HeldFiles, after.HeldFiles, before.Files, after.Files)
	}
	// The ledger is exact: a restart (which measures the disk again)
	// finds the same usage. The .pending file is finished then.
	dir := filepath.Dir(r.dir)
	s.Remove(idA)
	os.Remove(pending)
	s2, _ := New(dir, nil)
	defer s2.Close()
	r2, err := s2.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24}, HoldRule{Hold: 365 * day, Frozen: true}, Hooks{Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if again := r2.Status(); again.UsedBytes != after.UsedBytes || again.Files != after.Files || again.HeldFiles != after.HeldFiles {
		t.Fatalf("ledger %+v, measured %+v", after, again)
	}
	// Once the freeze ends, the release check frees the empty set.
	r2.SetHoldRule(HoldRule{Hold: 365 * day})
	if res, err := r2.Purge(context.Background(), clk.Now()); err != nil || len(res.Released) != 1 || res.Released[0] != set {
		t.Fatalf("after the freeze: %+v %v", res, err)
	}
}

// TestSetLimitPolicy: Policy.MaxSets gates creation only (contracts
// §23.5.3): the area creates sets while it has fewer, a change applies at
// once, lowering it keeps every set served, and the 403 names N.
func TestSetLimitPolicy(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{QuotaBytes: 1 << 24, MaxSets: 3})
	create := func(i int) *http.Response {
		w := do(t, s, addrA, "POST", "/sets/"+sid(i)+"/?create=true", nil, 0)
		return w.Result()
	}
	refused := func(i, n int) {
		t.Helper()
		w := do(t, s, addrA, "POST", "/sets/"+sid(i)+"/?create=true", nil, 0)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "already stores "+itoa(n)+" backup sets for you, the most it accepts") {
			t.Fatalf("set %d: %d %q", i, w.Code, w.Body)
		}
	}
	for i := range 3 {
		if c := create(i).StatusCode; c != 200 || do(t, s, addrA, "POST", "/sets/"+sid(i)+"/config", []byte("c"), 0).Code != 200 {
			t.Fatalf("set %d: %d", i, c)
		}
	}
	refused(3, 3)
	r.SetPolicy(Policy{QuotaBytes: 1 << 24, MaxSets: 5})
	for i := 3; i < 5; i++ {
		if c := create(i).StatusCode; c != 200 || do(t, s, addrA, "POST", "/sets/"+sid(i)+"/config", []byte("c"), 0).Code != 200 {
			t.Fatalf("set %d after raising: %d", i, c)
		}
	}
	refused(5, 5)
	// Lowering keeps every set served and refuses the next.
	r.SetPolicy(Policy{QuotaBytes: 1 << 24, MaxSets: 2})
	if n := len(r.SetIDs()); n != 5 {
		t.Fatalf("%d sets served after lowering", n)
	}
	if code, _ := upload(t, s, addrA, "/sets/"+sid(4), "data", "x", 10); code != 200 {
		t.Fatalf("upload to a set above the limit: %d", code)
	}
	refused(5, 2)
	// Add serves them all too.
	dir := filepath.Dir(r.dir)
	s.Remove(idA)
	s2, _ := New(dir, nil)
	defer s2.Close()
	r2, err := s2.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24, MaxSets: 2}, HoldRule{}, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(r2.SetIDs()); n != 5 {
		t.Fatalf("%d sets served after a restart below the limit", n)
	}
	if as := r2.Status(); len(as.Repositories) != 6 {
		t.Fatalf("status lists %d repositories", len(as.Repositories))
	}
}

// TestSetLimitCeiling: no area creates more than MaxSetsCeiling sets,
// whatever its MaxSets (lowered here, contracts §23.14).
func TestSetLimitCeiling(t *testing.T) {
	old := MaxSetsCeiling
	MaxSetsCeiling = 4
	t.Cleanup(func() { MaxSetsCeiling = old })
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{QuotaBytes: 1 << 24, MaxSets: 10})
	for i := range 4 {
		initSet(t, s, addrA, sid(i))
	}
	if w := do(t, s, addrA, "POST", "/sets/"+sid(9)+"/?create=true", nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("beyond the ceiling: %d", w.Code)
	}
	if n := len(r.SetIDs()); n != 4 {
		t.Fatalf("%d sets", n)
	}
}

// TestWeekWindow: the week window counts bytes, per repository and for
// the area, and is rebuilt at Add (contracts §23.3.4).
func TestWeekWindow(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	rule := HoldRule{Hold: 30 * day, Window: day, WeekWindow: 7 * day}
	s, r, _ := holdArea(t, clk, rule, 1<<24, nil)
	set := sid(5)
	initSet(t, s, addrA, set)
	del := func(prefix, typ, seed string, size int) {
		_, n := upload(t, s, addrA, prefix, typ, seed, size)
		do(t, s, addrA, "DELETE", prefix+"/"+typ+"/"+n, nil, 0)
	}
	del("", "data", "a", 5000) // 2 units
	del("", "snapshots", "b", 10)
	clk.Advance(2 * day)
	del("/sets/"+set, "data", "c", 10)
	as := r.Status()
	if as.MovedBytes != AllocUnit || as.WeekMovedBytes != 4*AllocUnit {
		t.Fatalf("24 h %d, week %d", as.MovedBytes, as.WeekMovedBytes)
	}
	byID := map[string]Status{}
	for _, st := range as.Repositories {
		byID[st.ID] = st
	}
	if byID[DefaultRepoID].WeekMovedBytes != 3*AllocUnit || byID[set].WeekMovedBytes != AllocUnit || byID[DefaultRepoID].MovedBytes != 0 {
		t.Fatalf("per repository %+v %+v", byID[DefaultRepoID], byID[set])
	}
	// Rebuilt at Add.
	dir := filepath.Dir(r.dir)
	s.Remove(idA)
	s2, _ := New(dir, nil)
	defer s2.Close()
	r2, err := s2.Add(context.Background(), idA, addrA, Policy{QuotaBytes: 1 << 24}, rule, Hooks{Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if as := r2.Status(); as.WeekMovedBytes != 4*AllocUnit || as.MovedBytes != AllocUnit {
		t.Fatalf("after a restart: 24 h %d, week %d", as.MovedBytes, as.WeekMovedBytes)
	}
	// Past the week of the first deletes only the set's remains.
	clk.Advance(5*day + time.Hour)
	if as := r2.Status(); as.WeekMovedBytes != AllocUnit {
		t.Fatalf("after a week: %d", as.WeekMovedBytes)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// TestPurgeCountsApprovals: a rule-based Purge counts, in ByApproval,
// the files it removed only because of ApprovedThrough (contracts
// §23.2.2): "until approved", or before their hold period ended. Files
// due by the period alone, and PurgeHeld, count nothing there.
func TestPurgeCountsApprovals(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	floor := start.Add(-day)
	s, r, _ := holdArea(t, clk, HoldRule{Hold: 7 * day, NotBefore: floor}, 1<<24, nil)
	var names []string
	for i, seed := range []string{"a", "b", "c", "d"} {
		_, n := upload(t, s, addrA, "", "data", seed, 300)
		names = append(names, n)
		clk.Advance(time.Duration(i+1) * day)
		do(t, s, addrA, "DELETE", "/data/"+n, nil, 0)
	}
	// Held at start+1d, +3d, +6d, +10d.
	ctx := context.Background()
	// Days mode at +9d: the first is due by time (8 days held); the
	// second and third only by the approval through +7d; the fourth not.
	r.SetHoldRule(HoldRule{Hold: 7 * day, ApprovedThrough: start.Add(7 * day), NotBefore: floor})
	res, err := r.Purge(ctx, start.Add(9*day))
	if err != nil {
		t.Fatal(err)
	}
	if res.Purged != 3 || res.ByApproval != 2 || res.ByApprovalBytes != 2*res.PurgedBytes/3 {
		t.Fatalf("days mode: %+v", res)
	}
	// Until approved: every file the approval releases counts.
	r.SetHoldRule(HoldRule{UntilApproved: true, ApprovedThrough: start.Add(11 * day), NotBefore: floor})
	if res, err = r.Purge(ctx, start.Add(400*day)); err != nil || res.Purged != 1 || res.ByApproval != 1 {
		t.Fatalf("until approved: %+v %v", res, err)
	}
	// PurgeHeld is the explicit removal: never ByApproval.
	_, n := upload(t, s, addrA, "", "data", "e", 300)
	do(t, s, addrA, "DELETE", "/data/"+n, nil, 0)
	r.SetHoldRule(HoldRule{UntilApproved: true, Frozen: true, NotBefore: floor})
	if res, err = r.PurgeHeld(ctx, clk.Now()); err != nil || res.Purged != 1 || res.ByApproval != 0 {
		t.Fatalf("PurgeHeld: %+v %v", res, err)
	}
}
