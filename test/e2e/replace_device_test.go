package e2e

// Replace device and recovery onto a new box (contracts §22.4, §22.5,
// §22.8; plan §11 and §18: "If one box is destroyed, its owner can
// restore everything onto a new machine with their friend's help and
// their restic password").

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestReplaceDevice is the whole story of §22.5.1 with real restic:
//
//  1. A mirrors two sets to B; B mirrors one set to A; A registered its
//     recovery identity at B; A asked B for 45 days and froze its data.
//  2. A's data directory is lost. B's box notices (unreachable alert).
//  3. A new box A2 imports the recovery sheet (42 words, nothing else),
//     accepts B's replace invite; B sees a candidate whose proof is
//     verified and whose six words match A2's; nothing changes on B until
//     B confirms (the old key stays the peer).
//  4. After B's confirmation: B's pairing keeps its id, area and holds;
//     the key is A2's; A2 connects, adopts the hold setting and the
//     freeze of the old box, and can lift the freeze.
//  5. A2 lists both sets with their labels, adopts them (resume is
//     refused), restores both from B byte for byte, brings Photos home
//     (fetch + restic check), resumes, backs up again and the mirror to B
//     continues, with the old snapshots still there.
//  6. B's own set, which was on A's lost box, is copied to A2 again without
//     a click (the copies_lost warning shows and then clears).
//  7. The old A, started on its saved data directory, is refused: it
//     learns "replaced" from the retired blob, shows replaced_elsewhere,
//     never completes a handshake and reads nothing.
func TestReplaceDevice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := newHousehold(t, w, nil)
	a, b := h.a, h.b
	key := a.householdKey()
	secrets := append(keyForms(key), strings.Join(h.words, " "))

	// A's wishes at B, which the replacement must inherit (§22.5.6).
	a.mustSetHold(b.name, map[string]any{"days": 45})
	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	b.waitHoldArea(a.name, "here", 60*time.Second, "B learns A's 45 days and freeze", func(x map[string]any) bool {
		return asBool(x["frozen_by_owner"]) && holdValue(x["effective"]) == "45d"
	})
	// What B holds of A's, to compare after the swap.
	areaB := b.repoDir(h.bPID)
	before := map[string]int{
		h.idP: len(objectNames(filepath.Join(areaB, "sets", h.idP))),
		h.idD: len(objectNames(filepath.Join(areaB, "sets", h.idD))),
	}
	oldKey := publicKeyOf(b.mustPJ(h.bPID))

	// --- 2. The box is lost.
	saved := h.destroyA()
	waitFor(t, 90*time.Second, "B's unreachable alert for the lost server", func() string {
		if h.hook.count("unreachable", "started", "") < 1 {
			return h.hook.dump()
		}
		return ""
	})

	// --- 3. The new box has only the sheet.
	a2 := h.newBox("alice-new", 5)
	if code, text := a2.importSheet(h.words); code != 200 {
		t.Fatalf("importing the sheet on the new server = %d %s", code, text)
	}
	if got := a2.householdKey(); string(got) != string(key) {
		t.Fatal("the imported household key differs from the lost server's")
	}
	cand, _ := h.replaceExchange(a2, false)
	if jstr(cand, "proof") != "verified" {
		t.Errorf("candidate proof = %q, want verified (the sheet was imported)", jstr(cand, "proof"))
	}
	phrase := jstr(cand, "verification_phrase")
	if len(strings.Fields(phrase)) != 6 {
		t.Errorf("candidate verification phrase = %q, want six words", phrase)
	}
	if jstr(cand, "display_name") != a2.name {
		t.Errorf("candidate display_name = %q, want %q", jstr(cand, "display_name"), a2.name)
	}
	if jn(cand, "expires_at") == nil && jn(cand, "ExpiresAt") == nil {
		t.Errorf("candidate has no expiry: %v", cand)
	}
	// A2 shows the same six words and says it waits for Bob (§22.5.3).
	p2 := a2.partner(b.name)
	if p2.VerificationPhrase != phrase {
		t.Errorf("A2's six words %q differ from the candidate's %q", p2.VerificationPhrase, phrase)
	}
	if !jbool(a2.rawPartner(b.name), "replace", "waiting_confirmation") {
		t.Errorf("A2's friend does not say replace.waiting_confirmation: %v", a2.rawPartner(b.name)["replace"])
	}
	if p2.Kind != "replace" {
		t.Errorf("A2's pairing kind = %q, want replace", p2.Kind)
	}
	waitFor(t, 30*time.Second, "B's replace_waiting alert", func() string {
		if h.hook.count("replace_waiting", "started", "") < 1 {
			return h.hook.dump()
		}
		return ""
	})
	// Nothing has changed at B: same key, same peer, no handshake from A2.
	if got := publicKeyOf(b.mustPJ(h.bPID)); got != oldKey {
		t.Fatalf("B's friend key changed before the confirmation")
	}
	time.Sleep(6 * time.Second)
	if p := a2.partner(b.name); p.Connection == localapi.Connected {
		t.Fatalf("A2 is connected to B before B confirmed")
	}

	// --- 4. B confirms (it compared the six words on the phone).
	tSwap := time.Now()
	candKey, _ := cand["public_key"].(string)
	if code, m := b.confirmReplace(h.bPID, candKey, true); code/100 != 2 {
		t.Fatalf("confirm = %d %v", code, m)
	}
	pB := b.mustPJ(h.bPID)
	if publicKeyOf(pB) != candKey || candKey == oldKey {
		t.Errorf("after the confirmation B's friend key is %q, want the candidate's %q (old %q)", publicKeyOf(pB), candKey, oldKey)
	}
	if pB["id"] != h.bPID || pB["status"] != "active" {
		t.Errorf("the pairing changed id or status: %v %v", pB["id"], pB["status"])
	}
	// B's own copies on the lost box are gone: the sets say so until the
	// mirror has copied them again (§22.5.8).
	if warningOf(pB, "copies_lost") == nil {
		t.Errorf("no copies_lost warning right after the swap: %v", pB["warnings"])
	}
	a2.waitPartner(b.name, 90*time.Second, tSwap)
	waitFor(t, 30*time.Second, "B's replace_waiting alert to clear", func() string {
		if h.hook.count("replace_waiting", "cleared", "") < 1 {
			return h.hook.dump()
		}
		return ""
	})
	if b.eventCount("replace", "") < 2 {
		t.Errorf("B recorded %d replace events, want the invite, the candidate and the confirmation", b.eventCount("replace", ""))
	}
	// A's area and the holds are exactly as they were.
	for id, n := range before {
		if got := len(objectNames(filepath.Join(areaB, "sets", id))); got != n {
			t.Errorf("set %s on B has %d objects after the swap, was %d", id[:8], got, n)
		}
	}
	if x := jn(b.mustPJ(h.bPID), "hold", "here"); !asBool(jn(x, "frozen_by_owner")) || holdValue(jn(x, "effective")) != "45d" {
		t.Errorf("the swap changed A's hold or freeze at B: %s", dump(x))
	}
	// The new box adopts both (§22.5.6) and may lift the freeze.
	waitFor(t, 60*time.Second, "A2 to adopt the old hold setting and freeze", func() string {
		v, pend, _, _ := settingOf(a2.holdView(b.name)["mine"])
		if v != "45d" || pend != "" || !asBool(a2.holdArea(b.name, "there")["frozen_by_owner"]) {
			return dump(a2.holdView(b.name))
		}
		return ""
	})
	if a2.eventCount("hold", "") < 1 {
		t.Errorf("A2 recorded no hold event about adopting the settings")
	}
	// B's hold setting was never pushed down to 30 days: still 45.
	if holdValue(b.holdArea(a2.name, "here")["effective"]) != "45d" {
		t.Errorf("B's effective hold for A is %v, want 45d", b.holdArea(a2.name, "here")["effective"])
	}

	// --- 5. Sets: list, adopt, restore, fetch, resume, back up, mirror.
	var rs map[string]any
	waitFor(t, 60*time.Second, "A2's remote-sets", func() string {
		code, m := a2.call(http.MethodGet, "/v1/recovery/remote-sets", nil)
		rs = m
		txt := dump(m)
		if code != 200 || !strings.Contains(txt, h.idP) || !strings.Contains(txt, h.idD) {
			return txt
		}
		return ""
	})
	if txt := dump(rs); !strings.Contains(txt, "Photos") || !strings.Contains(txt, "Documents") || strings.Contains(txt, h.idB) {
		t.Errorf("remote-sets: %s (want both labels, and not B's own set)", txt)
	}
	for _, s := range []struct{ id, label string }{{h.idP, "Photos"}, {h.idD, "Documents"}} {
		code, text := a2.apiText(http.MethodPost, "/v1/recovery/adopt", map[string]any{"partner": b.name, "set_id": s.id})
		if code/100 != 2 {
			t.Fatalf("adopt %s = %d %s", s.label, code, text)
		}
		set := a2.getSet(s.id)
		if set["label"] != s.label || set["paused"] != true || !asBool(set["fetch_needed"]) || jn(set, "adopted_at") == nil {
			t.Errorf("adopted set %s = %v, want its label, paused, fetch_needed, adopted_at", s.label, set)
		}
		// Resuming without the local repository is refused (§22.5.6).
		if code, m := a2.call(http.MethodPut, "/v1/sets/"+s.id, map[string]any{"paused": false}); code != http.StatusConflict {
			t.Errorf("resume of %s before the fetch = %d %v, want 409", s.label, code, m)
		}
		if warningOf(set, "fetch_needed") == nil {
			t.Errorf("set %s has no fetch_needed warning: %v", s.label, set["warnings"])
		}
	}
	// Restore works before the fetch, by label, byte for byte, from B.
	a2.restoreAndCheck("Photos", b.name, h.srcP)
	a2.restoreAndCheck("Documents", b.name, h.srcD)
	// The labels come from the snapshot tags.
	if out := a2.mustCLI("", "snapshots", "Photos", "--from", b.name, "--json"); !strings.Contains(out, "Photos") {
		t.Errorf("snapshots from B do not show the label:\n%s", out)
	}
	// Fetch both sets home, check, resume.
	for _, id := range []string{h.idP, h.idD} {
		job := a2.mustLife(http.MethodPost, "/v1/sets/"+id+"/fetch", map[string]any{"from": b.name})
		jid, _ := job["id"].(string)
		if jid == "" {
			t.Fatalf("fetch answered no job id: %v", job)
		}
		waitFor(t, 3*time.Minute, "the fetch of "+id[:8], func() string {
			j := a2.mustAPI(http.MethodGet, "/v1/fetches/"+jid, nil)
			switch j["state"] {
			case "done":
				return ""
			case "failed":
				t.Fatalf("fetch failed: %v", j)
			}
			return dump(j)
		})
		set := a2.getSet(id)
		if asBool(set["fetch_needed"]) || jn(set, "fetched_at") == nil {
			t.Errorf("after the fetch: %v", set)
		}
		a2.localRestic(t, id).must(3*time.Minute, "check")
		if code, m := a2.call(http.MethodPut, "/v1/sets/"+id, map[string]any{"paused": false}); code/100 != 2 {
			t.Fatalf("resume after the fetch = %d %v", code, m)
		}
	}
	// A2 lifts A's old freeze: B sees it cleared.
	a2.mustHoldAction(b.name, "unfreeze", map[string]any{"where": "there"})
	b.waitPJ(h.bPID, 30*time.Second, "B to see the unfreeze", func(p map[string]any) bool {
		return p != nil && !asBool(jn(p, "hold", "here", "frozen_by_owner"))
	})
	// A new backup goes to B, next to the old snapshots.
	snapsBefore := len(snapshotsJSON(t, a2.setRestic(t, b.name, h.idP)))
	addFile(t, h.srcP, "after-replace.bin", 150_000)
	a2.backupNow(h.idP)
	a2.waitMirrored(h.idP, filepath.Join(areaB, "sets", h.idP), 120*time.Second)
	rB := a2.setRestic(t, b.name, h.idP)
	rB.must(3*time.Minute, "check")
	if n := len(snapshotsJSON(t, rB)); n != snapsBefore+1 {
		t.Errorf("B's copy has %d snapshots after the new backup, want %d", n, snapsBefore+1)
	}
	rB.restoreAndCompare(h.srcP)

	// --- 6. B's own set is re-uploaded to A2 without a click.
	remoteOnA2 := filepath.Join(a2.repoDir(a2.partner(b.name).ID), "sets", h.idB)
	b.waitMirrored(h.idB, remoteOnA2, 180*time.Second)
	b.setRestic(t, a2.name, h.idB).must(3*time.Minute, "check")
	b.setRestic(t, a2.name, h.idB).restoreAndCompare(h.srcB)
	waitFor(t, 60*time.Second, "the copies_lost warning to clear", func() string {
		if warningOf(b.mustPJ(h.bPID), "copies_lost") != nil {
			return "still shown"
		}
		return ""
	})

	// --- 7. The old box comes back and is refused.
	old := w.startLifeBox("alice-old", 6, func(c *daemon.Config) { c.DataDir = saved })
	old.dataDir = saved
	oldP := old.waitPJ(h.aPID, 120*time.Second, "the old server to learn it was replaced", func(p map[string]any) bool {
		return p != nil && p["status"] == "unpaired"
	})
	if jstr(unpairOf(oldP), "reason") != "replaced" || jstr(unpairOf(oldP), "by") != "partner" {
		t.Errorf("old server's unpair record = %v, want by friend, reason replaced", unpairOf(oldP))
	}
	if warningOf(oldP, "replaced_elsewhere") == nil {
		t.Errorf("no replaced_elsewhere warning on the old server: %v", oldP["warnings"])
	}
	if hs := asTime(oldP["last_handshake_at"]); hs.After(tSwap) {
		t.Errorf("the old server completed a handshake with B at %v, after the swap at %v", hs, tSwap)
	}
	if oldP["connection"] == "connected" {
		t.Errorf("the old server is connected to B")
	}
	// It reads nothing at B: its forwarder gets no answer or an error.
	if url := jstr(oldP, "repo_url"); url != "" {
		if r, err := rawHTTP(netDial, fwdAddr(url), "GET", "/sets/"+h.idP+"/config", nil, 15*time.Second); err == nil && r.Status == http.StatusOK {
			t.Errorf("the old server reads B's copy: %+v", r)
		}
	}
	// B still has exactly one partner, with the new key.
	if ids := b.pairingIDs(); len(ids) != 1 || publicKeyOf(b.mustPJ(ids[0])) != candKey {
		t.Errorf("B's friends after the old server returned: %v", ids)
	}
	// The sheet and the household key stayed out of every log and out of
	// B's disk (§22.4.1: nothing derived from them is logged).
	for _, s := range secrets {
		if strings.Contains(w.logs.String(), s) {
			t.Errorf("a household secret (%d chars) is in a log", len(s))
		}
	}
	forms := map[string]string{}
	for i, s := range keyForms(key) {
		forms[string(rune('a'+i))] = s
	}
	if hits := treeContains(t, b.dataDir, forms); len(hits) > 0 {
		t.Errorf("the household key is on B's disk: %v", hits)
	}
}
