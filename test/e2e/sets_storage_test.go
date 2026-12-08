package e2e

// End-to-end tests of multi-set storage (contracts §19.5 to §19.7): real
// restic against set repositories through a forwarder, the on-disk
// layout, isolation, the per-pairing quota and the per-partner cap, and
// the control and local status that list every repository.

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSetsRestic: A creates two sets for B through the local API; real
// restic (init, backup, restore, check) runs against /sets/<id>/ on B
// through A's forwarder, with the passwords derived from the household
// key, next to a bring-your-own restic repository at the default URL.
// B's disk matches §19.5.1 and both sides' status list all three
// repositories with the same ids and sizes.
func TestSetsRestic(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	const quota = 500_000_000
	w.pair(b, a, quota, quota) // B stores for A
	pAB := a.partner(b.name)
	pBA := b.partner(a.name)

	srcP, srcD, srcM := srcDir(t, 41), srcDir(t, 42), srcDir(t, 43)
	photos := a.createSet("Photos", []string{srcP}, b.name)
	docs := a.createSet("Documents", []string{srcD}, b.name)
	idP, idD := setID(t, photos), setID(t, docs)
	if idP == idD {
		t.Fatal("two sets share an id")
	}
	if got, _ := photos["local_repo"].(string); got != filepath.Join(a.dataDir, "sets", idP, "repo") {
		t.Errorf("local_repo = %q, want <data>/sets/<id>/repo", got)
	}
	// The first set created the household key (§19.2.1).
	key := a.householdKey()

	pm := a.rawPartner(b.name)
	urlDefault := pAB.RepoURL
	urlP, urlD := setRepoURL(pm, idP), setRepoURL(pm, idD)
	wantURL := regexp.MustCompile(`^rest:http://` + regexp.QuoteMeta(w.loopbackAddr(2)) + `:84\d\d/sets/[0-9a-f]{32}/$`)
	if !wantURL.MatchString(urlP) || !wantURL.MatchString(urlD) {
		t.Fatalf("set URLs %q, %q", urlP, urlD)
	}

	rP := newRestic(t, urlP, setPassword(t, key, idP))
	rD := newRestic(t, urlD, setPassword(t, key, idD))
	rM := newRestic(t, urlDefault, "bring-your-own-pw") // plain M4 repository
	for _, j := range []struct {
		r   *restic
		src string
	}{{rP, srcP}, {rD, srcD}, {rM, srcM}} {
		j.r.must(time.Minute, "init")
		j.r.must(2*time.Minute, "backup", j.src)
		if out := j.r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
			t.Fatalf("snapshots of %s: %s", j.r.repo, out)
		}
		j.r.restoreAndCompare(j.src)
		j.r.must(2*time.Minute, "check")
	}
	// A password derived for another set does not open this repository:
	// the sets are separate repositories with separate passwords.
	wrong := newRestic(t, urlP, setPassword(t, key, idD))
	if out, err := wrong.run(time.Minute, "snapshots"); err == nil {
		t.Errorf("set %s opened with the password of set %s:\n%s", idP, idD, out)
	}

	// --- B's disk (§19.5.1) ---
	area := b.repoDir(pBA.ID)
	if got := strings.Join(listing(area), " "); got != "config data index keys locks sets snapshots" {
		t.Errorf("area holds %q, want the default repository plus sets/", got)
	}
	if got := listing(filepath.Join(area, "sets")); strings.Join(got, " ") != strings.Join(wantIDs(idP, idD)[1:], " ") {
		t.Errorf("sets/ holds %v, want the two set ids %v", got, wantIDs(idP, idD)[1:])
	}
	for _, id := range []string{idP, idD} {
		dir := filepath.Join(area, "sets", id)
		for _, f := range []string{"config", "keys", "snapshots", "index", "data"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				t.Errorf("set %s misses %s: %v", id, f, err)
			}
		}
	}
	if entries := listing(filepath.Join(b.dataDir, "repos")); len(entries) != 1 || entries[0] != pBA.ID {
		t.Errorf("repos/ holds %v, want only %s", entries, pBA.ID)
	}
	// Nothing about the sets' labels, local paths or sources on B's disk.
	if hits := treeContains(t, b.dataDir, map[string]string{"photos": "Photos", "documents": "Documents", "src": srcP}); len(hits) > 0 {
		t.Errorf("set names on B's disk: %v", hits)
	}

	// --- both sides' status: the same three repositories, same sizes ---
	// Sizes: each repository's used_bytes counts 4 KiB allocation units, so
	// it is at least the bytes on disk and less than a unit per file more.
	disk := map[string]int64{
		"default": dirSize(t, area) - dirSize(t, filepath.Join(area, "sets")),
		idP:       dirSize(t, filepath.Join(area, "sets", idP)),
		idD:       dirSize(t, filepath.Join(area, "sets", idD)),
	}
	check := func(who string, dv dataView, p map[string]any, key string) {
		t.Helper()
		m, _ := p[key].(map[string]any)
		list, _ := m["repositories"].([]any)
		var ids []string
		var sum uint64
		for _, e := range list {
			em, _ := e.(map[string]any)
			id, _ := em["id"].(string)
			ids = append(ids, id)
			used, files := asUint(em["used_bytes"]), int64(asUint(em["files"]))
			sum += used
			if q := asUint(em["quota_bytes"]); q != quota {
				t.Errorf("%s: %s quota_bytes = %d, want the pairing's %d in every entry", who, id, q, quota)
			}
			if int64(used) < disk[id] || int64(used) > disk[id]+4096*(files+1) {
				t.Errorf("%s: %s used_bytes = %d, files = %d, disk = %d", who, id, used, files, disk[id])
			}
		}
		if strings.Join(ids, ",") != strings.Join(wantIDs(idP, idD), ",") {
			t.Errorf("%s: repository ids %v, want %v", who, ids, wantIDs(idP, idD))
		}
		if dv.Quota != quota {
			t.Errorf("%s: %s quota_bytes = %d, want %d (not the sum over repositories)", who, key, dv.Quota, quota)
		}
		if dv.Used != sum {
			t.Errorf("%s: %s used_bytes = %d, want the sum of the repositories %d", who, key, dv.Used, sum)
		}
		for _, wn := range warningCodes(p) {
			if wn == "quota_mismatch" {
				t.Errorf("%s: false quota_mismatch warning", who)
			}
		}
	}
	waitFor(t, 60*time.Second, "A's my_data lists three repositories", func() string {
		p := a.rawPartner(b.name)
		dv := view(p, "my_data")
		if len(dv.Repos) != 3 {
			return "my_data: " + dump(dv.Raw)
		}
		for _, r := range dv.Repos {
			if !r.Initialized || r.LastSnapshot.IsZero() {
				return "a repository is not initialised yet: " + dump(dv.Raw)
			}
		}
		return ""
	})
	pa := a.rawPartner(b.name)
	check("A my_data", view(pa, "my_data"), pa, "my_data")
	// A's own sets carry their label in A's view (local), the default does
	// not, and each set entry has its repository URL.
	for _, e := range pa["my_data"].(map[string]any)["repositories"].([]any) {
		em := e.(map[string]any)
		switch id := em["id"].(string); id {
		case "default":
			if l, _ := em["label"].(string); l != "" {
				t.Errorf("default has the label %q", l)
			}
		case idP, idD:
			want := map[string]string{idP: "Photos", idD: "Documents"}[id]
			if l, _ := em["label"].(string); l != want {
				t.Errorf("set %s label = %q, want %q", id, l, want)
			}
			if u, _ := em["repo_url"].(string); !strings.HasSuffix(u, "/sets/"+id+"/") {
				t.Errorf("set %s repo_url = %q", id, u)
			}
		}
	}
	pb := b.rawPartner(a.name)
	check("B their_data", view(pb, "their_data"), pb, "their_data")
	// B never learns a label: its entries have none.
	for _, e := range pb["their_data"].(map[string]any)["repositories"].([]any) {
		if l, _ := e.(map[string]any)["label"].(string); l != "" {
			t.Errorf("B's view carries a label %q", l)
		}
	}
}

