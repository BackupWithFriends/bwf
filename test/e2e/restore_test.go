package e2e

// Restore and household recovery (contracts §19.12).

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// restoreTarget returns a path inside a fresh temp dir that does not
// exist yet (§19.12: the target must not exist or be an empty directory).
func restoreTarget(t *testing.T) string {
	return filepath.Join(t.TempDir(), "restored")
}

// TestRestoreLocalAndFriend: `bwf restore` from the local repository and
// from B's mirror (through the tunnel, with the derived password) into
// fresh directories equals the source byte for byte; an older snapshot
// restores the older tree; --include restores only that path; a target
// that is not empty or lies in the data directory is refused; restoring
// from a friend does not change the friend's copy.
func TestRestoreLocalAndFriend(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startS2Box("alice-nas", 2, nil)
	b := w.startS2Box("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)

	src := filepath.Join(t.TempDir(), "src")
	genTree(t, src, 1_200_000, 71)
	id := setID(t, a.createSet("Restorable", []string{src}, b.name))
	a.backupNow(id)
	v1 := filepath.Join(t.TempDir(), "v1")
	copyTreeCP(t, src, v1)
	remote := remoteSet(b, a.name, id)
	a.waitMirrored(id, remote, 90*time.Second)

	addFile(t, src, "third.bin", 250_000)
	a.backupNow(id)
	a.waitMirrored(id, remote, 90*time.Second)

	// bwf snapshots, both places, with the label tag.
	list := func(from string) []map[string]any {
		out := a.mustCLI("", "snapshots", "Restorable", "--from", from, "--json")
		var m struct {
			Snapshots []map[string]any `json:"snapshots"`
		}
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("bwf snapshots --json: %v\n%s", err, out)
		}
		return m.Snapshots
	}
	for _, from := range []string{"local", b.name} {
		l := list(from)
		if len(l) < 2 {
			t.Fatalf("snapshots from %s: %v", from, l)
		}
		for _, s := range l {
			if s["id"] == nil || s["time"] == nil || s["paths"] == nil {
				t.Errorf("snapshot entry %v lacks id, time or paths (§19.12)", s)
			}
			if lbl, _ := s["tags_label"].(string); lbl != "Restorable" {
				t.Errorf("snapshot entry %v: tags_label = %q, want the label read from the bwf-label tag", s, lbl)
			}
		}
	}
	mirrorBefore := objectNames(remote)

	for _, from := range []string{"local", b.name} {
		target := restoreTarget(t)
		out := a.mustCLI("", "restore", id, "--from", from, "--target", target, "--wait")
		if strings.Contains(out, setPassword(t, a.householdKey(), id)) {
			t.Fatalf("restore output leaks: %s", out)
		}
		compareTrees(t, src, filepath.Join(target, filepath.Base(src)))
	}

	// An older snapshot, from the friend, restores the older tree.
	snaps := list(b.name)
	sort.Slice(snaps, func(i, j int) bool { return snaps[i]["time"].(string) < snaps[j]["time"].(string) })
	oldest := snaps[0]["id"].(string)
	target := restoreTarget(t)
	a.mustCLI("", "restore", "Restorable", "--from", b.name, "--snapshot", oldest, "--target", target, "--wait")
	compareTrees(t, v1, filepath.Join(target, filepath.Base(src)))

	// --include: one file only.
	target = restoreTarget(t)
	one := filepath.Join(src, "third.bin")
	a.mustCLI("", "restore", id, "--from", "local", "--target", target, "--include", one, "--wait")
	got, err := os.ReadFile(filepath.Join(target, filepath.Base(src), "third.bin"))
	want, _ := os.ReadFile(one)
	if err != nil || string(got) != string(want) {
		t.Errorf("--include did not restore %s: %v", one, err)
	}
	var files int
	filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files++
		}
		return nil
	})
	if files != 1 {
		t.Errorf("--include restored %d files, want 1", files)
	}

	// Refusals: a destination that is not empty (the target may hold
	// other things, §19.10), target inside the data directory.
	busy := t.TempDir()
	os.MkdirAll(filepath.Join(busy, filepath.Base(src)), 0o700)
	os.WriteFile(filepath.Join(busy, filepath.Base(src), "x"), []byte("x"), 0o600)
	if _, e, code := a.cli("", "restore", id, "--from", "local", "--target", busy, "--wait"); code == 0 {
		t.Errorf("restore into a non-empty directory succeeded (stderr %q)", e)
	}
	if _, e, code := a.cli("", "restore", id, "--from", "local", "--target", filepath.Join(a.dataDir, "out"), "--wait"); code == 0 {
		t.Errorf("restore into the data directory succeeded (stderr %q)", e)
	}
	if _, e, code := a.cli("", "restore", id, "--from", "local", "--target", "relative/dir", "--wait"); code == 0 {
		t.Errorf("restore into a relative target succeeded (stderr %q)", e)
	}

	// The API: async job, one at a time per box.
	target = restoreTarget(t)
	_, job := a.call(http.MethodPost, "/v1/sets/"+id+"/restore", map[string]any{"from": b.name, "snapshot": "latest", "target": target})
	jid, _ := job["id"].(string)
	if jid == "" {
		t.Fatalf("POST /v1/sets/{ref}/restore returned no job id: %v", job)
	}
	waitFor(t, 2*time.Minute, "the restore job", func() string {
		j := a.mustAPI(http.MethodGet, "/v1/restores/"+jid, nil)
		switch j["state"] {
		case "done":
			if j["set_id"] != id || asUint(j["files"]) == 0 || asUint(j["bytes"]) == 0 || asTime(j["ended_at"]).IsZero() {
				t.Errorf("finished job lacks fields: %v", j)
			}
			return ""
		case "failed":
			t.Fatalf("restore job failed: %v", j)
		}
		return dump(j)
	})
	compareTrees(t, src, filepath.Join(target, filepath.Base(src)))

	// Read only: B's copy is as before (locks aside).
	if m := missingFrom(mirrorBefore, objectNames(remote)); len(m) > 0 {
		t.Errorf("restoring from B removed objects there: %v", m)
	}
	if n := len(objectNames(remote)); n != len(mirrorBefore) {
		t.Errorf("restoring from B changed the object count on B: %d -> %d", len(mirrorBefore), n)
	}
}

