package e2e

// Replace device: what must NOT work, and the paths around it (contracts
// §22.4.3, §22.5.2 to §22.5.5, §22.5.9, §22.6, §22.3.4; e2e 6 to 9 of
// §22.15).
//
// Plan §11 and the owner's requirement for M7: the friend must not accept
// a replacement without the owner's recovery sheet AND the friend's
// explicit approval. An attacker with only the invite cannot take the
// data, and neither can one with only the sheet.

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
)

// unchangedAtB checks that B still has A's key and A's data, and that the
// old box A is still the partner (connected), after something that must
// not have changed anything.
func (h *household) unchangedAtB(oldKey string, objects map[string]int, why string) {
	t := h.w.t
	t.Helper()
	pB := h.b.mustPJ(h.bPID)
	if publicKeyOf(pB) != oldKey || pB["status"] != "active" {
		t.Errorf("%s: B's pairing changed: key %q (was %q), status %v", why, publicKeyOf(pB), oldKey, pB["status"])
	}
	for id, n := range objects {
		if got := len(objectNames(filepath.Join(h.b.repoDir(h.bPID), "sets", id))); got != n {
			t.Errorf("%s: set %s has %d objects on B, was %d", why, id[:8], got, n)
		}
	}
	if p := h.a.partner(h.b.name); p.Connection != localapi.Connected {
		t.Errorf("%s: the old server lost its connection to B (%s)", why, p.Connection)
	}
}

// notReadable: through a new box's forwarder nothing of A's data can be
// read (no handshake: no answer, or an error status).
func notReadable(t *testing.T, x *box, partnerName, setID string) {
	t.Helper()
	url := jstr(x.rawPartner(partnerName), "repo_url")
	if url == "" {
		return
	}
	r, err := rawHTTP(netDial, fwdAddr(url), "GET", "/sets/"+setID+"/config", nil, 15*time.Second)
	if err == nil && r.Status == http.StatusOK {
		t.Errorf("%s reads A's copy at B: %+v", x.name, r)
	}
}

func objectCounts(h *household) map[string]int {
	out := map[string]int{}
	for _, id := range []string{h.idP, h.idD} {
		out[id] = len(objectNames(filepath.Join(h.b.repoDir(h.bPID), "sets", id)))
	}
	return out
}

