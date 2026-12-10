package storage

// Regression tests of the slice 3 review (DECISIONS "M5b slice 3",
// integration findings): races and failures of put back, the slot release
// while frozen, the file allowance with held files, approvals while
// frozen.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestPutBackDeleteInGap: a delete that moves the served copy into the
// hold between put back's first look ("the served copy exists, drop the
// held one") and its lock must not lose the object: the held copy is then
// the only one and stays (review finding: a compromised owner could
// destroy objects at once by racing re-upload, delete and put back).
func TestPutBackDeleteInGap(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	frozen := HoldRule{Hold: 30 * day, NotBefore: start.Add(-10 * day), Frozen: true}
	s, r, area := holdArea(t, clk, frozen, 1<<24, nil)
	body, x := object("victim", 300)
	if w := do(t, s, addrA, "POST", "/snapshots/"+x, body, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := do(t, s, addrA, "DELETE", "/snapshots/"+x, nil, 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	served := filepath.Join(area, "snapshots", x)
	held := filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", x)
	// A re-upload whose drop of the held copy has not run yet: both
	// copies exist.
	if err := os.WriteFile(served, body, 0o600); err != nil {
		t.Fatal(err)
	}
	gaps := 0
	r.hold.putBackGap = func() {
		gaps++
		if w := do(t, s, addrA, "DELETE", "/snapshots/"+x, nil, 0); w.Code != 200 {
			t.Errorf("delete in the gap: %d", w.Code)
		}
	}
	res, err := r.PutBack(context.Background(), nil)
	r.hold.putBackGap = nil
	if err != nil || gaps != 1 {
		t.Fatalf("put back %+v %v, gap reached %d times", res, err, gaps)
	}
	if exists(served) || !exists(held) {
		t.Fatalf("after the race: served=%v held=%v (%+v); the object must stay held", exists(served), exists(held), res)
	}
	if res.AlreadyThere != 0 {
		t.Fatalf("the held copy was counted as already there: %+v", res)
	}
}

// TestPutBackRaceStress is the same race without a hook: only requests a
// compromised owner can send (re-upload and delete of victims, deletes of
// other objects for contention) while put back runs again and again. No
// victim may end neither served nor held.
func TestPutBackRaceStress(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	s, r, area := holdArea(t, clk, HoldRule{Hold: 30 * day, NotBefore: start.Add(-10 * day), Frozen: true}, 1<<30, nil)
	type obj struct {
		body []byte
		name string
	}
	var victims, noise []obj
	for i := range 40 {
		b, n := object(fmt.Sprint("v", i), 300)
		do(t, s, addrA, "POST", "/snapshots/"+n, b, 0)
		do(t, s, addrA, "DELETE", "/snapshots/"+n, nil, 0)
		victims = append(victims, obj{b, n})
	}
	for i := range 400 {
		b, n := object(fmt.Sprint("n", i), 100)
		do(t, s, addrA, "POST", "/index/"+n, b, 0)
		noise = append(noise, obj{b, n})
	}
	stop := make(chan struct{})
	var noiseWG sync.WaitGroup
	var ni atomic.Int64
	for range 4 {
		noiseWG.Add(1)
		go func() {
			defer noiseWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				n := noise[ni.Add(1)%int64(len(noise))]
				do(t, s, addrA, "DELETE", "/index/"+n.name, nil, 0)
				do(t, s, addrA, "POST", "/index/"+n.name, n.body, 0)
			}
		}()
	}
	defer func() { close(stop); noiseWG.Wait() }()
	deadline := time.Now().Add(3 * time.Second)
	for rounds := 0; time.Now().Before(deadline); rounds++ {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.PutBack(context.Background(), []string{DefaultRepoID})
		}()
		for i, v := range victims {
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(i%7) * 200 * time.Microsecond)
				do(t, s, addrA, "POST", "/snapshots/"+v.name, v.body, 0)
				do(t, s, addrA, "DELETE", "/snapshots/"+v.name, nil, 0)
			}()
		}
		wg.Wait()
		for _, v := range victims {
			if !exists(filepath.Join(area, "snapshots", v.name)) && !exists(filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", v.name)) {
				t.Fatalf("round %d: victim %s neither served nor held", rounds, v.name[:8])
			}
		}
	}
}

// TestPutBackFailedRenameKeepsHoldTime: a held file that cannot be moved
// back keeps its own held-since time (it is not backdated to the clock
// floor first), is counted as failed (not as remaining), and is not due
// when the freeze ends an hour later (review finding: put back failed
// towards a shorter hold).
func TestPutBackFailedRenameKeepsHoldTime(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the directory permissions this test relies on")
	}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	floor := start.Add(-60 * day)
	s, r, area := holdArea(t, clk, HoldRule{Hold: 30 * day, NotBefore: floor}, 1<<24, nil)
	body, x := object("pb", 300)
	do(t, s, addrA, "POST", "/snapshots/"+x, body, 0)
	do(t, s, addrA, "DELETE", "/snapshots/"+x, nil, 0) // held at start
	held := filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", x)
	r.SetHoldRule(HoldRule{Hold: 30 * day, NotBefore: floor, Frozen: true})
	sdir := filepath.Join(area, "snapshots")
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory does not stop a rename into it on Windows")
	}
	if err := os.Chmod(sdir, 0o500); err != nil {
		t.Fatal(err)
	}
	res, err := r.PutBack(context.Background(), nil)
	os.Chmod(sdir, 0o700)
	if err != nil || res.Failed != 1 || res.PutBack != 0 || res.Remaining != 0 {
		t.Fatalf("put back with the rename failing: %+v %v", res, err)
	}
	fi, err := os.Stat(held)
	if err != nil || !fi.ModTime().Equal(start) {
		t.Fatalf("held file after a failed put back: %v %v, want its held-since time %v", fi, err, start)
	}
	clk.Advance(time.Hour)
	r.SetHoldRule(HoldRule{Hold: 30 * day, NotBefore: floor})
	if pr, err := r.Purge(context.Background(), clk.Now()); err != nil || pr.Purged != 0 {
		t.Fatalf("deleted an hour ago with a 30-day hold, purged now: %+v %v", pr, err)
	}
	// Once the directory is writable again, put back works and sets the
	// served file's time to the floor.
	r.SetHoldRule(HoldRule{Hold: 30 * day, NotBefore: floor, Frozen: true})
	if res, err := r.PutBack(context.Background(), nil); err != nil || res.PutBack != 1 || res.Failed != 0 {
		t.Fatalf("second put back: %+v %v", res, err)
	}
	if fi, err := os.Stat(filepath.Join(sdir, x)); err != nil || !fi.ModTime().Equal(floor) {
		t.Fatalf("put back file %v %v, want the floor time %v", fi, err, floor)
	}
}

