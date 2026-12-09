package e2e

// End-to-end tests of the household key and the recovery sheet
// (contracts §19.2, §19.4): the show and confirm flow through the real
// bwf CLI, the key's stability across a restart, password derivation
// against the contract's vectors, and the key never leaving the box other
// than on the sheet.

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/state"
)

// TestHouseholdVectors checks this package's re-implementation of the
// derivation and of the sheet against the known-answer vectors of §19.16,
// so that the other tests, which use it as an oracle, are anchored to the
// contract.
func TestHouseholdVectors(t *testing.T) {
	t.Parallel()
	keyA := make([]byte, 32)
	keyB := make([]byte, 32)
	for i := range keyA {
		keyA[i] = byte(i)
		keyB[i] = byte(255 - i)
	}
	idA := "000102030405060708090a0b0c0d0e0f"
	idB := "fedcba98765432100123456789abcdef"
	for _, v := range []struct {
		key      []byte
		id, want string
	}{
		{keyA, idA, "z7L8FTPVohxtbMOWpqyp1kUJQ6NEh5fQGUubOjmsoZw"},
		{keyA, idB, "C0XzDSZbr5VmwtiC33zHpGp4qjpVihaxVq0WV261_Ew"},
		{keyB, idA, "VkKbbWZtj3wpF_PUOQbFgbW6jigpS2SSHwicF9epo7c"},
		{keyB, idB, "Yy86poeR3wAN4Ezl4GhbjpGNS9m3ltjSx1ObrK1uyIg"},
	} {
		if got := setPassword(t, v.key, v.id); got != v.want {
			t.Errorf("password(%x.., %s) = %s, want %s", v.key[:2], v.id, got, v.want)
		}
	}
	rows, final := sheetOf(t, keyA)
	if got := strings.Join(rows[0][:], " "); got != "acorn album alley amber torch" {
		t.Errorf("key A row 1 = %q", got)
	}
	if got := strings.Join(rows[7][:], " "); got != "bottle bowl bread brick thunder" {
		t.Errorf("key A row 8 = %q", got)
	}
	if got := strings.Join(final[:], " "); got != "bench hawk" {
		t.Errorf("key A final = %q", got)
	}
	rows, final = sheetOf(t, keyB)
	if got := strings.Join(rows[0][:], " "); got != "zipper zebra yacht worm sponge" {
		t.Errorf("key B row 1 = %q", got)
	}
	if got := strings.Join(final[:], " "); got != "pocket brick" {
		t.Errorf("key B final = %q", got)
	}
}