// TestReplaceNeedsApproval: a new box that holds the right sheet and
// passes the proof still gets nothing until B confirms (§22.5.5, §22.6
// "an attacker with the sheet only"). The old box keeps working. A wrong
// public key, a missing or false "the six words match", a decline and the
// candidate's expiry all leave B exactly as it was.
func TestReplaceNeedsApproval(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := newHousehold(t, w, func(c *daemon.Config) {
		setLifeTiming(t, c.Timing, "ReplaceConfirm", 25*time.Second)
	})
	a, b := h.a, h.b
	oldKey := publicKeyOf(b.mustPJ(h.bPID))
	counts := objectCounts(h)

	a2 := h.newBox("alice-new", 5)
	if code, text := a2.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	cand, _ := h.replaceExchange(a2, false)
	candKey, _ := cand["public_key"].(string)
	if candKey == "" || candKey == oldKey {
		t.Fatalf("candidate key %q (old %q)", candKey, oldKey)
	}

	// Refused confirmations change nothing.
	if code, m := b.confirmReplace(h.bPID, oldKey, true); code != http.StatusConflict {
		t.Errorf("confirm with another public key = %d %v, want 409 (a newer reply cannot be confirmed by an older page)", code, m)
	}
	if code, m := b.confirmReplace(h.bPID, "", true); code != http.StatusBadRequest {
		t.Errorf("confirm without a public key = %d %v, want 400", code, m)
	}
	if code, m := b.confirmReplace(h.bPID, candKey, false); code != http.StatusBadRequest && code != http.StatusConflict {
		t.Errorf("confirm with words_match false = %d %v, want 400", code, m)
	}
	if code, m := b.lifeCall(http.MethodPost, "/v1/partners/"+h.bPID+"/replace/confirm", map[string]any{"public_key": candKey}); code != http.StatusBadRequest {
		t.Errorf("confirm without words_match = %d %v, want 400", code, m)
	}
	if candidateOf(b.mustPJ(h.bPID)) == nil {
		t.Fatalf("a refused confirmation dropped the candidate")
	}
	// Waiting changes nothing either: no handshake from the new box, no
	// data for it, and the old box still backs up and mirrors to B.
	time.Sleep(8 * time.Second)
	if p := a2.partner(b.name); p.Connection == localapi.Connected {
		t.Fatalf("the new server is connected to B without B's confirmation")
	}
	notReadable(t, a2, b.name, h.idP)
	h.unchangedAtB(oldKey, counts, "while the candidate waits")
	addFile(t, h.srcP, "while-waiting.bin", 80_000)
	a.backupNow(h.idP)
	a.waitMirrored(h.idP, remoteSet(b, a.name, h.idP), 120*time.Second)
	counts = objectCounts(h)

	// Decline: the candidate is gone, the alert clears, nothing changed.
	if code, m := b.declineReplace(h.bPID); code/100 != 2 {
		t.Fatalf("decline = %d %v", code, m)
	}
	if candidateOf(b.mustPJ(h.bPID)) != nil {
		t.Errorf("the candidate is still there after a decline")
	}
	if code, m := b.confirmReplace(h.bPID, candKey, true); code != http.StatusConflict {
		t.Errorf("confirm after a decline = %d %v, want 409 (no candidate)", code, m)
	}
	waitFor(t, 20*time.Second, "replace_waiting to clear", func() string {
		if s := strings.Join(alertSeq(h.hook, "replace_waiting"), ","); s != "started,cleared" {
			return s
		}
		return ""
	})
	h.unchangedAtB(oldKey, counts, "after the decline")

	// Expiry: a second candidate is not confirmed in time (25 s here).
	a3 := h.newBox("alice-third", 7)
	if code, text := a3.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	cand2, _ := h.replaceExchange(a3, false)
	cand2Key, _ := cand2["public_key"].(string)
	waitFor(t, 90*time.Second, "the candidate to expire", func() string {
		if candidateOf(b.mustPJ(h.bPID)) != nil {
			return "still waiting"
		}
		return ""
	})
	if code, m := b.confirmReplace(h.bPID, cand2Key, true); code != http.StatusConflict {
		t.Errorf("confirm of an expired candidate = %d %v, want 409", code, m)
	}
	waitFor(t, 20*time.Second, "replace_waiting to clear again", func() string {
		if s := strings.Join(alertSeq(h.hook, "replace_waiting"), ","); s != "started,cleared,started,cleared" {
			return s
		}
		return ""
	})
	if p := a3.partner(b.name); p.Connection == localapi.Connected {
		t.Errorf("the server whose candidate expired is connected")
	}
	h.unchangedAtB(oldKey, counts, "after the expiry")
}

// TestReplaceWrongSheet: a new box whose household key is another one
// (here: another box's real sheet) cannot make the proof. B refuses at
// once, naming the proof, keeps everything, and its invite is used up; a
// later box with the right sheet still gets through to a candidate.
func TestReplaceWrongSheet(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := newHousehold(t, w, nil)
	b := h.b
	oldKey := publicKeyOf(b.mustPJ(h.bPID))
	counts := objectCounts(h)

	c := w.startLifeBox("carol-box", 8, nil)
	c.mustCLI("", "recovery", "init")
	wrong := c.sheet42()

	x := h.newBox("alice-new", 5)
	if code, text := x.importSheet(wrong); code != 200 {
		t.Fatalf("a valid sheet of another household is refused locally: %d %s", code, text)
	}
	id, invite := b.mustStartReplace(h.bPID, false)
	if code, m := x.acceptInvite(invite, 500_000_000, nil); code/100 != 2 {
		t.Fatalf("the new server's accept = %d %v (the server cannot know the proof is wrong)", code, m)
	}
	ii := b.waitInviteState(id, "failed", 60*time.Second)
	if !strings.Contains(strings.ToLower(jstr(ii, "error")), "prove") {
		t.Errorf("B's failed invite says %q, want a message naming the proof (§22.5.4)", jstr(ii, "error"))
	}
	if candidateOf(b.mustPJ(h.bPID)) != nil {
		t.Errorf("a candidate was stored for a server with the wrong sheet")
	}
	if n := h.hook.count("replace_waiting", "started", ""); n != 0 {
		t.Errorf("replace_waiting started %d times for a refused proof", n)
	}
	time.Sleep(5 * time.Second)
	if p := x.partner(b.name); p.Connection == localapi.Connected {
		t.Errorf("the server with the wrong sheet is connected")
	}
	h.unchangedAtB(oldKey, counts, "after the wrong proof")

	// A later box with the right sheet is not blocked by it.
	y := h.newBox("alice-fourth", 9)
	if code, text := y.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	cand, _ := h.replaceExchange(y, false)
	if jstr(cand, "proof") != "verified" {
		t.Errorf("candidate proof = %q, want verified", jstr(cand, "proof"))
	}
}

