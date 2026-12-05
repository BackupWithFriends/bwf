package storage

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Multi-set storage (contracts §19.5).

// set ids for the tests.
func sid(n int) string { return fmt.Sprintf("%032x", 0x5e700000+n) }

// initSet creates set id's repository layout through the API (restic init).
func initSet(t *testing.T, s http.Handler, src netip.Addr, id string) {
	t.Helper()
	if w := do(t, s, src, "POST", "/sets/"+id+"/?create=true", nil, 0); w.Code != 200 {
		t.Fatalf("create set %s: %d %s", id, w.Code, w.Body)
	}
}

// upload stores one object of size bytes under typ in the repository at
// prefix ("" for default, "/sets/<id>") and returns the status code.
func upload(t *testing.T, s http.Handler, src netip.Addr, prefix, typ, seed string, size int) (int, string) {
	t.Helper()
	b, name := object(seed, size)
	return do(t, s, src, "POST", prefix+"/"+typ+"/"+name, b, 0).Code, name
}

func TestSetRouting(t *testing.T) {
	s, dir := newService(t)
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	area := filepath.Join(dir, idA)
	set := sid(1)

	initRepo(t, s, addrA) // the default repository, as in M4
	initSet(t, s, addrA, set)
	if w := do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("set config"), 0); w.Code != 200 {
		t.Fatalf("set config: %d", w.Code)
	}
	code, name := upload(t, s, addrA, "/sets/"+set, "data", "set data", 3000)
	if code != 200 {
		t.Fatalf("set data: %d", code)
	}
	// Stored in the set's own directory, not in default's.
	if _, err := os.Stat(filepath.Join(area, "sets", set, "data", name[:2], name)); err != nil {
		t.Fatalf("set object not in its directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(area, "data", name[:2], name)); err == nil {
		t.Fatal("set object stored in the default repository")
	}
	if got := list(t, s, addrA, "sets/"+set+"/data"); !slices.Equal(got, []string{name}) {
		t.Fatalf("set listing %v", got)
	}
	if got := list(t, s, addrA, "data"); len(got) != 0 {
		t.Fatalf("default listing shows the set's object: %v", got)
	}
	if w := do(t, s, addrA, "GET", "/sets/"+set+"/config", nil, 0); w.Code != 200 || w.Body.String() != "set config" {
		t.Fatalf("set config read: %d %q", w.Code, w.Body)
	}
	if w := do(t, s, addrA, "GET", "/config", nil, 0); w.Code != 404 {
		t.Fatalf("default config: %d (none was written)", w.Code)
	}

	// Invalid ids and path tricks: 404, and the disk does not change.
	before := dirTree(t, dir)
	o, oname := object("trick", 100)
	for _, p := range []string{
		"/sets", "/sets/", "/sets//", "/sets/" + strings.ToUpper(set) + "/config",
		"/sets/" + set[:31] + "/config", "/sets/" + set + "0/config", "/sets/../config",
		"/sets/..%2f" + idB + "/config", "/sets/" + set + "/../../" + idB + "/config",
		"/sets/" + set + "/sets/" + set + "/config", "/sets/default/config", "/sets/" + idB + "x/data/" + oname,
		"/sets/%2e%2e/" + idA + "/config", "/sets/" + set + "/data/../../../../" + oname, "/sets/" + set + "/locks/../config",
	} {
		for _, m := range []string{"GET", "HEAD", "POST", "DELETE"} {
			var body []byte
			if m == "POST" {
				body = o
			}
			req := httptest.NewRequest(m, "/", bytes.NewReader(body))
			req.URL.Path = p // set the decoded path as the server would
			req.ContentLength = int64(len(body))
			req.RemoteAddr = netip.AddrPortFrom(addrA, 40000).String()
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != 404 && w.Code != 405 && w.Code != 400 {
				t.Errorf("%s %s: %d", m, p, w.Code)
			}
		}
	}
	if after := dirTree(t, dir); !slices.Equal(before, after) {
		t.Errorf("path tricks changed the disk:\n%v\n%v", before, after)
	}
	// A set path never reaches the default repository's handler, and a
	// path that only starts with "sets" is the default's (404 there).
	if w := do(t, s, addrA, "GET", "/setsx/config", nil, 0); w.Code != 404 {
		t.Errorf("/setsx/config: %d", w.Code)
	}
}