// warningCodes lists the codes of a raw partner's warnings.
func warningCodes(p map[string]any) []string {
	var out []string
	l, _ := p["warnings"].([]any)
	for _, e := range l {
		if m, ok := e.(map[string]any); ok {
			c, _ := m["code"].(string)
			out = append(out, c)
		}
	}
	return out
}

// TestSetsDefaultUnchanged (plan §8.3, §19.5): the bring-your-own restic
// repository at the forwarder's root and its repo_url work exactly as in
// M4 while sets exist next to it: the URL form is unchanged, the default
// repository lists only its own snapshots, and a restart of A keeps the
// URL and the data.
func TestSetsDefaultUnchanged(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	w.pair(b, a, 500_000_000, 500_000_000)
	before := a.partner(b.name).RepoURL
	if !regexp.MustCompile(`^rest:http://` + regexp.QuoteMeta(w.loopbackAddr(2)) + `:84\d\d/$`).MatchString(before) {
		t.Fatalf("repo_url %q is not the M4 form", before)
	}
	src := srcDir(t, 51)
	r := newRestic(t, before, "pw")
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)

	set := a.createSet("Photos", []string{srcDir(t, 52)}, b.name)
	id := setID(t, set)
	rs := newRestic(t, strings.TrimSuffix(before, "/")+"/sets/"+id+"/", setPassword(t, a.householdKey(), id))
	rs.must(time.Minute, "init")
	rs.must(time.Minute, "backup", srcDir(t, 53))

	if after := a.partner(b.name).RepoURL; after != before {
		t.Fatalf("repo_url changed when a set was created: %q -> %q", before, after)
	}
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("default repository snapshots: %s", out)
	}
	r.restoreAndCompare(src)
	r.must(2*time.Minute, "check")

	// Restart A: same URL, default repository still opens.
	port := a.status().Box.UDPPort
	a.stop()
	at := time.Now()
	a.cfg.UDPPort = &port
	a.start()
	a.waitPartner(b.name, 60*time.Second, at)
	if after := a.partner(b.name).RepoURL; after != before {
		t.Fatalf("repo_url changed across a restart: %q -> %q", before, after)
	}
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshots after the restart: %s", out)
	}
}

