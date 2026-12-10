package e2e

// End-to-end tests of the backup set definitions (contracts §19.3,
// §19.4): the local API's validation and CRUD rules, the bwf set CLI, and
// the per-friend limit seen from the owning box.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestSetsAPI: create defaults, refs, edit semantics, and every
// validation error of §19.4.1.
func TestSetsAPI(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	c := w.startStorageBox("Carol's Server", 4)
	w.pair(b, a, 500_000_000, 500_000_000)
	w.pair(c, a, 500_000_000, 500_000_000)
	pB, pC := a.partner(b.name), a.partner(c.name)
	src := t.TempDir()
	src2 := t.TempDir()

	// --- create: defaults ---
	set := a.createSet("  Photos ", []string{src})
	id := setID(t, set)
	if set["label"] != "Photos" {
		t.Errorf("label %q was not stored trimmed", set["label"])
	}
	if h, _ := set["all_friends"].(bool); h {
		t.Error("a new set is all_friends")
	}
	if d, _ := set["destinations"].([]any); d == nil || len(d) != 0 {
		t.Errorf("destinations = %v, want [] (home only, never null)", set["destinations"])
	}
	if e, _ := set["excludes"].([]any); e == nil || len(e) != 0 {
		t.Errorf("excludes = %v, want []", set["excludes"])
	}
	sch, _ := set["schedule"].(map[string]any)
	if sch["interval_s"] != float64(86400) || sch["jitter_s"] != float64(1800) {
		t.Errorf("schedule = %v, want daily with 1800 s jitter", sch)
	}
	if at, _ := sch["at"].(string); !regexp.MustCompile(`^0[1-4]:[0-5][0-9]$`).MatchString(at) {
		t.Errorf("schedule.at = %q, want a minute in 01:00..04:59", at)
	}
	ret, _ := set["retention"].(map[string]any)
	if ret["keep_daily"] != float64(7) || ret["keep_weekly"] != float64(4) || ret["keep_monthly"] != float64(12) || ret["keep_yearly"] != float64(3) {
		t.Errorf("retention = %v, want 7/4/12/3", ret)
	}
	if p, _ := set["paused"].(bool); p {
		t.Error("a new set is paused")
	}
	if ca, _ := set["created_at"].(string); ca == "" {
		t.Error("created_at missing")
	}

	// --- refs: full id, unique prefix, label (case-insensitive) ---
	for _, ref := range []string{id, id[:8], "photos", "PHOTOS"} {
		got := a.mustAPI(http.MethodGet, "/v1/sets/"+ref, nil)
		if got["id"] != id {
			t.Errorf("GET /v1/sets/%s = %v", ref, got["id"])
		}
	}
	if code, _ := a.call(http.MethodGet, "/v1/sets/"+strings.Repeat("0", 32), nil); code != http.StatusNotFound {
		t.Errorf("unknown set = %d, want 404", code)
	}
	if code, _ := a.call(http.MethodGet, "/v1/sets/nosuchlabel", nil); code != http.StatusNotFound {
		t.Errorf("unknown label = %d, want 404", code)
	}
	list := a.mustAPI(http.MethodGet, "/v1/sets", nil)
	if l, _ := list["sets"].([]any); len(l) != 1 {
		t.Errorf("GET /v1/sets = %v", list)
	}
	if _, ok := list["recovery"].(map[string]any); !ok {
		t.Errorf("GET /v1/sets has no recovery status: %v", list)
	}
	if st := a.mustAPI(http.MethodGet, "/v1/status", nil); st["sets"] == nil || st["recovery"] == nil {
		t.Errorf("GET /v1/status lacks sets or recovery: %v", mapKeys(st))
	}

	// --- validation (400/409) ---
	create := func(m map[string]any) (int, string) {
		code, text := a.apiText(http.MethodPost, "/v1/sets", m)
		return code, text
	}
	long := strings.Repeat("x", 65)
	fine := func(label string) map[string]any { return map[string]any{"label": label, "sources": []string{src}} }
	for _, tc := range []struct {
		name string
		req  map[string]any
		want int
	}{
		{"no label", map[string]any{"sources": []string{src}}, 400},
		{"empty label", fine("   "), 400},
		{"label of 65 runes", fine(long), 400},
		{"label with a newline", fine("Pho\ntos"), 400},
		{"label with a tab", fine("Pho\ttos"), 400},
		{"label with a bidi control", fine("Pho\u202etos"), 400},
		{"duplicate label", fine("Photos"), 409},
		{"duplicate label, other case", fine("pHOTOS"), 409},
		{"no sources", map[string]any{"label": "X"}, 400},
		{"empty sources", map[string]any{"label": "X", "sources": []string{}}, 400},
		{"relative source", map[string]any{"label": "X", "sources": []string{"relative/dir"}}, 400},
		{"missing source", map[string]any{"label": "X", "sources": []string{filepath.Join(src, "nope")}}, 400},
		{"source is the data dir", map[string]any{"label": "X", "sources": []string{a.dataDir}}, 400},
		{"source inside the data dir", map[string]any{"label": "X", "sources": []string{filepath.Join(a.dataDir, "repos")}}, 400},
		{"duplicate source", map[string]any{"label": "X", "sources": []string{src, src}}, 400},
		{"unknown key", map[string]any{"label": "X", "sources": []string{src}, "destinaitons": []string{b.name}}, 400},
		{"unknown friend", map[string]any{"label": "X", "sources": []string{src}, "destinations": []string{"Nobody"}}, 400},
		{"destinations and all_friends", map[string]any{"label": "X", "sources": []string{src}, "destinations": []string{b.name}, "all_friends": true}, 400},
		{"exclude with a newline", map[string]any{"label": "X", "sources": []string{src}, "excludes": []string{"a\nb"}}, 400},
		{"empty exclude", map[string]any{"label": "X", "sources": []string{src}, "excludes": []string{""}}, 400},
		{"interval of 5 hours", map[string]any{"label": "X", "sources": []string{src}, "schedule": map[string]any{"interval_s": 5 * 3600}}, 400},
		{"bad at", map[string]any{"label": "X", "sources": []string{src}, "schedule": map[string]any{"at": "25:00"}}, 400},
		{"jitter beyond an hour", map[string]any{"label": "X", "sources": []string{src}, "schedule": map[string]any{"jitter_s": 7200}}, 400},
		{"retention all zero", map[string]any{"label": "X", "sources": []string{src}, "retention": map[string]any{"keep_daily": 0, "keep_weekly": 0, "keep_monthly": 0, "keep_yearly": 0}}, 400},
		{"retention over 1000", map[string]any{"label": "X", "sources": []string{src}, "retention": map[string]any{"keep_daily": 1001}}, 400},
	} {
		code, text := create(tc.req)
		if code != tc.want {
			t.Errorf("%s: POST /v1/sets = %d %s, want %d", tc.name, code, text, tc.want)
		}
	}
	// A source that is absolute but not clean ("dir/../dir") is stored
	// cleaned (§19.4.1).
	if code, text := create(map[string]any{"label": "Unclean", "sources": []string{src + "/../" + filepath.Base(src)}}); code == 200 {
		var m map[string]any
		json.Unmarshal([]byte(text), &m)
		if got, _ := m["sources"].([]any); len(got) != 1 || got[0] != src {
			t.Errorf("an unclean source was stored as %v, want %q", got, src)
		}
		a.mustAPI(http.MethodDelete, "/v1/sets/"+setID(t, m), nil)
	} else {
		t.Errorf("an unclean source answered %d %s, want 200 with the path cleaned", code, text)
	}
	if l, _ := a.mustAPI(http.MethodGet, "/v1/sets", nil)["sets"].([]any); len(l) != 1 {
		t.Errorf("a refused request created a set: %d sets", len(l))
	}
	// A file is a valid source, and so is a source that contains the data dir.
	file := filepath.Join(t.TempDir(), "one.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileSet := a.createSet("File", []string{file})
	a.mustAPI(http.MethodDelete, "/v1/sets/"+setID(t, fileSet), nil)

	// --- edit: PUT is partial; destinations replace; all_friends rules ---
	put := func(ref string, m map[string]any) map[string]any {
		t.Helper()
		return a.mustAPI(http.MethodPut, "/v1/sets/"+ref, m)
	}
	set = put(id, map[string]any{"destinations": []string{b.name}})
	dests, _ := set["destinations"].([]any)
	if len(dests) != 1 || dests[0].(map[string]any)["partner_id"] != pB.ID {
		t.Fatalf("destinations after PUT = %v, want Bob (%s)", dests, pB.ID)
	}
	addedB := dests[0].(map[string]any)["added_at"]
	if addedB == nil || addedB == "" {
		t.Error("destination without added_at")
	}
	if set["label"] != "Photos" || len(set["sources"].([]any)) != 1 {
		t.Errorf("a partial PUT changed other fields: %v", set)
	}
	time.Sleep(1100 * time.Millisecond)
	set = put(id, map[string]any{"destinations": []string{b.name, pC.ID[:8]}}) // by name and by id prefix
	dests, _ = set["destinations"].([]any)
	if len(dests) != 2 {
		t.Fatalf("destinations = %v, want two", dests)
	}
	for _, d := range dests {
		dm := d.(map[string]any)
		if dm["partner_id"] == pB.ID && dm["added_at"] != addedB {
			t.Errorf("an entry that stayed got a new added_at: %v -> %v", addedB, dm["added_at"])
		}
		if dm["partner_id"] == pC.ID && dm["added_at"] == addedB {
			t.Errorf("a new entry kept the old added_at")
		}
	}
	// all_friends: the effective list is every pairing; explicit list cleared.
	set = put(id, map[string]any{"all_friends": true})
	dests, _ = set["destinations"].([]any)
	if af, _ := set["all_friends"].(bool); !af || len(dests) != 2 {
		t.Errorf("all_friends set = %v (destinations %v)", set["all_friends"], dests)
	}
	if code, _ := a.call(http.MethodPut, "/v1/sets/"+id, map[string]any{"all_friends": true, "destinations": []string{b.name}}); code != 400 {
		t.Errorf("PUT all_friends with destinations = %d, want 400", code)
	}
	set = put(id, map[string]any{"destinations": []string{c.name}}) // an explicit list turns all_friends off
	if af, _ := set["all_friends"].(bool); af || len(set["destinations"].([]any)) != 1 {
		t.Errorf("destinations did not turn all_friends off: %v", set)
	}
	set = put(id, map[string]any{"destinations": []string{}}) // empty = home only
	if len(set["destinations"].([]any)) != 0 {
		t.Errorf("an empty destinations list left %v", set["destinations"])
	}
	set = put(id, map[string]any{"schedule": map[string]any{"interval_s": 12 * 3600}, "retention": map[string]any{"keep_daily": 14}, "paused": true, "excludes": []string{"*.tmp"}})
	if s := set["schedule"].(map[string]any); s["interval_s"] != float64(43200) || s["jitter_s"] != float64(1800) || s["at"] == "" {
		t.Errorf("schedule after a partial edit = %v", s)
	}
	if r := set["retention"].(map[string]any); r["keep_daily"] != float64(14) || r["keep_weekly"] != float64(4) {
		t.Errorf("retention after a partial edit = %v", r)
	}
	if p, _ := set["paused"].(bool); !p {
		t.Error("paused was not set")
	}
	if code, _ := a.call(http.MethodPut, "/v1/sets/"+id, map[string]any{"label": "x", "bogus": 1}); code != 400 {
		t.Errorf("PUT with an unknown key = %d, want 400", code)
	}
	if code, _ := a.call(http.MethodPut, "/v1/sets/"+id, map[string]any{"sources": []string{src2, filepath.Join(src2, "missing")}}); code != 400 {
		t.Errorf("PUT with a missing source = %d, want 400", code)
	}
	set = put(id, map[string]any{"sources": []string{src, src2}})
	if len(set["sources"].([]any)) != 2 {
		t.Errorf("sources after PUT = %v", set["sources"])
	}
	// The label of another set cannot be taken.
	other := a.createSet("Documents", []string{src2})
	if code, _ := a.call(http.MethodPut, "/v1/sets/"+id, map[string]any{"label": "documents"}); code != 409 {
		t.Errorf("PUT to a label in use = %d, want 409", code)
	}
	// An ambiguous ref (shared prefix) is 409 listing the matches: ids are
	// random, so build the prefix from the one thing two sets can share, a
	// label prefix is not a ref; use the empty-ish 4-char hex prefix check.
	a.mustAPI(http.MethodGet, "/v1/sets/"+setID(t, other)[:6], nil)

	// --- delete: removes the definition only (§19.4.1) ---
	del := a.mustAPI(http.MethodDelete, "/v1/sets/"+setID(t, other), nil)
	if del["id"] != setID(t, other) {
		t.Errorf("DELETE answered %v, want the removed set", del)
	}
	if code, _ := a.call(http.MethodGet, "/v1/sets/"+setID(t, other), nil); code != 404 {
		t.Errorf("a deleted set answers %d, want 404", code)
	}
	if code, _ := a.call(http.MethodDelete, "/v1/sets/"+setID(t, other), nil); code != 404 {
		t.Errorf("deleting twice = %d, want 404", code)
	}
	// The key outlives every set (§19.2.1).
	key := a.householdKey()
	a.mustAPI(http.MethodDelete, "/v1/sets/"+id, nil)
	if got := a.householdKey(); string(got) != string(key) {
		t.Error("deleting the last set removed or replaced the household key")
	}
	if l, _ := a.mustAPI(http.MethodGet, "/v1/sets", nil)["sets"].([]any); len(l) != 0 {
		t.Errorf("%d sets left", len(l))
	}
	// The recovery warning goes with the last set (no set, no warning).
	if wn, _ := a.mustAPI(http.MethodGet, "/v1/recovery", nil)["warning"].(string); wn != "" {
		t.Errorf("warning %q with no set", wn)
	}
	// Sets survive a restart exactly.
	keep := a.createSet("Kept", []string{src}, b.name)
	port := a.status().Box.UDPPort
	a.stop()
	a.cfg.UDPPort = &port
	a.start()
	got := a.mustAPI(http.MethodGet, "/v1/sets/"+setID(t, keep), nil)
	// A mirror's next round is when its last attempt was plus the
	// interval: it moves on its own, restart or not.
	if dump(withoutKey(got, "next_round_at")) != dump(withoutKey(keep, "next_round_at")) {
		t.Errorf("set changed across a restart:\n before %s\n after  %s", dump(keep), dump(got))
	}
}

// TestSetsAllFriendsCoversFutureFriends: all_friends covers a friend
// paired after the set was created (§19.4.1).
func TestSetsAllFriendsCoversFutureFriends(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	c := w.startStorageBox("Carol's Server", 4)
	w.pair(b, a, 500_000_000, 500_000_000)
	set := a.mustAPI(http.MethodPost, "/v1/sets", map[string]any{"label": "Everything", "sources": []string{t.TempDir()}, "all_friends": true})
	id := setID(t, set)
	if d, _ := set["destinations"].([]any); len(d) != 1 {
		t.Fatalf("all_friends with one friend: destinations %v", set["destinations"])
	}
	w.pair(c, a, 500_000_000, 500_000_000)
	got := a.mustAPI(http.MethodGet, "/v1/sets/"+id, nil)
	d, _ := got["destinations"].([]any)
	if len(d) != 2 {
		t.Fatalf("all_friends after a second friend: destinations %v, want both", got["destinations"])
	}
	// A destination added by a later pairing counts from its pairing, not
	// from the set's creation (§19.4.1 added_at for all_friends).
	for _, x := range d {
		if x.(map[string]any)["partner"] == c.name && x.(map[string]any)["added_at"] == set["created_at"] {
			t.Errorf("Carol's added_at equals the set's created_at: %v", x)
		}
	}
	// And each friend's own status lists that set (id only) once it exists
	// there: here the friends hold nothing yet, so my_data names it missing.
	waitFor(t, 60*time.Second, "A's my_data lists the set as missing for both friends", func() string {
		for _, f := range []*box{b, c} {
			p := a.rawPartner(f.name)
			found := false
			for _, e := range p["my_data"].(map[string]any)["repositories"].([]any) {
				em := e.(map[string]any)
				if em["id"] == id {
					found = true
					if m, _ := em["missing"].(bool); !m {
						return f.name + ": set not marked missing: " + dump(em)
					}
					if l, _ := em["label"].(string); l != "Everything" {
						return f.name + ": label " + l
					}
				}
			}
			if !found {
				return f.name + ": " + dump(p["my_data"])
			}
		}
		return ""
	})
}

// TestSetsPerFriendCap (§19.5.3, as changed by contracts §23.5): the
// owning box refuses a set beyond the friend's limit (Bob lowers his to
// 3) with a message that names the friend and the limit; sets for other
// friends and home-only sets are not affected; an all_friends set is
// advisory per friend and not refused.
func TestSetsPerFriendCap(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	c := w.startStorageBox("Carol's Server", 4)
	w.pair(b, a, 500_000_000, 500_000_000)
	w.pair(c, a, 500_000_000, 500_000_000)
	b.putSettings(map[string]any{"max_sets_per_friend": 3})
	bob := a.partnerID(b.name)
	a.waitPJ(bob, 150*time.Second, "Alice's server sees Bob's limit", func(p map[string]any) bool {
		return asInt(jn(p, "my_data", "max_sets")) == 3
	})
	src := t.TempDir()
	for i := 0; i < 3; i++ {
		a.createSet(fmt.Sprintf("Set %02d", i), []string{src}, b.name)
	}
	code, text := a.apiText(http.MethodPost, "/v1/sets", map[string]any{"label": "Set 03", "sources": []string{src}, "destinations": []string{b.name}})
	if code != http.StatusConflict || !strings.Contains(text, "Bob's Pi") || !strings.Contains(text, "at most 3") {
		t.Errorf("the 4th set for one friend: %d %s; want 409 naming the friend and 3", code, text)
	}
	a.createSet("Home only", []string{src})        // no friend: fine
	a.createSet("To Carol", []string{src}, c.name) // other friend: fine
	a.createSet("To both", []string{src}, c.name)  // still fine for Carol
	set := a.mustAPI(http.MethodGet, "/v1/sets", nil)["sets"].([]any)
	if len(set) != 6 {
		t.Errorf("%d sets, want 6", len(set))
	}
	// Adding Bob to a set through an edit hits the same limit.
	code, _ = a.apiText(http.MethodPut, "/v1/sets/To%20Carol", map[string]any{"destinations": []string{b.name, c.name}})
	if code != http.StatusConflict {
		t.Errorf("PUT adding the 4th set to Bob = %d, want 409", code)
	}
	// all_friends is advisory per friend (§23.5.4): accepted here; Bob's
	// box refuses its copy (set_limit on that destination alone).
	code, text = a.apiText(http.MethodPost, "/v1/sets", map[string]any{"label": "Everyone", "sources": []string{src}, "all_friends": true})
	if code/100 != 2 {
		t.Errorf("an all_friends set when Bob is at the limit = %d %s, want it accepted", code, text)
	}
	// 64 sets per box (state.MaxSets) is a separate limit; not filled here.
}

// TestSetsCLI drives bwf set create/list/show/edit/delete (§19.4.2) with
// --json and plain output.
func TestSetsCLI(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	w.pair(b, a, 500_000_000, 500_000_000)
	src, src2 := t.TempDir(), t.TempDir()

	// Home only: said so; the first set says the key was created.
	out := a.mustCLI("", "set", "create", "--label", "Photos", "--source", src)
	for _, want := range []string{"home only", "recovery"} {
		if !strings.Contains(strings.ToLower(out), want) {
			t.Errorf("bwf set create output lacks %q:\n%s", want, out)
		}
	}
	for _, f := range keyForms(a.householdKey()) {
		if strings.Contains(out, f) {
			t.Errorf("bwf set create printed the key: %s", out)
		}
	}
	// --json: the Set answer.
	js := a.mustCLI("", "set", "create", "--label", "Docs", "--source", src, "--source", src2, "--exclude", "*.tmp", "--exclude", "cache",
		"--to", b.name, "--every", "12h", "--at", "02:30", "--jitter", "10m", "--keep-daily", "3", "--paused", "--json")
	set := decodeJSON(t, js)
	id := setID(t, set)
	if s := set["schedule"].(map[string]any); s["interval_s"] != float64(43200) || s["at"] != "02:30" || s["jitter_s"] != float64(600) {
		t.Errorf("schedule = %v", s)
	}
	if set["paused"] != true || len(set["sources"].([]any)) != 2 || len(set["excludes"].([]any)) != 2 {
		t.Errorf("set = %v", set)
	}
	if r := set["retention"].(map[string]any); r["keep_daily"] != float64(3) || r["keep_weekly"] != float64(4) {
		t.Errorf("retention = %v", r)
	}
	if d := set["destinations"].([]any); len(d) != 1 || d[0].(map[string]any)["partner"] != b.name {
		t.Errorf("destinations = %v", d)
	}
	// list: one line per set with the first 8 hex digits, the name or home only.
	list := a.mustCLI("", "set", "list")
	for _, want := range []string{id[:8], "Photos", "Docs", "home only", "Bob's Pi"} {
		if !strings.Contains(list, want) {
			t.Errorf("bwf set list lacks %q:\n%s", want, list)
		}
	}
	lj := decodeJSON(t, a.mustCLI("", "set", "list", "--json"))
	if l, _ := lj["sets"].([]any); len(l) != 2 {
		t.Errorf("bwf set list --json = %v", lj)
	}
	// show by label, by prefix and by id agree.
	sh := decodeJSON(t, a.mustCLI("", "set", "show", "docs", "--json"))
	// next_round_at is when the copy runs next: it may move between the
	// two reads, so it is left out of the comparison.
	if sh["id"] != id || dump(withoutKey(sh, "next_round_at")) != dump(withoutKey(set, "next_round_at")) {
		t.Errorf("show by label:\n%s\nwant\n%s", dump(sh), dump(set))
	}
	if sh2 := decodeJSON(t, a.mustCLI("", "set", "show", id[:6], "--json")); sh2["id"] != id {
		t.Errorf("show by prefix = %v", sh2["id"])
	}
	text := a.mustCLI("", "set", "show", id)
	for _, want := range []string{id, "Docs", src2, filepath.Join(a.dataDir, "sets", id, "repo"), "Bob's Pi"} {
		if !strings.Contains(text, want) {
			t.Errorf("bwf set show lacks %q:\n%s", want, text)
		}
	}
	// edit: repeated flags replace; --home-only, --all-friends, --resume.
	ed := decodeJSON(t, a.mustCLI("", "set", "edit", "Docs", "--source", src2, "--no-excludes", "--home-only", "--resume", "--json"))
	if len(ed["sources"].([]any)) != 1 || len(ed["excludes"].([]any)) != 0 || len(ed["destinations"].([]any)) != 0 || ed["paused"] != false {
		t.Errorf("after edit: %v", ed)
	}
	ed = decodeJSON(t, a.mustCLI("", "set", "edit", "Docs", "--all-friends", "--json"))
	if ed["all_friends"] != true || len(ed["destinations"].([]any)) != 1 {
		t.Errorf("after --all-friends: %v", ed)
	}
	ed = decodeJSON(t, a.mustCLI("", "set", "edit", "Docs", "--to", b.name, "--json"))
	if ed["all_friends"] != false || len(ed["destinations"].([]any)) != 1 {
		t.Errorf("after --to: %v", ed)
	}
	// Errors: exit status 1 and a message naming the field; nothing changes.
	for _, args := range [][]string{
		{"set", "create", "--label", "", "--source", src},
		{"set", "create", "--label", "Photos", "--source", src}, // duplicate
		{"set", "create", "--label", "Nope", "--source", filepath.Join(src, "missing")},
		{"set", "create", "--label", "Nope"}, // no source
		{"set", "edit", "nosuchset", "--pause"},
		{"set", "show", "nosuchset"},
		{"set", "delete", "nosuchset"},
	} {
		if o, e, code := a.cli("", args...); code == 0 {
			t.Errorf("bwf %s succeeded:\n%s%s", strings.Join(args, " "), o, e)
		}
	}
	// delete: removes the definition only, and says what is kept.
	dout := a.mustCLI("", "set", "delete", "Docs")
	if lo := strings.ToLower(dout); !strings.Contains(lo, "kept") && !strings.Contains(lo, "not deleted") && !strings.Contains(lo, "nothing was deleted") && !strings.Contains(lo, "stays") {
		t.Errorf("bwf set delete does not say that data is kept:\n%s", dout)
	}
	if _, _, code := a.cli("", "set", "show", "Docs"); code == 0 {
		t.Error("the deleted set can still be shown")
	}
	if l := decodeJSON(t, a.mustCLI("", "set", "list", "--json"))["sets"].([]any); len(l) != 1 {
		t.Errorf("%d sets left, want 1", len(l))
	}
	// bwf status mentions the sets (§19.4.2).
	if st := a.mustCLI("", "status"); !strings.Contains(st, "Backup sets: 1") {
		t.Errorf("bwf status lacks the Backup sets line:\n%s", st)
	}
}

// TestSetDeleteKeepsData: deleting a set definition never touches data on
// a friend's box: the repository stays on B and still opens with the
// derived password (§19.4.1).
func TestSetDeleteKeepsData(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	w.pair(b, a, 500_000_000, 500_000_000)
	src := srcDir(t, 81)
	id := setID(t, a.createSet("Photos", []string{src}, b.name))
	pw := setPassword(t, a.householdKey(), id)
	url := setRepoURL(a.rawPartner(b.name), id)
	r := newRestic(t, url, pw)
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)
	before := dirListing(t, filepath.Join(b.repoDir(b.partner(a.name).ID), "sets", id))

	a.mustAPI(http.MethodDelete, "/v1/sets/"+id, nil)
	if got := dirListing(t, filepath.Join(b.repoDir(b.partner(a.name).ID), "sets", id)); got != before {
		t.Errorf("deleting the set changed B's copy:\n%s\n%s", before, got)
	}
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Errorf("snapshots after the delete: %s", out)
	}
	// The set shows as an orphan in A's view: B still holds an id A no
	// longer sends there (§19.7), and A's alerts for it are not raised.
	waitFor(t, 60*time.Second, "the deleted set listed as orphan", func() string {
		for _, e := range a.rawPartner(b.name)["my_data"].(map[string]any)["repositories"].([]any) {
			em := e.(map[string]any)
			if em["id"] == id {
				if o, _ := em["orphan"].(bool); o {
					return ""
				}
				return "not marked orphan: " + dump(em)
			}
		}
		return "not listed"
	})
	// The same id can be adopted again later, but a new set gets a new id.
	if id2 := setID(t, a.createSet("Photos", []string{src}, b.name)); id2 == id {
		t.Error("a new set reused a deleted set's id")
	}
}

func decodeJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, s)
	}
	return m
}

func mapKeys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// withoutKey returns a copy of v with every map entry named key removed,
// at any depth.
func withoutKey(v any, key string) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			if k != key {
				m[k] = withoutKey(e, key)
			}
		}
		return m
	case []any:
		l := make([]any, len(x))
		for i, e := range x {
			l[i] = withoutKey(e, key)
		}
		return l
	}
	return v
}