// TestSetCreatedOnlyByInitOrConfig: a missing set is created only by
// POST /?create=true or POST /config; a data upload, HEAD or GET /config
// or a listing creates nothing (contracts §19.5.2).
func TestSetCreatedOnlyByInitOrConfig(t *testing.T) {
	s, dir := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	area := filepath.Join(dir, idA)
	set := sid(2)
	before := dirTree(t, dir)
	b, name := object("x", 100)
	for _, c := range []struct{ method, path string }{
		{"POST", "/sets/" + set + "/data/" + name}, {"POST", "/sets/" + set + "/keys/" + name},
		{"HEAD", "/sets/" + set + "/config"}, {"GET", "/sets/" + set + "/config"},
		{"GET", "/sets/" + set + "/data/"}, {"POST", "/sets/" + set + "/"}, {"POST", "/sets/" + set + "/?create=false"},
		{"DELETE", "/sets/" + set + "/config"}, {"GET", "/sets/" + set + "/"},
	} {
		var body []byte
		if c.method == "POST" {
			body = b
		}
		if w := do(t, s, addrA, c.method, c.path, body, 0); w.Code != 404 {
			t.Errorf("%s %s on a missing set: %d", c.method, c.path, w.Code)
		}
	}
	if after := dirTree(t, dir); !slices.Equal(before, after) || len(r.SetIDs()) != 0 {
		t.Fatalf("a request created a set:\n%v", after)
	}

	// POST /config creates the set (a mirror's first upload).
	if w := do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("cfg"), 0); w.Code != 200 {
		t.Fatalf("config upload: %d", w.Code)
	}
	if fi, err := os.Stat(filepath.Join(area, "sets", set)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("set directory: %v", err)
	}
	if !slices.Equal(r.SetIDs(), []string{set}) {
		t.Fatalf("SetIDs %v", r.SetIDs())
	}
	// POST /?create=true (restic init) creates another.
	initSet(t, s, addrA, sid(3))
	if !slices.Equal(r.SetIDs(), []string{set, sid(3)}) {
		t.Fatalf("SetIDs %v", r.SetIDs())
	}
	if _, err := os.Stat(filepath.Join(area, "sets", sid(3), "data", "ff")); err != nil {
		t.Fatal("restic init did not lay out the set")
	}
}

// TestSetCap: a partner gets MaxSetsPerPartner sets; the next is refused
// with 403 and nothing is created.
func TestSetCap(t *testing.T) {
	s, dir := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	for i := range MaxSetsPerPartner {
		initSet(t, s, addrA, sid(i))
	}
	before := dirTree(t, dir)
	for _, req := range []struct{ path string }{{"/sets/" + sid(99) + "/?create=true"}, {"/sets/" + sid(99) + "/config"}} {
		w := do(t, s, addrA, "POST", req.path, []byte("c"), 0)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "15 backup sets") {
			t.Fatalf("set 16: %d %q", w.Code, w.Body)
		}
	}
	if after := dirTree(t, dir); !slices.Equal(before, after) {
		t.Fatal("the refused set changed the disk")
	}
	if n := len(r.SetIDs()); n != MaxSetsPerPartner {
		t.Fatalf("%d sets", n)
	}
	// Existing sets still work, and the status lists default and 15 sets:
	// what control.MaxRepositories (16) allows.
	if code, _ := upload(t, s, addrA, "/sets/"+sid(0), "data", "more", 10); code != 200 {
		t.Fatalf("upload to an existing set: %d", code)
	}
	if as := r.Status(); len(as.Repositories) != MaxSetsPerPartner+1 {
		t.Fatalf("%d repositories in the status", len(as.Repositories))
	}
	// Another partner has its own allowance.
	mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	initSet(t, s, addrB, sid(99))
}