// TestReplaceInviteOnly: an attacker who read the replace invite string
// (§22.6): an honest client without the sheet is refused locally, and
// one that forges slot b by hand gets nowhere at B. Either way B's
// pairing is unchanged; B cannot be made to skip the proof.
func TestReplaceInviteOnly(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := newHousehold(t, w, nil)
	b := h.b
	oldKey := publicKeyOf(b.mustPJ(h.bPID))
	counts := objectCounts(h)

	// A registered identity can never be skipped (§22.5.2).
	if code, m := b.startReplace(h.bPID, true); code != http.StatusBadRequest {
		t.Errorf("replace without_proof while an identity is registered = %d %v, want 400", code, m)
	}
	id, invite := b.mustStartReplace(h.bPID, false)

	// A box with no household key (the invite is all it has).
	x := h.newBox("mallory-box", 5)
	code, m := x.acceptInvite(invite, 500_000_000, nil)
	if code != http.StatusConflict {
		t.Errorf("accepting a proof-required replace invite without a sheet = %d %v, want 409", code, m)
	}
	if msg := strings.ToLower(dump(m)); !strings.Contains(msg, "sheet") && !strings.Contains(msg, "recovery") {
		t.Errorf("the refusal does not tell to import the recovery sheet: %v", m)
	}
	yes := true
	if code, m := x.acceptInvite(invite, 500_000_000, &yes); code != http.StatusConflict {
		t.Errorf("without_proof on a proof-required invite = %d %v, want 409", code, m)
	}
	if n := len(x.status().Partners); n != 0 {
		t.Errorf("a refused accept left %d pairings on the server", n)
	}
	if ii := b.waitInviteState(id, "waiting", 5*time.Second); ii == nil {
		t.Fatal("the refused accepts used up B's invite")
	}

	// The attacker posts slot b by hand: kind replace, its own key, no proof.
	putSlot(t, w, invite, rendezvous.SlotB, sealAs(t, invite, pairing.SlotB, pairing.KindReplace, newKey(t)))
	ii := b.waitInviteState(id, "failed", 60*time.Second)
	if !strings.Contains(strings.ToLower(jstr(ii, "error")), "prove") {
		t.Errorf("B's failed invite says %q, want a message naming the proof", jstr(ii, "error"))
	}
	if candidateOf(b.mustPJ(h.bPID)) != nil {
		t.Errorf("a candidate was stored for a reply without proof")
	}
	// The real owner, with the sheet, finds the invite used (and so
	// learns the chat was read); B makes a new one.
	a2 := h.newBox("alice-new", 6)
	if code, text := a2.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	if code, m := a2.acceptInvite(invite, 500_000_000, nil); code/100 == 2 {
		t.Errorf("accepting the used-up invite worked: %v", m)
	}
	h.unchangedAtB(oldKey, counts, "after the forged reply")
	if h.hook.count("replace_waiting", "started", "") != 0 {
		t.Errorf("replace_waiting started for a forged reply")
	}
	// The next invite works for the owner.
	cand, _ := h.replaceExchange(a2, false)
	if jstr(cand, "proof") != "verified" {
		t.Errorf("candidate proof = %q, want verified", jstr(cand, "proof"))
	}
}