// TestSetsIsolation (§19.5.1, plan §4, §15.4): the URL can only choose a
// set id inside the caller's own area. A partner S that asks for another
// partner's set, with the right id or with traversal tricks, gets nothing
// and changes nothing; bad ids touch nothing; an unknown set is created
// only by ?create=true or a config upload; the same set id in two areas
// names two repositories.
func TestSetsIsolation(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.startStorageBox("Bob's Pi", 3)
	const quota = 200_000_000
	S := netstackPartner(t, w, b, quota)
	T := netstackPartner(t, w, b, quota)
	b8000 := net.JoinHostPort(S.boxAddr.String(), "8000")
	areaS, areaT := b.repoDir(S.pairingID), b.repoDir(T.pairingID)

	// T owns a set with a secret config.
	idT := newSetID(t)
	const secretT = "secret config of T's set"
	createSetRepo(t, T.dial, b8000, idT)
	if r, err := rawHTTP(T.dial, b8000, "POST", "/sets/"+idT+"/config", []byte(secretT), 20*time.Second); err != nil || r.Status != 200 {
		t.Fatalf("T's config: %+v, %v", r, err)
	}
	// S owns a set of its own.
	idS := newSetID(t)
	createSetRepo(t, S.dial, b8000, idS)
	const secretS = "config of S's set"
	if r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+idS+"/config", []byte(secretS), 20*time.Second); err != nil || r.Status != 200 {
		t.Fatalf("S's config: %+v, %v", r, err)
	}

	tBefore := dirListing(t, areaT)
	// 1. S asks for T's set, and for T's area, in every way.
	paths := []string{
		"/sets/" + idT + "/config",
		"/sets/" + idT + "/",
		"/sets/" + idT + "/keys/",
		"/sets/" + idT,
		"/sets/" + strings.ToUpper(idT) + "/config",
		"/sets/../" + T.pairingID + "/sets/" + idT + "/config",
		"/sets/%2e%2e/" + T.pairingID + "/sets/" + idT + "/config",
		"/sets/" + idS + "/../../" + T.pairingID + "/sets/" + idT + "/config",
		"/sets/" + idS + "/%2e%2e/%2e%2e/" + T.pairingID + "/sets/" + idT + "/config",
		"/sets/" + idS + "/..%2f..%2f" + T.pairingID + "/config",
		"/" + T.pairingID + "/sets/" + idT + "/config",
		"/repos/" + T.pairingID + "/sets/" + idT + "/config",
		"/sets//" + idT + "/config",
		"/sets/" + idT + "%2f..%2fconfig",
	}
	for _, method := range []string{"GET", "HEAD"} {
		for _, p := range paths {
			r, err := rawHTTP(S.dial, b8000, method, p, nil, 10*time.Second)
			if err != nil {
				continue // refused or closed is fine
			}
			if strings.Contains(r.Body, secretT) {
				t.Errorf("%s %s returned T's config", method, p)
			}
			if r.Status/100 == 2 {
				t.Errorf("%s %s answered %d", method, p, r.Status)
			}
		}
	}
	// 2. Writes aimed at T's set or at bad ids create and change nothing.
	sBefore := dirListing(t, areaS)
	for i, p := range []string{
		"/sets/" + idT + "/keys/",
		"/sets/" + idT + "/locks/",
		"/sets/../" + T.pairingID + "/sets/" + idT + "/snapshots/",
		"/sets/%2e%2e/" + T.pairingID + "/index/",
	} {
		obj, body := randObject(t, "data", 100+i)
		hash := obj[len("/data/"):]
		path := strings.TrimSuffix(p, "/") + "/" + hash
		if r, err := rawHTTP(S.dial, b8000, "POST", path, body, 10*time.Second); err == nil && r.Status/100 == 2 {
			t.Errorf("POST %s answered %d", path, r.Status)
		}
	}
	// An unknown id with the right shape: only create/config create it.
	idNew := newSetID(t)
	for _, probe := range []struct{ method, path string }{
		{"GET", "/sets/" + idNew + "/config"},
		{"HEAD", "/sets/" + idNew + "/config"},
		{"GET", "/sets/" + idNew + "/keys/"},
		{"GET", "/sets/" + idNew + "/"},
		{"DELETE", "/sets/" + idNew + "/config"},
	} {
		if r, err := rawHTTP(S.dial, b8000, probe.method, probe.path, nil, 10*time.Second); err == nil && r.Status != http.StatusNotFound && r.Status != http.StatusMethodNotAllowed && r.Status != http.StatusForbidden {
			t.Errorf("%s %s answered %d, want 404", probe.method, probe.path, r.Status)
		}
	}
	for _, typ := range []string{"data", "keys", "index", "snapshots"} {
		if st, err := put(t, S.dial, b8000, "/sets/"+idNew, typ, 200); err == nil && st/100 == 2 {
			t.Errorf("an upload of %s into the unknown set %s answered %d", typ, idNew, st)
		}
	}
	if _, err := os.Stat(filepath.Join(areaS, "sets", idNew)); err == nil {
		t.Errorf("a read or an object upload created the set %s", idNew)
	}
	// Bad ids, in each wrong shape: 404, and not even a directory.
	bad := []string{
		strings.ToUpper(idS), idS[:31], idS + "0", idS + "x", "default", "..", ".", "%2e%2e",
		strings.Repeat("g", 32), idS[:16] + "%2f" + idS[16:], "", "-" + idS[1:],
	}
	for _, id := range bad {
		for _, p := range []struct{ method, path string }{
			{"POST", "/sets/" + id + "/?create=true"},
			{"POST", "/sets/" + id + "/config"},
			{"GET", "/sets/" + id + "/config"},
		} {
			r, err := rawHTTP(S.dial, b8000, p.method, p.path, []byte("x"), 10*time.Second)
			if err == nil && r.Status/100 == 2 {
				t.Errorf("%s %s answered %d", p.method, p.path, r.Status)
			}
		}
	}
	if got := listing(filepath.Join(areaS, "sets")); strings.Join(got, " ") != idS {
		t.Errorf("S's sets/ holds %v after bad requests, want only %s", got, idS)
	}
	if got := dirListing(t, areaT); got != tBefore {
		t.Fatalf("T's area changed:\nbefore:\n%s\nafter:\n%s", tBefore, got)
	}
	if sBefore == "" {
		t.Fatal("empty listing of S's area")
	}

	// 3. The unknown set is created by ?create=true, and by a first config
	// upload, nothing else; S's own set is untouched by all of it.
	createSetRepo(t, S.dial, b8000, idNew)
	if _, err := os.Stat(filepath.Join(areaS, "sets", idNew, "keys")); err != nil {
		t.Errorf("?create=true did not create the set: %v", err)
	}
	idCfg := newSetID(t)
	if r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+idCfg+"/config", []byte("first upload"), 20*time.Second); err != nil || r.Status != 200 {
		t.Errorf("a first config upload to a new set: %+v, %v", r, err)
	} else if got, _ := os.ReadFile(filepath.Join(areaS, "sets", idCfg, "config")); string(got) != "first upload" {
		t.Errorf("config of the new set = %q", got)
	}

	// 4. The same set id in two areas is two repositories.
	if r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+idT+"/?create=true", nil, 20*time.Second); err != nil || r.Status != 200 {
		t.Fatalf("S creating a set with T's id: %+v, %v", r, err)
	}
	if r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+idT+"/config", []byte("S version"), 20*time.Second); err != nil || r.Status != 200 {
		t.Fatalf("S's config under T's id: %+v, %v", r, err)
	}
	if got, _ := os.ReadFile(filepath.Join(areaT, "sets", idT, "config")); string(got) != secretT {
		t.Errorf("T's set config = %q after S used the same id", got)
	}
	if got, _ := os.ReadFile(filepath.Join(areaS, "sets", idT, "config")); string(got) != "S version" {
		t.Errorf("S's set config = %q", got)
	}
	// Reading through each partner's own tunnel gives its own config.
	for _, c := range []struct {
		tp   tunnelPartner
		want string
	}{{S, "S version"}, {T, secretT}} {
		r, err := rawHTTP(c.tp.dial, b8000, "GET", "/sets/"+idT+"/config", nil, 10*time.Second)
		if err != nil || r.Status != 200 || r.Body != c.want {
			t.Errorf("GET /sets/<same id>/config = %+v, %v; want %q", r, err, c.want)
		}
	}
}