// TestHouseholdRecoveryFlow: the recovery sheet from creation to
// confirmation, through the CLI and the local API (§19.2.4, §19.4.2).
func TestHouseholdRecoveryFlow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)

	// Nothing exists yet: no key, no warning (no set), and a sheet or a
	// challenge is refused (409), not made up.
	st := a.mustAPI(http.MethodGet, "/v1/recovery", nil)
	if init, _ := st["initialized"].(bool); init {
		t.Fatalf("a new server has a household key: %v", st)
	}
	for _, p := range []string{"/v1/recovery/sheet", "/v1/recovery/challenge"} {
		if code, _ := a.call(http.MethodPost, p, struct{}{}); code != http.StatusConflict {
			t.Errorf("POST %s without a key = %d, want 409", p, code)
		}
	}
	if rec, schema := a.recoveryOnDisk(); rec.HouseholdKey != "" || schema != state.SchemaVersion {
		t.Fatalf("fresh state: key %q, schema %d; want no key, schema %d", rec.HouseholdKey, schema, state.SchemaVersion)
	}

	// The first set creates the key, with one event, and the warning.
	src := t.TempDir()
	a.createSet("Photos", []string{src})
	key := a.householdKey()
	if fi, err := os.Stat(filepath.Join(a.dataDir, "state.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	countKind := func(kind string) int {
		n := 0
		evs, _ := a.mustAPI(http.MethodGet, "/v1/events", nil)["events"].([]any)
		for _, e := range evs {
			if m, ok := e.(map[string]any); ok && m["kind"] == kind {
				n++
			}
		}
		return n
	}
	if n := countKind("recovery"); n != 1 {
		t.Errorf("%d recovery events after the first set, want 1", n)
	}
	a.createSet("Documents", []string{src})
	if got := a.householdKey(); string(got) != string(key) {
		t.Fatal("the second set changed the household key")
	}
	if n := countKind("recovery"); n != 1 {
		t.Errorf("%d recovery events after the second set, want still 1", n)
	}
	st = a.mustAPI(http.MethodGet, "/v1/recovery", nil)
	warning, _ := st["warning"].(string)
	if init, _ := st["initialized"].(bool); !init || warning == "" {
		t.Fatalf("recovery after creating sets: %v, want initialized with a warning", st)
	}
	for _, args := range [][]string{{"status"}, {"set", "list"}, {"recovery"}} {
		if out := a.mustCLI("", args...); !strings.Contains(out, "not confirmed") {
			t.Errorf("bwf %s does not show the unconfirmed warning:\n%s", strings.Join(args, " "), out)
		}
	}
	// An explicit init now conflicts: the key is never regenerated.
	if code, _ := a.call(http.MethodPost, "/v1/recovery/init", struct{}{}); code != http.StatusConflict {
		t.Errorf("POST /v1/recovery/init with a key = %d, want 409", code)
	}
	if _, _, code := a.cli("", "recovery", "init"); code == 0 {
		t.Error("bwf recovery init succeeded although a key exists")
	}

	// The sheet is a POST only, and matches the key on disk.
	if code, text := a.apiText(http.MethodGet, "/v1/recovery/sheet", nil); code/100 == 2 || strings.Contains(text, "rows") {
		t.Errorf("GET /v1/recovery/sheet = %d %s; the sheet must be POST only", code, text)
	}
	sheet := a.mustAPI(http.MethodPost, "/v1/recovery/sheet", struct{}{})
	rows, final := sheetFromAPI(t, sheet)
	wantRows, wantFinal := sheetOf(t, key)
	if rows != wantRows || final != wantFinal {
		t.Errorf("sheet words:\n got %v %v\nwant %v %v", rows, final, wantRows, wantFinal)
	}
	if f, _ := sheet["format"].(float64); f != 1 {
		t.Errorf("sheet format = %v", sheet["format"])
	}
	text, _ := sheet["text"].(string)
	for _, want := range []string{"format 1", "Alice's NAS", strings.Join(wantRows[0][:4], " ")} {
		if !strings.Contains(text, want) {
			t.Errorf("printable sheet misses %q:\n%s", want, text)
		}
	}
	for _, f := range keyForms(key) {
		if strings.Contains(text, f) {
			t.Errorf("printable sheet contains the key as %q", f)
		}
	}
	// `bwf recovery show` prints the same sheet; --json is the answer.
	if out := a.mustCLI("", "recovery", "show"); !strings.Contains(out, strings.Join(wantRows[7][:4], " ")) || !strings.Contains(out, strings.Join(wantFinal[:], " ")) {
		t.Errorf("bwf recovery show:\n%s", out)
	}
	if out := a.mustCLI("", "recovery", "show", "--json"); !strings.Contains(out, `"rows"`) {
		t.Errorf("bwf recovery show --json:\n%s", out)
	}
	if rec, _ := a.recoveryOnDisk(); rec.SheetShownAt == "" || rec.SheetConfirmedAt != "" {
		t.Errorf("after show: shown %q confirmed %q", rec.SheetShownAt, rec.SheetConfirmedAt)
	}
	if n := countKind("recovery"); n != 1+3 { // key created, API show, CLI show x2
		t.Logf("recovery events after three shows: %d (one per show plus the key creation expected: 4)", n)
		if n < 4 {
			t.Errorf("only %d recovery events; every show records one (§19.2.4)", n)
		}
	}

	// --- confirmation, by API: challenge rules (§19.2.4) ---
	ch := a.mustAPI(http.MethodPost, "/v1/recovery/challenge", struct{}{})
	cid, _ := ch["challenge_id"].(string)
	pos := intList(ch["positions"])
	if len(cid) != 32 || len(pos) != 4 {
		t.Fatalf("challenge = %v", ch)
	}
	seen := map[int]bool{}
	for _, p := range pos {
		if p < 1 || p > 32 || seen[p] {
			t.Errorf("challenge positions %v: not 4 distinct numbers in 1..32", pos)
		}
		seen[p] = true
	}
	good := func(positions []int) []string {
		var out []string
		for _, p := range positions {
			out = append(out, keyWord(t, key, p))
		}
		return out
	}
	// not exactly 4 words: 400
	if code, _ := a.call(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": cid, "words": good(pos)[:3]}); code != http.StatusBadRequest {
		t.Errorf("confirm with 3 words = %d, want 400", code)
	}
	// one wrong word: the wrong position is named, the challenge stays valid
	bad := good(pos)
	bad[2] = otherWord(t, bad[2])
	code, res := a.call(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": cid, "words": bad})
	if code != 200 || res["confirmed"] != false || len(intList(res["wrong"])) != 1 || intList(res["wrong"])[0] != pos[2] {
		t.Fatalf("confirm with one wrong word = %d %v, want 200, confirmed false, wrong [%d]", code, res, pos[2])
	}
	if rec, _ := a.recoveryOnDisk(); rec.SheetConfirmedAt != "" {
		t.Fatal("a wrong confirmation set sheet_confirmed_at")
	}
	// the challenge is void after 5 failed attempts (4 more), then 409
	for i := 0; i < 4; i++ {
		a.call(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": cid, "words": bad})
	}
	if code, _ := a.call(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": cid, "words": good(pos)}); code != http.StatusConflict {
		t.Errorf("confirm after 5 failed attempts = %d, want 409 (even with the right words)", code)
	}
	// an unknown challenge id: 409
	if code, _ := a.call(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": strings.Repeat("0", 32), "words": good(pos)}); code != http.StatusConflict {
		t.Errorf("confirm with an unknown challenge = %d, want 409", code)
	}

	// --- confirmation, by CLI: a wrong word fails and is never echoed ---
	typed := ""
	out, code2 := a.cliConfirm(func(p int) string {
		w := keyWord(t, key, p)
		if typed == "" {
			typed = otherWord(t, w)
			return typed
		}
		return w
	})
	if code2 == 0 || strings.Contains(out, "Confirmed.") {
		t.Errorf("bwf recovery confirm with a wrong word: exit %d\n%s", code2, out)
	}
	if typed != "" && strings.Contains(out, typed) {
		t.Errorf("bwf recovery confirm echoed the typed word %q:\n%s", typed, out)
	}
	if rec, _ := a.recoveryOnDisk(); rec.SheetConfirmedAt != "" {
		t.Fatal("a wrong CLI confirmation set sheet_confirmed_at")
	}
	// Words are only read from stdin: an argv word is not accepted as an
	// answer (the command takes no arguments).
	if _, _, code := a.cli("", "recovery", "confirm", keyWord(t, key, 1)); code == 0 {
		t.Error("bwf recovery confirm accepted a word in its arguments")
	}
	// Right words, one in upper case and as its first four letters: accepted.
	first := true
	out, code2 = a.cliConfirm(func(p int) string {
		w := keyWord(t, key, p)
		if first && len(w) >= 4 {
			first = false
			return "  " + strings.ToUpper(w[:4]) + "  " // §19.2.3: four letters are enough
		}
		return w
	})
	if code2 != 0 || !strings.Contains(out, "Confirmed.") {
		t.Fatalf("bwf recovery confirm with the right words: exit %d\n%s", code2, out)
	}
	rec, _ := a.recoveryOnDisk()
	if rec.SheetConfirmedAt == "" {
		t.Fatal("state.json has no sheet_confirmed_at after a confirmation")
	}
	st = a.mustAPI(http.MethodGet, "/v1/recovery", nil)
	if c, _ := st["confirmed"].(bool); !c {
		t.Errorf("recovery status after confirming: %v", st)
	}
	if wn, _ := st["warning"].(string); wn != "" {
		t.Errorf("warning still shown after confirming: %q", wn)
	}
	for _, args := range [][]string{{"status"}, {"set", "list"}} {
		if o := a.mustCLI("", args...); strings.Contains(o, "not confirmed") {
			t.Errorf("bwf %s still warns after confirming:\n%s", strings.Join(args, " "), o)
		}
	}
	// Showing the sheet again does not clear the confirmation (§19.2.4).
	a.mustAPI(http.MethodPost, "/v1/recovery/sheet", struct{}{})
	if rec2, _ := a.recoveryOnDisk(); rec2.SheetConfirmedAt != rec.SheetConfirmedAt {
		t.Errorf("showing the sheet changed sheet_confirmed_at: %q -> %q", rec.SheetConfirmedAt, rec2.SheetConfirmedAt)
	}
	// After a restart the confirmation and the key are still there.
	port := a.status().Box.UDPPort
	a.stop()
	a.cfg.UDPPort = &port
	a.start()
	if rec3, _ := a.recoveryOnDisk(); rec3.SheetConfirmedAt != rec.SheetConfirmedAt || rec3.HouseholdKey != rec.HouseholdKey {
		t.Error("restart changed the recovery record")
	}
}

// TestHouseholdInitCLI: `bwf recovery init` creates the key without a
// set and prints the sheet; with no set there is no warning.
func TestHouseholdInitCLI(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startBox("Alice's NAS", nil)
	out := a.mustCLI("", "recovery", "init")
	key := a.householdKey()
	rows, _ := sheetOf(t, key)
	if !strings.Contains(out, strings.Join(rows[0][:4], " ")) {
		t.Errorf("bwf recovery init did not print the sheet:\n%s", out)
	}
	st := a.mustAPI(http.MethodGet, "/v1/recovery", nil)
	if init, _ := st["initialized"].(bool); !init {
		t.Errorf("recovery status after init: %v", st)
	}
	// The first set afterwards reuses the key.
	a.createSet("Photos", []string{t.TempDir()})
	if got := a.householdKey(); string(got) != string(key) {
		t.Error("creating the first set after an explicit init replaced the key")
	}
}

// TestHouseholdKeyAcrossRestart: the key, the sheet and every derived
// password survive a restart: a repository created before it opens after
// it with the password derived from the persisted key (§19.2).
func TestHouseholdKeyAcrossRestart(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHealthBox("Alice's NAS", 2)
	b := w.startHealthBox("Bob's Pi", 3)
	w.pair(b, a, 500_000_000, 500_000_000)
	src := srcDir(t, 61)
	id := setID(t, a.createSet("Photos", []string{src}, b.name))
	key := a.householdKey()
	pw := setPassword(t, key, id)
	url := setRepoURL(a.rawPartner(b.name), id)
	r := newRestic(t, url, pw)
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)
	sheetBefore := a.mustAPI(http.MethodPost, "/v1/recovery/sheet", struct{}{})["rows"]

	a.restart(b.name)
	b.waitPartner(a.name, 60*time.Second, time.Now().Add(-time.Minute)) // B sees A again too, as in TestStorageForwarder
	if got := a.householdKey(); string(got) != string(key) {
		t.Fatal("the household key changed across a restart")
	}
	if got := a.mustAPI(http.MethodPost, "/v1/recovery/sheet", struct{}{})["rows"]; dump(got) != dump(sheetBefore) {
		t.Errorf("the sheet changed across a restart")
	}
	// Same key and set id give the same password: the repository opens.
	r2 := newRestic(t, setRepoURL(a.rawPartner(b.name), id), setPassword(t, a.householdKey(), id))
	if out := r2.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshots after the restart: %s", out)
	}
	r2.restoreAndCompare(src)
	// A second set gets a different password from the same key.
	id2 := setID(t, a.createSet("Documents", []string{src}, b.name))
	if setPassword(t, key, id) == setPassword(t, key, id2) {
		t.Fatal("two sets derive the same password")
	}
	if got := a.householdKey(); string(got) != string(key) {
		t.Fatal("the second set changed the household key")
	}
}