// TestRestoreHouseholdRecovery: §19.12. A box that has lost its household
// key and its sets (state.json blanked, the pairing kept; M7 would map a
// new device onto the old pairing) imports the key from the 42 words of
// the recovery sheet, lists A's sets on B with their labels (read from
// the encrypted snapshot tags), adopts one and restores it from B. It
// also checks: a mistyped sheet is refused with positions, never words; a
// miscopied row check word is accepted; no new key is made while
// <data>/sets holds a repository; and the offline `bwf recovery
// password` plus plain restic open a copy of B's mirror directory.
func TestRestoreHouseholdRecovery(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startS2Box("alice-nas", 2, nil)
	b := w.startS2Box("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)

	src, srcHome := srcDir(t, 81), srcDir(t, 82)
	idPhotos := setID(t, a.createSet("Photos", []string{src}, b.name))
	idHome := setID(t, a.createSet("HomeOnly", []string{srcHome}))
	a.backupNow(idPhotos)
	a.backupNow(idHome)
	remote := remoteSet(b, a.name, idPhotos)
	a.waitMirrored(idPhotos, remote, 90*time.Second)

	key := a.householdKey()
	sheet := a.mustAPI(http.MethodPost, "/v1/recovery/sheet", map[string]any{})
	rows, final := sheetFromAPI(t, sheet)
	var sheetWords []string
	for _, r := range rows {
		sheetWords = append(sheetWords, r[:]...)
	}
	sheetWords = append(sheetWords, final[:]...)
	if len(sheetWords) != 42 {
		t.Fatalf("the sheet has %d words", len(sheetWords))
	}
	stdin := func(ws []string) string { return strings.Join(ws, "\n") + "\n" }

	// --- Phase 1: the rollback case of §19.3.3. The key is gone, the
	// repositories under <data>/sets/ are not.
	a.wipeHousehold(true, b.name)
	if rec, _ := a.recoveryOnDisk(); rec.HouseholdKey != "" {
		t.Fatalf("the wipe left a key")
	}
	code, text := a.apiText(http.MethodPost, "/v1/sets", map[string]any{"label": "Fresh", "sources": []string{src}})
	if code != http.StatusConflict || !strings.Contains(text, "recovery import") {
		t.Errorf("creating a set with a repository under <data>/sets and no key = %d %s, want 409 pointing to `bwf recovery import`", code, text)
	}
	code, text = a.apiText(http.MethodPost, "/v1/recovery/init", map[string]any{})
	if code != http.StatusConflict {
		t.Errorf("recovery init with a repository under <data>/sets and no key = %d %s, want 409", code, text)
	}
	if rec, _ := a.recoveryOnDisk(); rec.HouseholdKey != "" {
		t.Fatalf("a new household key was made although <data>/sets holds repositories")
	}

	// A wrong key word: refused with its row, never with words.
	bad := slices.Clone(sheetWords)
	wl := words(t)
	subst := wl[(int(key[4])+1)%256]
	bad[5] = subst // word 6 on the sheet: row 2, word 1 (key word 5)
	code, text = a.apiText(http.MethodPost, "/v1/recovery/import", map[string]any{"words": bad})
	if code != http.StatusBadRequest {
		t.Errorf("import with a wrong key word = %d %s, want 400", code, text)
	}
	if regexp.MustCompile(`\b`+subst+`\b`).MatchString(text) || strings.Contains(text, wl[key[4]]) {
		t.Errorf("the refusal repeats a word: %s", text)
	}
	if rec, _ := a.recoveryOnDisk(); rec.HouseholdKey != "" {
		t.Fatalf("a refused import stored a key")
	}
	// Too few words, through the CLI too.
	if _, _, c := a.cli(stdin(sheetWords[:41]), "recovery", "import"); c == 0 {
		t.Errorf("import of 41 words succeeded")
	}
	// The right words, from standard input, with a miscopied row check
	// word (row 2's check word is word 10): accepted, position reported.
	typo := slices.Clone(sheetWords)
	typo[9] = wl[(slices.Index(wl, typo[9])+1)%256]
	out, e, c := a.cli(stdin(typo), "recovery", "import")
	if c != 0 {
		t.Fatalf("bwf recovery import: exit %d\n%s\n%s", c, out, e)
	}
	if !strings.Contains(out+e, "10") {
		t.Errorf("the import does not report the miscopied check word at position 10:\n%s%s", out, e)
	}
	if !a.mustAPI(http.MethodGet, "/v1/recovery", nil)["confirmed"].(bool) {
		t.Errorf("typing the whole sheet must confirm it (§19.12)")
	}
	if got := a.householdKey(); string(got) != string(key) {
		t.Fatalf("the imported key differs from the original")
	}
	// A second import is refused (a key exists).
	if code, _ := a.apiText(http.MethodPost, "/v1/recovery/import", map[string]any{"words": sheetWords}); code != http.StatusConflict {
		t.Errorf("import over an existing key = %d, want 409", code)
	}
	// The old local repository opens with the imported key.
	a.localRestic(t, idPhotos).must(2*time.Minute, "check")

	// --- Phase 2: the box lost its repositories too.
	a.wipeHousehold(false, b.name)
	if dirExists(filepath.Join(a.dataDir, "sets")) {
		t.Fatal("sets/ is still there")
	}
	// Word 42 miscopied (§19.12): every row checks but the final words do
	// not, so the key is tried on B's copy and accepted with a notice. (A
	// review found it was always refused: the box's own key, which it does
	// not have yet, was looked up first.)
	final42 := slices.Clone(sheetWords)
	final42[41] = wl[(slices.Index(wl, final42[41])+1)%256]
	var imported map[string]any
	waitFor(t, 60*time.Second, "import with word 42 miscopied", func() string {
		code, text := a.apiText(http.MethodPost, "/v1/recovery/import", map[string]any{"words": final42})
		if code != 200 {
			return fmt.Sprintf("%d %s", code, text)
		}
		json.Unmarshal([]byte(text), &imported)
		return ""
	})
	if n, _ := imported["notice"].(string); !strings.Contains(n, "41 or 42") {
		t.Errorf("import with word 42 miscopied: notice %q", n)
	}
	if got := a.householdKey(); string(got) != string(key) {
		t.Fatalf("the imported key differs from the original")
	}

	// remote-sets: B's sets with their labels and the time of the newest
	// snapshot; the home-only set is not there.
	var rs string
	waitFor(t, 60*time.Second, "remote-sets", func() string {
		code, rs = a.apiText(http.MethodGet, "/v1/recovery/remote-sets", nil)
		if code != 200 {
			return rs
		}
		if !strings.Contains(rs, idPhotos) || !strings.Contains(rs, "Photos") {
			return rs
		}
		return ""
	})
	if strings.Contains(rs, idHome) || strings.Contains(rs, "HomeOnly") {
		t.Errorf("remote-sets lists the home-only set: %s", rs)
	}
	if !regexp.MustCompile(`20\d\d-\d\d-\d\dT`).MatchString(rs) {
		t.Errorf("remote-sets has no snapshot time: %s", rs)
	}
	cliRS := a.mustCLI("", "recovery", "remote-sets")
	if !strings.Contains(cliRS, "Photos") || !strings.Contains(cliRS, idPhotos[:8]) {
		t.Errorf("bwf recovery remote-sets:\n%s", cliRS)
	}
	// Nothing in the answers carries a password or the key.
	pw := setPassword(t, key, idPhotos)
	for _, s := range append(keyForms(key), pw) {
		if strings.Contains(rs, s) || strings.Contains(cliRS, s) {
			t.Errorf("remote-sets leaks a secret")
		}
	}

	// Restore straight from B without a definition is not what the
	// contract offers (a set ref is needed), so adopt first.
	code, text = a.apiText(http.MethodPost, "/v1/recovery/adopt", map[string]any{"partner": b.name, "set_id": idPhotos})
	if code/100 != 2 {
		t.Fatalf("adopt = %d %s", code, text)
	}
	var adopted map[string]any
	json.Unmarshal([]byte(text), &adopted)
	if adopted["id"] != idPhotos || adopted["label"] != "Photos" || adopted["paused"] != true {
		t.Errorf("adopted set = %v, want id, label Photos, paused", adopted)
	}
	if srcs, _ := adopted["sources"].([]any); len(srcs) != 1 || srcs[0] != src {
		t.Errorf("adopted sources = %v, want [%s] (from the newest snapshot)", adopted["sources"], src)
	}
	if ds, _ := adopted["destinations"].([]any); len(ds) != 1 {
		t.Errorf("adopted destinations = %v, want [bob-pi]", adopted["destinations"])
	}
	if code, _ := a.apiText(http.MethodPost, "/v1/recovery/adopt", map[string]any{"partner": b.name, "set_id": idPhotos}); code != http.StatusConflict {
		t.Errorf("adopting twice = %d, want 409", code)
	}

	// The family's photos, back from B, byte for byte.
	target := restoreTarget(t)
	a.mustCLI("", "restore", "Photos", "--from", b.name, "--target", target, "--wait")
	compareTrees(t, src, filepath.Join(target, filepath.Base(src)))
	if code, _ := a.apiText(http.MethodGet, "/v1/sets/"+idPhotos+"/snapshots?from="+b.name, nil); code != 200 {
		t.Errorf("GET snapshots from the friend = %d", code)
	}

	// --- Offline: the sheet and a copy of B's directory are enough.
	offline, e, c := a.cli(stdin(sheetWords), "recovery", "password", idPhotos)
	if c != 0 {
		t.Fatalf("bwf recovery password: exit %d\n%s\n%s", c, offline, e)
	}
	if !strings.Contains(offline, pw) {
		t.Fatalf("bwf recovery password did not print the set's password (§19.2.2):\n%s", offline)
	}
	cp := filepath.Join(t.TempDir(), "copy")
	copyTreeCP(t, remote, cp)
	plain := newRestic(t, cp, pw)
	plain.must(2*time.Minute, "check")
	snaps := snapshotsJSON(t, plain)
	tags, _ := snaps[len(snaps)-1]["tags"].([]any)
	if !slices.Contains(tags, any("bwf-label:"+base64.RawURLEncoding.EncodeToString([]byte("Photos")))) {
		t.Errorf("plain restic does not see the label tag: %v", tags)
	}
	plain.restoreAndCompare(src)
}