// TestSetsSharedQuota (§19.5.4, plan §9): quota and file allowance are
// per pairing, summed over the default repository and every set. Filling
// one set leaves less room for the next, concurrent uploads never push
// the total over the quota, and the control status reports the same
// pairing quota in every entry (never a quota per set).
func TestSetsSharedQuota(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.startStorageBox("Bob's Pi", 3)
	const quota = 1_000_000
	S := netstackPartner(t, w, b, quota)
	b8000 := net.JoinHostPort(S.boxAddr.String(), "8000")
	s1, s2 := newSetID(t), newSetID(t)
	createSetRepo(t, S.dial, b8000, s1)
	createSetRepo(t, S.dial, b8000, s2)

	mustPut := func(prefix string, n int, want int) {
		t.Helper()
		st, err := put(t, S.dial, b8000, prefix, "data", n)
		if err != nil || st != want {
			t.Fatalf("upload of %d bytes to %q = %d, %v; want %d", n, prefix, st, err, want)
		}
	}
	// Each of these alone fits in the quota; together they do not.
	mustPut("/sets/"+s1, 600_000, 200)
	mustPut("/sets/"+s2, 600_000, 507) // 1_200_000 > quota: shared, not per set
	mustPut("/sets/"+s2, 300_000, 200)
	mustPut("", 300_000, 507) // the default repository shares it too
	mustPut("", 60_000, 200)  // what is left (about 100 kB) still works

	st := controlStatus(t, S)
	repos := controlRepos(st)
	if got := strings.Join(repoIDs(repos), ","); got != strings.Join(wantIDs(s1, s2), ",") {
		t.Fatalf("control status repositories %v, want %v", repoIDs(repos), wantIDs(s1, s2))
	}
	var sum uint64
	for _, r := range repos {
		if q := asUint(r["quota_bytes"]); q != quota {
			t.Errorf("%v: quota_bytes = %d, want the pairing's %d in every entry", r["id"], q, quota)
		}
		sum += asUint(r["used_bytes"])
	}
	total, _ := st["total"].(map[string]any)
	if asUint(total["quota_bytes"]) != quota {
		t.Errorf("total.quota_bytes = %v, want %d", total["quota_bytes"], quota)
	}
	if asUint(total["used_bytes"]) != sum || sum > quota {
		t.Errorf("total.used_bytes = %v, sum of entries = %d, quota %d", total["used_bytes"], sum, quota)
	}
	if m, _ := st["max_sets"].(float64); m != 15 {
		t.Errorf("max_sets = %v, want 15", st["max_sets"])
	}
	if repos[1]["id"] == "default" || repos[0]["id"] != "default" {
		t.Errorf("default is not listed first: %v", repoIDs(repos))
	}

	// Concurrent uploads near the quota: only 200 or 507, never over.
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	prefixes := []string{"/sets/" + s1, "/sets/" + s2, ""}
	objs := make([]struct {
		path string
		body []byte
	}, 12)
	for i := range objs {
		objs[i].path, objs[i].body = randObject(t, "data", 70_000)
	}
	for i := range objs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := rawHTTP(S.dial, b8000, "POST", prefixes[i%3]+objs[i].path, objs[i].body, time.Minute)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				codes[-1]++
				return
			}
			codes[r.Status]++
		}()
	}
	wg.Wait()
	for c := range codes {
		if c != 200 && c != 507 {
			t.Errorf("a concurrent upload answered %d (counts %v), want only 200 or 507", c, codes)
		}
	}
	if codes[507] == 0 {
		t.Errorf("no concurrent upload was refused: %v", codes)
	}
	st = controlStatus(t, S)
	if used := asUint(st["total"].(map[string]any)["used_bytes"]); used > quota {
		t.Errorf("total used %d exceeds the quota %d after concurrent uploads", used, quota)
	}
	if disk := dirSize(t, b.repoDir(S.pairingID)); disk > quota {
		t.Errorf("%d bytes on disk exceed the quota %d", disk, quota)
	}
}