// TestReplaceOlderPartner: B runs as an older bwf (no lifecycle, §22.14):
// A's unpair is local and says so, undo resumes alone, A cannot register
// its identity, and a replace at B works only as "without proof", with B's
// confirmation (§22.3.2, §22.3.7, §22.4.2, §22.5.2; e2e 8).
func TestReplaceOlderPartner(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startLifeBox("alice-nas", 2, nil)
	b := w.startLifeBox("bob-pi", 3, func(c *daemon.Config) { setConfigBool(t, c, "LifecycleUnsupported", true) })
	w.pair(a, b, 500_000_000, 500_000_000)
	aPID, bPID := a.partnerID(b.name), b.partnerID(a.name)
	a.mustCLI("", "recovery", "init")

	// No identity can be stored at an older friend: A says so.
	a.waitPJ(aPID, 60*time.Second, "A to learn that B is older", func(p map[string]any) bool {
		return p != nil && jstr(p, "recovery_identity", "there") == "unsupported"
	})
	if warningOf(a.mustPJ(aPID), "recovery_identity_unsupported") == nil {
		t.Errorf("no recovery_identity_unsupported warning on A")
	}
	if jbool(b.mustPJ(bPID), "recovery_identity", "here") {
		t.Errorf("an older server stored an identity")
	}

	// Unpair: local, with the warning; B is never told.
	a.mustUnpair(aPID)
	a.waitPJ(aPID, 30*time.Second, "A to say B cannot end a pairing", func(p map[string]any) bool {
		return p != nil && warningOf(p, "unpair_unsupported") != nil
	})
	if got := jstr(unpairOf(a.mustPJ(aPID)), "notified"); got != "unsupported" {
		t.Errorf("unpair.notified = %q, want unsupported", got)
	}
	time.Sleep(5 * time.Second)
	if s := b.pstatus(bPID); s != "active" {
		t.Errorf("the older server is %s, want active (it cannot be told)", s)
	}
	// Undo resumes alone: nobody to ask.
	if code, m := a.unpairUndo(aPID); code/100 != 2 {
		t.Fatalf("undo = %d %v", code, m)
	}
	a.waitStatus(aPID, "active", 60*time.Second)

	// Replace: B has no identity for A, so it insists on without_proof.
	oldKey := publicKeyOf(b.mustPJ(bPID))
	if code, m := b.startReplace(bPID, false); code != http.StatusConflict {
		t.Errorf("replace without an identity and without without_proof = %d %v, want 409", code, m)
	}
	id, invite := b.mustStartReplace(bPID, true)
	a.stop()
	x := w.startLifeBox("alice-new", 5, nil)
	if code, m := x.acceptInvite(invite, 500_000_000, nil); code != http.StatusConflict {
		t.Errorf("accepting a without-proof invite without saying so = %d %v, want 409", code, m)
	}
	yes := true
	if code, m := x.acceptInvite(invite, 500_000_000, &yes); code/100 != 2 {
		t.Fatalf("accept with without_proof = %d %v", code, m)
	}
	b.waitInviteState(id, "confirm_needed", 60*time.Second)
	cand := b.waitCandidate(bPID, 30*time.Second)
	if jstr(cand, "proof") != "none" {
		t.Errorf("candidate proof = %q, want none (nothing to check it against)", jstr(cand, "proof"))
	}
	if publicKeyOf(b.mustPJ(bPID)) != oldKey {
		t.Fatalf("the key changed before the confirmation")
	}
	at := time.Now()
	candKey, _ := cand["public_key"].(string)
	if code, m := b.confirmReplace(bPID, candKey, true); code/100 != 2 {
		t.Fatalf("confirm = %d %v", code, m)
	}
	x.waitPartner(b.name, 90*time.Second, at)
	if publicKeyOf(b.mustPJ(bPID)) != candKey {
		t.Errorf("B's key is not the candidate's after the confirmation")
	}
}