// TestNoReleaseWhileFrozen: a set whose served tree and hold are empty is
// not released (its directory, config included, removed) while the area
// is frozen; it is once the freeze ends (review finding: defence in depth
// for "nothing leaves while frozen").
func TestNoReleaseWhileFrozen(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	s, r, area := holdArea(t, clk, HoldRule{Hold: 7 * day}, 1<<24, nil)
	set := sid(7)
	initSet(t, s, addrA, set)
	do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("c"), 0)
	_, n := upload(t, s, addrA, "/sets/"+set, "snapshots", "s", 200)
	do(t, s, addrA, "DELETE", "/sets/"+set+"/snapshots/"+n, nil, 0)
	// Freeze, then let the held file vanish (as a race or a hand edit
	// could): the set is now empty in both trees.
	r.SetHoldRule(HoldRule{Hold: 7 * day, Frozen: true})
	held := filepath.Join(area, HoldDir, set, "snapshots", n)
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}
	clk.Advance(8 * day)
	res, err := r.Purge(context.Background(), clk.Now())
	if err != nil || len(res.Released) != 0 {
		t.Fatalf("frozen: %+v %v", res, err)
	}
	if !exists(filepath.Join(area, SetsDir, set, "config")) {
		t.Fatal("a frozen area's set config was removed")
	}
	r.SetHoldRule(HoldRule{Hold: 7 * day})
	res, err = r.Purge(context.Background(), clk.Now())
	if err != nil || len(res.Released) != 1 || res.Released[0] != set {
		t.Fatalf("unfrozen: %+v %v", res, err)
	}
}

// TestHeldFilesCountAgainstFileAllowance: a held file keeps counting
// against the area's file allowance until it is purged, as it does
// against the quota (product-model §5; review finding: untested).
func TestHeldFilesCountAgainstFileAllowance(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	s, r, _ := holdArea(t, clk, HoldRule{Hold: 7 * day}, 1<<24, nil)
	var names []string
	for _, seed := range []string{"a", "b"} {
		_, n := upload(t, s, addrA, "", "data", seed, 300)
		names = append(names, n)
	}
	// config + 2 objects: the allowance is reached (bytes are plenty).
	r.ledger.mu.Lock()
	r.ledger.maxFiles = 3
	r.ledger.mu.Unlock()
	b, n := object("x", 300)
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("over the file allowance: %d", w.Code)
	}
	do(t, s, addrA, "DELETE", "/data/"+names[0], nil, 0)
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("a held file freed its place in the file allowance: %d", w.Code)
	}
	clk.Advance(7 * day)
	if res, err := r.Purge(context.Background(), clk.Now()); err != nil || res.Purged != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if w := do(t, s, addrA, "POST", "/data/"+n, b, 0); w.Code != 200 {
		t.Fatalf("after the purge: %d", w.Code)
	}
}

// TestApprovalWhileFrozen: an approval does not release anything while
// the area is frozen, for "until approved" and for a numeric hold
// (contracts §21.5.1; review finding: the freeze was tested only without
// an approval).
func TestApprovalWhileFrozen(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clk := &fakeClock{t: start}
	floor := start.Add(-day)
	s, r, area := holdArea(t, clk, HoldRule{Hold: 7 * day, NotBefore: floor}, 1<<24, nil)
	_, a := upload(t, s, addrA, "", "data", "a", 300)
	_, b := upload(t, s, addrA, "", "snapshots", "b", 300)
	do(t, s, addrA, "DELETE", "/data/"+a, nil, 0)
	do(t, s, addrA, "DELETE", "/snapshots/"+b, nil, 0)
	ha := filepath.Join(area, HoldDir, DefaultRepoID, "data", a[:2], a)
	hb := filepath.Join(area, HoldDir, DefaultRepoID, "snapshots", b)
	for _, rule := range []HoldRule{
		{UntilApproved: true, Frozen: true, ApprovedThrough: start.Add(10 * day), NotBefore: floor},
		{Hold: 7 * day, Frozen: true, ApprovedThrough: start.Add(time.Minute), NotBefore: floor},
	} {
		r.SetHoldRule(rule)
		res, err := r.Purge(context.Background(), start.Add(20*day))
		if err != nil || res.Purged != 0 || !exists(ha) || !exists(hb) {
			t.Fatalf("frozen with an approval %+v: %+v %v", rule, res, err)
		}
	}
	// The same approval without the freeze releases both.
	r.SetHoldRule(HoldRule{UntilApproved: true, ApprovedThrough: start.Add(10 * day), NotBefore: floor})
	if res, err := r.Purge(context.Background(), start.Add(20*day)); err != nil || res.Purged != 2 {
		t.Fatalf("unfrozen approval: %+v %v", res, err)
	}
}