// TestSetsRegisteredFromDisk: Add finds the sets already on disk, counts
// their files, ignores other names, and serves at most MaxSetsPerPartner
// (more can only come from a hand edit); files of the ones not served
// still count against the quota.
func TestSetsRegisteredFromDisk(t *testing.T) {
	s, dir := newService(t)
	area := filepath.Join(dir, idA)
	mk := func(rel string, size int) {
		p := filepath.Join(area, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mk("config", 10)
	mk("keys/k1", 10)
	for i := range MaxSetsPerPartner + 2 {
		mk(filepath.Join("sets", sid(i), "config"), 10)
	}
	mk(filepath.Join("sets", sid(0), "data", "00", "x"), 5000) // 2 units
	mk("sets/not-a-set/junk", 10)
	mk("sets/"+strings.ToUpper(sid(50))+"/config", 10)
	mk("sets/"+sid(51)+".rest-server-temp9", 10) // a temp file: deleted at Add
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})

	ids := r.SetIDs()
	if len(ids) != MaxSetsPerPartner || ids[0] != sid(0) || ids[14] != sid(14) {
		t.Fatalf("sets served %v", ids)
	}
	as := r.Status()
	// default: config + key; sets 0..16: one config each (set 0 also a
	// 2-unit pack); 2 files under sets/ that are not sets.
	wantFiles := int64(2 + MaxSetsPerPartner + 2 + 1 + 2)
	if as.Files != wantFiles || as.UsedBytes != uint64(wantFiles+1)*AllocUnit {
		t.Fatalf("area: %d files, %d bytes; want %d files", as.Files, as.UsedBytes, wantFiles)
	}
	byID := map[string]Status{}
	for _, st := range as.Repositories {
		byID[st.ID] = st
	}
	if d := byID[DefaultRepoID]; d.Files != 2 || !d.Initialized || as.Repositories[0].ID != DefaultRepoID {
		t.Errorf("default %+v", d)
	}
	if st := byID[sid(0)]; st.Files != 2 || st.UsedBytes != 3*AllocUnit || !st.Initialized {
		t.Errorf("set 0 %+v", st)
	}
	if _, ok := byID[sid(15)]; ok {
		t.Error("a set beyond the cap is served")
	}
	if _, err := os.Stat(filepath.Join(area, "sets", sid(51)+".rest-server-temp9")); err == nil {
		t.Error("temp file under sets/ not removed")
	}
	if w := do(t, s, addrA, "GET", "/sets/"+sid(15)+"/config", nil, 0); w.Code != 404 {
		t.Errorf("unserved set answered %d", w.Code)
	}
}