// TestReplaceBlock: B cuts a box off at once, without a replacement
// (§22.5.9, e2e 9). Its data stays; the box cannot connect or read;
// unblock lets it back.
func TestReplaceBlock(t *testing.T) {
	t.Parallel()
	p := newPairLife(t, true)
	a, b := p.a, p.b
	before := len(objectNames(p.remote()))
	if code, m := b.lifeCall(http.MethodPost, "/v1/partners/"+p.bPID+"/block", map[string]any{}); code/100 != 2 {
		t.Fatalf("block = %d %v", code, m)
	}
	if pB := b.mustPJ(p.bPID); jn(pB, "blocked_at") == nil || warningOf(pB, "blocked") == nil {
		t.Errorf("a blocked pairing shows no blocked_at and no blocked warning: %v", pB)
	}
	waitFor(t, 60*time.Second, "A to lose the connection", func() string {
		if q := a.mustPJ(p.aPID); q["connection"] == localapi.Connected {
			return "still connected"
		}
		return ""
	})
	time.Sleep(6 * time.Second)
	if q := a.mustPJ(p.aPID); q["connection"] == localapi.Connected {
		t.Errorf("A reconnected although B blocked it")
	}
	if r, err := rawHTTP(netDial, fwdAddr(jstr(a.mustPJ(p.aPID), "repo_url")), "GET", "/sets/"+p.setID+"/config", nil, 15*time.Second); err == nil && r.Status == http.StatusOK {
		t.Errorf("a blocked server reads B's copy: %+v", r)
	}
	if got := len(objectNames(p.remote())); got != before {
		t.Errorf("B's copy of A's set changed while blocked: %d -> %d objects", before, got)
	}
	// Unblock: the tunnel is back.
	at := time.Now()
	if code, m := b.lifeCall(http.MethodPost, "/v1/partners/"+p.bPID+"/unblock", map[string]any{}); code/100 != 2 {
		t.Fatalf("unblock = %d %v", code, m)
	}
	a.waitPartner(b.name, 90*time.Second, at)
	if pB := b.mustPJ(p.bPID); jn(pB, "blocked_at") != nil && !asTime(jn(pB, "blocked_at")).IsZero() {
		t.Errorf("blocked_at is still set after unblock: %v", jn(pB, "blocked_at"))
	}
}

// TestReplaceAfterUnpair: A unpairs B, then A's box is lost; a new box
// with the sheet replaces it at B during the grace period, before B
// deleted anything: B's pairing is active again with the data intact
// (§22.3.4, §22.5.5; e2e 6).
func TestReplaceAfterUnpair(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := newHousehold(t, w, nil)
	a, b := h.a, h.b
	b.setGrace(200) // 100 s: enough for the exchange
	counts := objectCounts(h)
	a.mustUnpair(h.aPID)
	b.waitStatus(h.bPID, "unpaired", 30*time.Second)
	waitFor(t, 30*time.Second, "B's unpaired alert", func() string {
		if h.hook.count("unpaired", "started", "") < 1 {
			return h.hook.dump()
		}
		return ""
	})
	h.destroyA()

	a2 := h.newBox("alice-new", 5)
	if code, text := a2.importSheet(h.words); code != 200 {
		t.Fatalf("import = %d %s", code, text)
	}
	cand, _ := h.replaceExchange(a2, false) // allowed: the partner ended it, nothing deleted
	h.confirmAndWait(a2, cand)

	pB := b.mustPJ(h.bPID)
	if pB["status"] != "active" || unpairOf(pB) != nil {
		t.Errorf("after the swap B's pairing is %v with unpair %v, want active, none", pB["status"], unpairOf(pB))
	}
	for id, n := range counts {
		if got := len(objectNames(filepath.Join(b.repoDir(h.bPID), "sets", id))); got != n {
			t.Errorf("set %s on B: %d objects, was %d (the data must be intact)", id[:8], got, n)
		}
	}
	waitFor(t, 30*time.Second, "B's unpaired alert to clear", func() string {
		if s := strings.Join(alertSeq(h.hook, "unpaired"), ","); s != "started,cleared" {
			return s
		}
		return ""
	})
	// B's set goes to the new box again, and A2 restores its data.
	if destOf(b.getSet(h.idB), h.bPID, a2.name) == nil {
		t.Errorf("B's set did not get its destination back: %v", b.getSet(h.idB)["destinations"])
	}
	b.waitMirrored(h.idB, filepath.Join(a2.repoDir(a2.partner(b.name).ID), "sets", h.idB), 180*time.Second)
	if code, text := a2.apiText(http.MethodPost, "/v1/recovery/adopt", map[string]any{"partner": b.name, "set_id": h.idP}); code/100 != 2 {
		t.Fatalf("adopt = %d %s", code, text)
	}
	a2.restoreAndCheck("Photos", b.name, h.srcP)
}