// TestSetsCap (§19.5.3): a partner may have 15 set repositories plus
// default, which is control.MaxRepositories (16). The 16th set is
// refused with 403 and nothing is created; the default repository and
// the existing sets keep working; control status lists all 16.
func TestSetsCap(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.startStorageBox("Bob's Pi", 3)
	S := netstackPartner(t, w, b, 500_000_000)
	b8000 := net.JoinHostPort(S.boxAddr.String(), "8000")
	area := b.repoDir(S.pairingID)

	var ids []string
	for i := 0; i < 15; i++ {
		id := newSetID(t)
		createSetRepo(t, S.dial, b8000, id)
		// A config too, as restic init uploads right after creating: a
		// set directory that holds no file is removed when the box
		// starts (§19.5.2), and these must survive the restart below.
		if r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+id+"/config", []byte("cfg"), 20*time.Second); err != nil || r.Status != http.StatusOK {
			t.Fatalf("config of set %d: %+v, %v", i, r, err)
		}
		ids = append(ids, id)
	}
	over := newSetID(t)
	r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+over+"/?create=true", nil, 20*time.Second)
	if err != nil || r.Status != http.StatusForbidden {
		t.Fatalf("the 16th set: %+v, %v; want 403", r, err)
	}
	if !strings.Contains(r.Body, "15 backup sets") {
		t.Errorf("403 body %q does not say the limit", r.Body)
	}
	if r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+over+"/config", []byte("cfg"), 20*time.Second); err != nil || r.Status != http.StatusForbidden {
		t.Errorf("a config upload creating the 16th set: %+v, %v; want 403", r, err)
	}
	if _, err := os.Stat(filepath.Join(area, "sets", over)); err == nil {
		t.Errorf("the refused 16th set was created on disk")
	}
	if got := len(listing(filepath.Join(area, "sets"))); got != 15 {
		t.Errorf("sets/ holds %d entries, want 15", got)
	}
	// The existing sets and the default repository still accept data.
	if st, err := put(t, S.dial, b8000, "/sets/"+ids[3], "data", 1000); err != nil || st != 200 {
		t.Errorf("upload to an existing set at the cap: %d, %v", st, err)
	}
	if st, err := put(t, S.dial, b8000, "", "data", 1000); err != nil || st != 200 {
		t.Errorf("upload to the default repository at the cap: %d, %v", st, err)
	}
	// Control status: default plus the 15, 16 entries (what an M5 client
	// accepts), and max_sets says 15.
	st := controlStatus(t, S)
	if got := strings.Join(repoIDs(controlRepos(st)), ","); got != strings.Join(wantIDs(ids...), ",") {
		t.Errorf("control status repositories:\n got %s\nwant %s", got, strings.Join(wantIDs(ids...), ","))
	}
	if n := len(controlRepos(st)); n != 16 {
		t.Errorf("%d entries, want 16", n)
	}
	// B restarts: the sets are registered again from disk, still 15.
	b.restart2()
	// (S's tunnel needs a moment to handshake with the restarted box.)
	waitFor(t, 60*time.Second, "the 16th set refused after a restart", func() string {
		r, err := rawHTTP(S.dial, b8000, "POST", "/sets/"+over+"/?create=true", nil, 5*time.Second)
		if err != nil {
			return err.Error()
		}
		if r.Status != http.StatusForbidden {
			t.Errorf("after a restart the 16th set answered %d, want 403", r.Status)
		}
		return ""
	})
	if got := len(listing(filepath.Join(area, "sets"))); got != 15 {
		t.Errorf("after a restart sets/ holds %d entries, want 15", got)
	}
}

// restart2 stops and starts a box without waiting for a partner (the
// scripted partners of the tests above cannot be waited for by name).
func (b *box) restart2() {
	b.w.t.Helper()
	port := b.status().Box.UDPPort
	b.stop()
	b.cfg.UDPPort = &port
	b.start()
}