// TestSetsShareQuota: the quota and the file allowance are the area's.
// Two sets and default filling one quota together: concurrent uploads
// near it get only 200 or 507, and the total never exceeds the quota
// (contracts §19.5.4).
func TestSetsShareQuota(t *testing.T) {
	s, dir := newService(t)
	const quota = 24 * AllocUnit
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: quota})
	initRepo(t, s, addrA)
	initSet(t, s, addrA, sid(1))
	initSet(t, s, addrA, sid(2))
	prefixes := []string{"", "/sets/" + sid(1), "/sets/" + sid(2)}

	// Each repository alone is far below the quota; together they hit it.
	for i, p := range prefixes {
		if code, _ := upload(t, s, addrA, p, "data", fmt.Sprint("first", i), 4*AllocUnit); code != 200 {
			t.Fatalf("first upload to %q: %d", p, code)
		}
	}
	release := make(chan struct{})
	const uploads = 30
	codes := make(chan int, uploads)
	var started, wg sync.WaitGroup
	for i := range uploads {
		blob, name := object(fmt.Sprintf("race %d", i), 2*AllocUnit)
		body := &startedBody{data: bytes.NewReader(blob), started: make(chan struct{}), release: release}
		req := httptest.NewRequest("POST", prefixes[i%3]+"/data/"+name, body)
		req.ContentLength = int64(len(blob))
		req.Header.Set("Content-Length", fmt.Sprint(len(blob)))
		req.RemoteAddr = netip.AddrPortFrom(addrA, 40000).String()
		started.Add(1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				select {
				case <-body.started:
				case <-done:
				}
				started.Done()
			}()
			s.ServeHTTP(w, req)
			close(done)
			codes <- w.Code
		}()
	}
	started.Wait()
	close(release)
	wg.Wait()
	close(codes)
	n := map[int]int{}
	for c := range codes {
		n[c]++
	}
	// 12 units used (3 x 4); 12 left; each race upload is 2 units.
	if len(n) > 2 || n[200] != 6 || n[507] != uploads-6 {
		t.Fatalf("statuses %v, want 6 x 200 and the rest 507", n)
	}
	if r.UsedBytes() != quota {
		t.Fatalf("used %d, want the quota %d", r.UsedBytes(), quota)
	}
	if used, _, _ := scan(context.Background(), filepath.Join(dir, idA), false); used != quota {
		t.Fatalf("on disk %d, want %d", used, quota)
	}
	// Every repository is full now, also one created after the fact.
	for _, p := range prefixes {
		if code, _ := upload(t, s, addrA, p, "keys", "over", 10); code != http.StatusInsufficientStorage {
			t.Fatalf("upload to full %q: %d", p, code)
		}
	}
	if w := do(t, s, addrA, "POST", "/sets/"+sid(3)+"/config", []byte("c"), 0); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("config of a new set beyond the quota: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, idA, "sets", sid(3))); err == nil || slices.Contains(r.SetIDs(), sid(3)) {
		t.Fatal("the refused config upload created its set")
	}
	// The sub-counts add up to the total.
	as := r.Status()
	var sum uint64
	for _, st := range as.Repositories {
		sum += st.UsedBytes
		if st.QuotaBytes != quota || st.MaxFiles != MaxFiles(quota) {
			t.Errorf("%s: quota %d, max files %d: every entry has the area's", st.ID, st.QuotaBytes, st.MaxFiles)
		}
	}
	if sum != as.UsedBytes || as.QuotaBytes != quota {
		t.Fatalf("sum of repositories %d, area %d", sum, as.UsedBytes)
	}
}

// TestSetAccounting: per-repository and total counts after uploads,
// config writes, lock deletes and rescans, also rescans racing uploads.
func TestSetAccounting(t *testing.T) {
	s, dir := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 26})
	initRepo(t, s, addrA)
	set := sid(7)
	initSet(t, s, addrA, set)
	if w := do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("cfg"), 0); w.Code != 200 {
		t.Fatal(w.Code)
	}
	upload(t, s, addrA, "/sets/"+set, "data", "d1", 5000) // 2 units
	_, lock := upload(t, s, addrA, "/sets/"+set, "locks", "l1", 10)
	upload(t, s, addrA, "", "keys", "k1", 10)
	check := func(when string, def, setFiles int64, setUnits int64) {
		t.Helper()
		as := r.Status()
		byID := map[string]Status{}
		for _, st := range as.Repositories {
			byID[st.ID] = st
		}
		if d := byID[DefaultRepoID]; d.Files != def || d.UsedBytes != uint64(def*AllocUnit) {
			t.Errorf("%s: default %d files %d bytes, want %d files", when, d.Files, d.UsedBytes, def)
		}
		if st := byID[set]; st.Files != setFiles || st.UsedBytes != uint64(setUnits*AllocUnit) {
			t.Errorf("%s: set %d files %d bytes, want %d files %d units", when, st.Files, st.UsedBytes, setFiles, setUnits)
		}
		if as.Files != def+setFiles || as.UsedBytes != uint64((def+setUnits)*AllocUnit) {
			t.Errorf("%s: area %d files %d bytes", when, as.Files, as.UsedBytes)
		}
	}
	check("after uploads", 1, 3, 4)
	// Locks are deletable in sets too (append-only allows them).
	if w := do(t, s, addrA, "DELETE", "/sets/"+set+"/locks/"+lock, nil, 0); w.Code != 200 {
		t.Fatalf("lock delete: %d", w.Code)
	}
	check("after the lock delete", 1, 2, 3)
	if err := r.Rescan(); err != nil {
		t.Fatal(err)
	}
	check("after a rescan", 1, 2, 3)
	// A file added by hand is found by the rescan, in the right repository.
	if err := os.WriteFile(filepath.Join(dir, idA, "sets", set, "keys", "byhand"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Rescan(); err != nil {
		t.Fatal(err)
	}
	check("after a hand edit and a rescan", 1, 3, 4)

	// Rescans racing uploads to two repositories end exact.
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := ""
			if i%2 == 1 {
				p = "/sets/" + set
			}
			upload(t, s, addrA, p, "data", fmt.Sprint("race", i), 100)
		}()
	}
	for range 5 {
		r.Rescan()
	}
	wg.Wait()
	if err := r.Rescan(); err != nil {
		t.Fatal(err)
	}
	check("after racing uploads", 21, 23, 24)
	c, err := scanArea(context.Background(), filepath.Join(dir, idA), r.SetIDs(), false)
	if err != nil || c.total.used != int64(r.UsedBytes()) {
		t.Fatalf("walk %+v, ledger %d", c, r.UsedBytes())
	}
}