// TestHouseholdKeyNeverLeaks: after the whole flow (key creation, sheet
// shown and confirmed, sets, restic traffic, alert settings) the key, in
// every encoding, and the derived passwords appear in no log, event,
// status, settings, diagnose, alert or set answer, nor on the partner's
// disk; they appear only in state.json and on the sheet as words (§19.2.1).
func TestHouseholdKeyNeverLeaks(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHealthBox("alice-nas", 2)
	b := w.startHealthBox("bob-pi", 3)
	w.pair(b, a, 500_000_000, 500_000_000)
	wh := newWebhook(t)
	a.putSettings(alertSettings(wh.URL, nil))

	src := srcDir(t, 71)
	set := a.createSet("Photos", []string{src}, b.name)
	id := setID(t, set)
	key := a.householdKey()
	secrets := append(keyForms(key), setPassword(t, key, id))
	r := newRestic(t, setRepoURL(a.rawPartner(b.name), id), setPassword(t, key, id))
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)

	// A third box creates its key by an explicit "bwf recovery init"
	// rather than with a first set: the other creation path, checked the
	// same way (its logs are in w.logs too).
	c := w.startHealthBox("carol-box", 4)
	c.mustCLI("", "recovery", "init")
	keyC := c.householdKey()
	secrets = append(secrets, keyForms(keyC)...)

	a.mustAPI(http.MethodPost, "/v1/recovery/sheet", struct{}{})
	ch := a.mustAPI(http.MethodPost, "/v1/recovery/challenge", struct{}{})
	var typed []string
	for _, p := range intList(ch["positions"]) {
		typed = append(typed, keyWord(t, key, p))
	}
	// One wrong attempt first (three right words), then the right words:
	// neither attempt's event or log line may hold a typed word.
	wrongTyped := slices.Clone(typed)
	wrongTyped[0] = otherWord(t, wrongTyped[0])
	a.mustAPI(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": ch["challenge_id"], "words": wrongTyped})
	a.mustAPI(http.MethodPost, "/v1/recovery/confirm", map[string]any{"challenge_id": ch["challenge_id"], "words": typed})
	a.mustCLI("", "status")
	a.mustCLI("", "set", "list")
	a.mustCLI("", "set", "show", "Photos")
	time.Sleep(8 * time.Second) // status polls and liveness both ways

	answers := map[string]string{}
	for _, c := range []struct {
		box  *box
		path string
	}{
		{a, "/v1/status"}, {a, "/v1/settings"}, {a, "/v1/events"}, {a, "/v1/alerts"},
		{a, "/v1/sets"}, {a, "/v1/sets/" + id}, {a, "/v1/recovery"}, {a, "/v1/diagnose"},
		{a, "/v1/partners/" + b.name},
		{b, "/v1/status"}, {b, "/v1/settings"}, {b, "/v1/events"}, {b, "/v1/alerts"}, {b, "/v1/diagnose"},
		{b, "/v1/partners/" + a.name},
		{c, "/v1/status"}, {c, "/v1/events"}, {c, "/v1/recovery"}, {c, "/v1/diagnose"},
	} {
		code, text := c.box.apiText(http.MethodGet, strings.ReplaceAll(c.path, " ", "%20"), nil)
		if code/100 != 2 {
			t.Errorf("%s GET %s = %d", c.box.name, c.path, code)
		}
		answers[c.box.name+" GET "+c.path] = text
	}
	for name, text := range map[string]string{
		"bwf status":   a.mustCLI("", "status"),
		"bwf set list": a.mustCLI("", "set", "list", "--json"),
		"bwf set show": a.mustCLI("", "set", "show", "Photos", "--json"),
		"bwf recovery": a.mustCLI("", "recovery", "--json"),
		"all logs":     w.logs.String(),
		"webhook":      dump(wh.all()),
	} {
		answers[name] = text
	}
	for where, text := range answers {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("a secret (%d chars) appears in %s", len(s), where)
			}
		}
	}
	// The typed confirmation words are key words: no answer, event or log
	// holds them as a list (the unit test TestRecoveryFlow checks the
	// failed attempt's event text exactly).
	for where, text := range answers {
		for _, list := range [][]string{typed, wrongTyped} {
			for _, f := range []string{strings.Join(list, " "), strings.Join(list, ","), `"` + strings.Join(list, `","`) + `"`} {
				if strings.Contains(text, f) {
					t.Errorf("the typed confirmation words appear in %s", where)
				}
			}
		}
	}
	// The partner's disk and state never hold the key or a password.
	forms := map[string]string{}
	for i, s := range secrets {
		forms[string(rune('a'+i))] = s
	}
	if hits := treeContains(t, b.dataDir, forms); len(hits) > 0 {
		t.Errorf("secrets on B's disk: %v", hits)
	}
	// A's own disk holds the key only in state.json (and no password).
	hits := treeContains(t, a.dataDir, map[string]string{"pw": setPassword(t, key, id)})
	if len(hits) > 0 {
		t.Errorf("a set password is stored on A's disk: %v", hits)
	}
	for _, h := range treeContains(t, a.dataDir, map[string]string{"key": keyForms(key)[0]}) {
		if !strings.HasPrefix(h, "key in state.json") {
			t.Errorf("the household key is stored outside state.json: %s", h)
		}
	}
}

// otherWord returns a list word different from w and from its first-four-
// letter neighbours, to type as a wrong answer.
func otherWord(t *testing.T, w string) string {
	t.Helper()
	l := words(t)
	for _, c := range l {
		if c != w && !strings.HasPrefix(c, w[:min(4, len(w))]) {
			return c
		}
	}
	t.Fatal("no other word")
	return ""
}

// intList converts a decoded JSON array of numbers.
func intList(v any) []int {
	var out []int
	l, _ := v.([]any)
	for _, e := range l {
		f, _ := e.(float64)
		out = append(out, int(f))
	}
	return out
}