// TestSetAppendOnly: append-only applies to every repository of the area,
// and SetAppendOnly switches them all; locks stay deletable.
func TestSetAppendOnly(t *testing.T) {
	s, _ := newService(t)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	set := sid(4)
	initSet(t, s, addrA, set)
	do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("c"), 0)
	_, data := upload(t, s, addrA, "/sets/"+set, "data", "keep", 100)
	_, lock := upload(t, s, addrA, "/sets/"+set, "locks", "lock", 10)
	if w := do(t, s, addrA, "DELETE", "/sets/"+set+"/data/"+data, nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("data delete in an append-only set: %d", w.Code)
	}
	if w := do(t, s, addrA, "DELETE", "/sets/"+set+"/config", nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("config delete in an append-only set: %d", w.Code)
	}
	if w := do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("other"), 0); w.Code != http.StatusForbidden {
		t.Fatalf("config overwrite: %d", w.Code)
	}
	if w := do(t, s, addrA, "DELETE", "/sets/"+set+"/locks/"+lock, nil, 0); w.Code != 200 {
		t.Fatalf("lock delete: %d", w.Code)
	}
	// A set created while append-only is off gets the current policy.
	r.SetAppendOnly(false)
	if w := do(t, s, addrA, "DELETE", "/sets/"+set+"/data/"+data, nil, 0); w.Code != 200 {
		t.Fatalf("data delete with append-only off: %d", w.Code)
	}
	initSet(t, s, addrA, sid(5))
	_, d5 := upload(t, s, addrA, "/sets/"+sid(5), "data", "five", 100)
	r.SetAppendOnly(true)
	if w := do(t, s, addrA, "DELETE", "/sets/"+sid(5)+"/data/"+d5, nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("delete in a set after append-only came back: %d", w.Code)
	}
	for _, st := range r.Status().Repositories {
		if !st.AppendOnly {
			t.Errorf("%s not append-only in the status", st.ID)
		}
	}
}

// TestSetsIsolated: the same set id in two partners' areas is two
// repositories; the URL never reaches another area.
func TestSetsIsolated(t *testing.T) {
	s, dir := newService(t)
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	rb := mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	set := sid(9)
	initSet(t, s, addrA, set)
	initSet(t, s, addrB, set)
	do(t, s, addrA, "POST", "/sets/"+set+"/config", []byte("A's"), 0)
	do(t, s, addrB, "POST", "/sets/"+set+"/config", []byte("B's"), 0)
	if w := do(t, s, addrA, "GET", "/sets/"+set+"/config", nil, 0); w.Body.String() != "A's" {
		t.Fatalf("A reads %q", w.Body)
	}
	if w := do(t, s, addrB, "GET", "/sets/"+set+"/config", nil, 0); w.Body.String() != "B's" {
		t.Fatalf("B reads %q", w.Body)
	}
	for _, p := range []string{filepath.Join(dir, idA, "sets", set, "config"), filepath.Join(dir, idB, "sets", set, "config")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	// B creating sets does not use up A's allowance or quota.
	if rb.UsedBytes() != AllocUnit {
		t.Fatalf("B uses %d", rb.UsedBytes())
	}
	// A stranger reaches nothing.
	if w := do(t, s, addrX, "GET", "/sets/"+set+"/config", nil, 0); w.Code != http.StatusForbidden {
		t.Fatalf("stranger: %d", w.Code)
	}
}

// TestRefusedSetCreateLeavesNothing: a request that would create a set
// but is refused (no length, too large, cut short, no quota left) creates
// no directory and takes no slot, so refused requests cannot use up a
// partner's MaxSetsPerPartner sets (contracts §19.5.2 step 3).
func TestRefusedSetCreateLeavesNothing(t *testing.T) {
	s, dir := newService(t)
	const quota = 2 * AllocUnit
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: quota})
	before := dirTree(t, dir)
	refused := func(what string, want int, path string, body []byte, length int64) {
		t.Helper()
		if w := do(t, s, addrA, "POST", path, body, length); w.Code != want {
			t.Fatalf("%s: %d, want %d", what, w.Code, want)
		}
	}
	refused("config without a length", http.StatusLengthRequired, "/sets/"+sid(1)+"/config", []byte("cfg"), -1)
	refused("config too large", http.StatusRequestEntityTooLarge, "/sets/"+sid(2)+"/config", make([]byte, MaxConfigSize+1), 0)
	refused("config cut short", http.StatusBadRequest, "/sets/"+sid(3)+"/config", []byte("short"), 100)
	// Fill the quota with the default repository, then neither kind of
	// creating request finds room.
	if code, _ := upload(t, s, addrA, "", "data", "fill", quota); code != 200 {
		t.Fatalf("filling upload: %d", code)
	}
	before = dirTree(t, dir)
	refused("config with the quota full", http.StatusInsufficientStorage, "/sets/"+sid(4)+"/config", []byte("cfg"), 0)
	refused("init with the quota full", http.StatusInsufficientStorage, "/sets/"+sid(5)+"/?create=true", nil, 0)
	if after := dirTree(t, dir); !slices.Equal(before, after) {
		t.Fatalf("refused creations changed the disk:\n%v\n%v", before, after)
	}
	if _, err := os.Stat(filepath.Join(dir, idA, SetsDir)); err == nil {
		t.Fatal("a refused creation made the sets directory")
	}
	if ids := r.SetIDs(); len(ids) != 0 {
		t.Fatalf("refused creations registered sets %v", ids)
	}
	if as := r.Status(); len(as.Repositories) != 1 {
		t.Fatalf("status lists %d repositories", len(as.Repositories))
	}

	// A partner with quota 0 cannot make set directories at all.
	mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 0})
	for i := range MaxSetsPerPartner + 1 {
		if w := do(t, s, addrB, "POST", "/sets/"+sid(i)+"/?create=true", nil, 0); w.Code != http.StatusInsufficientStorage {
			t.Fatalf("init with quota 0: %d", w.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, idB, SetsDir)); err == nil {
		t.Fatal("quota 0: the sets directory was made")
	}

	// Refused requests use up no slot: after more refusals than the cap,
	// a partner with room still gets all MaxSetsPerPartner sets.
	s2, _ := newService(t)
	r2 := mustAdd(t, s2, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	for i := range MaxSetsPerPartner + 5 {
		if w := do(t, s2, addrA, "POST", "/sets/"+sid(i)+"/config", []byte("cfg"), -1); w.Code != http.StatusLengthRequired {
			t.Fatalf("refusal %d: %d", i, w.Code)
		}
	}
	for i := range MaxSetsPerPartner {
		initSet(t, s2, addrA, sid(100+i))
	}
	if n := len(r2.SetIDs()); n != MaxSetsPerPartner {
		t.Fatalf("%d sets after the refusals, want %d", n, MaxSetsPerPartner)
	}
}

// TestEmptySetRemovedAtStart: a set directory that holds no file (a
// restic init whose config upload never succeeded) is deleted when the
// area is added again, giving its slot back; a set with a file is kept.
// RemoveDirIfEmpty likewise deletes an area that holds only empty
// directories.
func TestEmptySetRemovedAtStart(t *testing.T) {
	s, dir := newService(t)
	area := filepath.Join(dir, idA)
	mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	initRepo(t, s, addrA)
	initSet(t, s, addrA, sid(1)) // layout only, no config
	if w := do(t, s, addrA, "POST", "/sets/"+sid(2)+"/config", []byte("cfg"), 0); w.Code != 200 {
		t.Fatalf("config: %d", w.Code)
	}
	// A creation cut off by a crash: only the config's temporary file.
	if err := os.MkdirAll(filepath.Join(area, SetsDir, sid(5)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(area, SetsDir, sid(5), "config"+uploadTempMarker+"123"), []byte("cf"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Remove(idA)
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	if ids := r.SetIDs(); !slices.Equal(ids, []string{sid(2)}) {
		t.Fatalf("sets after a restart %v, want only the one with a config", ids)
	}
	if _, err := os.Stat(filepath.Join(area, SetsDir, sid(5))); err == nil {
		t.Fatal("a set holding only an interrupted upload was kept")
	}
	if _, err := os.Stat(filepath.Join(area, SetsDir, sid(1))); err == nil {
		t.Fatal("the empty set directory was kept")
	}
	if _, err := os.Stat(filepath.Join(area, "data", "ff")); err != nil {
		t.Fatal("the default repository's layout was touched")
	}

	// An area with only empty set directories in it: sets/ goes too at
	// Add, and RemoveDirIfEmpty deletes the whole area.
	mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	initSet(t, s, addrB, sid(3))
	s.Remove(idB)
	mustAdd(t, s, idB, addrB, Policy{AppendOnly: true, QuotaBytes: 1 << 24})
	if _, err := os.Stat(filepath.Join(dir, idB, SetsDir)); err == nil {
		t.Fatal("an empty sets directory was kept")
	}
	initSet(t, s, addrB, sid(4))
	s.Remove(idB)
	if err := s.RemoveDirIfEmpty(idB); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, idB)); err == nil {
		t.Fatal("an area holding only empty directories was kept")
	}
	// An area with a file in it is kept, whole.
	s.Remove(idA)
	if err := s.RemoveDirIfEmpty(idA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(area, SetsDir, sid(2), "config")); err != nil {
		t.Fatal("RemoveDirIfEmpty touched an area with files")
	}
	if _, err := os.Stat(filepath.Join(area, "data", "ff")); err != nil {
		t.Fatal("RemoveDirIfEmpty removed empty directories of an area with files")
	}
}

// TestSetsShareFileAllowance: the file allowance, like the quota, is the
// area's: with default and one set together holding all but one of the
// allowed files, a second set may store exactly one more file and then
// nothing, in any repository (contracts §19.5.4).
func TestSetsShareFileAllowance(t *testing.T) {
	s, _ := newService(t)
	const quota = 1 << 30
	r := mustAdd(t, s, idA, addrA, Policy{AppendOnly: true, QuotaBytes: quota})
	initRepo(t, s, addrA)
	initSet(t, s, addrA, sid(1))
	initSet(t, s, addrA, sid(2))
	limit := MaxFiles(quota)
	// As if default and set 1 held limit-1 files between them (set 2
	// holds none of its own).
	half := (limit - 1) / 2
	r.ledger.init(quota, areaCount{
		total: count{used: (limit - 1) * AllocUnit, files: limit - 1},
		repos: map[string]count{
			DefaultRepoID: {used: half * AllocUnit, files: half},
			sid(1):        {used: (limit - 1 - half) * AllocUnit, files: limit - 1 - half},
			sid(2):        {},
		},
	})
	if code, _ := upload(t, s, addrA, "/sets/"+sid(2), "data", "last", AllocUnit); code != 200 {
		t.Fatalf("the last allowed file: %d", code)
	}
	for i, p := range []string{"/sets/" + sid(2), "/sets/" + sid(1), ""} {
		if code, _ := upload(t, s, addrA, p, "data", fmt.Sprint("over", i), AllocUnit); code != http.StatusInsufficientStorage {
			t.Fatalf("a file beyond the area's allowance in %q: %d", p, code)
		}
	}
	as := r.Status()
	if as.Files != limit || as.MaxFiles != limit {
		t.Fatalf("area holds %d files of %d", as.Files, as.MaxFiles)
	}
	var sum int64
	for _, st := range as.Repositories {
		sum += st.Files
	}
	if sum != as.Files {
		t.Fatalf("repositories hold %d files, the area %d", sum, as.Files)
	}
}
