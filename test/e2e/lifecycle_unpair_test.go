package e2e

// Unpair with a grace period (contracts §22.3, §22.15 e2e 1 to 4).
//
// One "day" is Timing.HoldDay = 500 ms here (hold_helpers_test.go), so the
// default hold of 30 days is 15 s, a grace period of 60 days is 30 s and
// the 7-day lead of the grace_ending alerts is 3.5 s.

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// pairLife is two boxes paired, one set of A's mirrored to B.
type pairLife struct {
	w          *world
	a, b       *box
	aPID, bPID string
	src, setID string
}

// newPairLife starts A and B, pairs them and (withSet) mirrors A's set
// "Photos" to B.
func newPairLife(t *testing.T, withSet bool) *pairLife {
	t.Helper()
	return newPairLifeMod(t, withSet, nil)
}

// newPairLifeMod is newPairLife with a change to B's configuration (for
// example the web UI).
func newPairLifeMod(t *testing.T, withSet bool, bMod func(*daemon.Config)) *pairLife {
	t.Helper()
	findRestic(t)
	p := &pairLife{w: newWorld(t)}
	p.a = p.w.startLifeBox("alice-nas", 2, nil)
	p.b = p.w.startLifeBox("bob-pi", 3, bMod)
	p.w.pair(p.a, p.b, 500_000_000, 500_000_000)
	p.aPID, p.bPID = p.a.partnerID(p.b.name), p.b.partnerID(p.a.name)
	p.a.requireM7(p.aPID)
	if withSet {
		p.src = srcDir(t, 301)
		p.setID = setID(t, p.a.createSet("Photos", []string{p.src}, p.b.name))
		p.a.backupNow(p.setID)
		p.a.waitMirrored(p.setID, p.remote(), 120*time.Second)
	}
	return p
}

// remote is A's set on B's disk.
func (p *pairLife) remote() string {
	return filepath.Join(p.b.repoDir(p.bPID), "sets", p.setID)
}

func gone(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

// destinationDropped is true when the set has no destination entry for
// the pairing.
func destinationDropped(set map[string]any, pairingID, name string) bool {
	return destOf(set, pairingID, name) == nil
}

// TestUnpairGraceReachable: A unpairs B while both run (§22.3.1 to
// §22.3.6, e2e 1). A's grace is 60 days (30 s), B's 120 days (60 s): each
// box counts from its own recording and with its own setting.
//
//   - both pairings are "unpaired"; B learns at once; both sets drop the
//     friend (no_offsite) and the alerts start;
//   - during the grace period uploads both ways answer 403 "read-only",
//     restic locks are still allowed, and no copy changes;
//   - A restores its data from B's copy, and B its data from A's copy;
//   - A deletes B's data at 30 s, B deletes A's at 60 s; the grace_ending
//     alerts start and clear; both records are removed; the quota is free
//     and a new pairing works.
func TestUnpairGraceReachable(t *testing.T) {
	t.Parallel()
	p := newPairLife(t, true)
	a, b := p.a, p.b
	hookA, hookB := newS2Webhook(t), newS2Webhook(t)
	a.alertsOn(hookA, nil)
	b.alertsOn(hookB, nil)
	a.setGrace(60)
	b.setGrace(120)

	// B's own set goes to A, and A has a bring-your-own default
	// repository on B (so that the area holds files of both kinds).
	srcB := srcDir(t, 302)
	idB := setID(t, b.createSet("BobFiles", []string{srcB}, a.name))
	b.backupNow(idB)
	remoteB := filepath.Join(a.repoDir(p.aPID), "sets", idB)
	b.waitMirrored(idB, remoteB, 120*time.Second)
	byo := a.byoRestic(t, b.name, "pw-grace")
	byoChurn(t, byo, filepath.Join(t.TempDir(), "byo"), true, 1, 910)
	repoURLA := jstr(a.mustPJ(p.aPID), "repo_url") // A's repository on B
	repoURLB := jstr(b.mustPJ(p.bPID), "repo_url") // B's repository on A
	copyB := objectNames(p.remote())
	copyA := objectNames(remoteB)

	// --- The unpair.
	t0 := time.Now()
	resp := a.mustUnpair(p.aPID)
	if jstr(resp, "status") != "unpaired" || jstr(unpairOf(resp), "by") != "me" {
		t.Fatalf("unpair answer = %v, want status unpaired, unpair.by me", resp)
	}
	if g := jn(unpairOf(resp), "grace_days"); g != float64(60) {
		t.Errorf("unpair.grace_days = %v, want 60 (A's setting when it recorded the unpair)", g)
	}
	// A's set no longer goes to B, and says so.
	setA := a.getSet(p.setID)
	if !destinationDropped(setA, p.aPID, b.name) {
		t.Errorf("A's set still lists the unpaired friend as a destination: %v", setA["destinations"])
	}
	if warningOf(setA, "no_offsite") == nil {
		t.Errorf("A's set has no no_offsite warning: %v", setA["warnings"])
	}
	// B learns it at once, with its own record and its own grace.
	pB := b.waitPJ(p.bPID, 30*time.Second, "B to learn of the unpair", func(q map[string]any) bool {
		return q != nil && q["status"] == "unpaired"
	})
	if jstr(unpairOf(pB), "by") != "partner" || jn(unpairOf(pB), "grace_days") != float64(120) {
		t.Errorf("B's unpair record = %v, want by friend, grace_days 120", unpairOf(pB))
	}
	setB := b.getSet(idB)
	if !destinationDropped(setB, p.bPID, a.name) || warningOf(setB, "no_offsite") == nil {
		t.Errorf("B's set did not drop A: destinations %v warnings %v", setB["destinations"], setB["warnings"])
	}
	waitFor(t, 30*time.Second, "the unpaired alerts", func() string {
		if hookA.count("unpaired", "started", "") < 1 || hookB.count("unpaired", "started", "") < 1 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
	if a.eventCount("unpair", "") < 1 || b.eventCount("unpair", "") < 1 {
		t.Errorf("no unpair event: A %d, B %d", a.eventCount("unpair", ""), b.eventCount("unpair", ""))
	}
	// Each box's deletion time is its own recording plus max(grace, hold).
	pA := a.mustPJ(p.aPID)
	atA, atB := jtime(unpairOf(pA), "at"), jtime(unpairOf(pB), "at")
	if atA.Before(t0.Add(-time.Second)) || atA.After(time.Now()) {
		t.Errorf("A's unpair.at = %v, not around %v", atA, t0)
	}
	near(t, "A: delete_at - at (60 days)", deleteAt(pA).Sub(atA), 60*lifeDay, 1500*time.Millisecond)
	near(t, "B: delete_at - at (120 days)", deleteAt(pB).Sub(atB), 120*lifeDay, 1500*time.Millisecond)
	// A sees B's deletion time in B's report, for display.
	waitFor(t, 20*time.Second, "A to show when B deletes A's data", func() string {
		d := jtime(unpairOf(a.mustPJ(p.aPID)), "my_data_delete_at")
		if d.IsZero() {
			return "no my_data_delete_at yet"
		}
		near(t, "A: my_data_delete_at - B's at", d.Sub(atB), 120*lifeDay, 2*time.Second)
		return ""
	})

	// --- During grace: restores work, uploads do not.
	// B restores BobFiles from A's copy (A deletes at 30 s: first).
	b.restoreAndCheck(idB, p.bPID, srcB)
	// A restores Photos from B's copy, though the set no longer goes to B.
	a.restoreAndCheck(p.setID, p.aPID, p.src)
	// Both directions refuse every write (§22.3.4), say why, and still let
	// restic take and remove its locks.
	for _, d := range []struct {
		who, url string
	}{{"A to B", repoURLA}, {"B to A", repoURLB}} {
		addr := fwdAddr(d.url)
		path, body := randObject(t, "data", 4000)
		r, err := rawHTTP(netDial, addr, "POST", path, body, 30*time.Second)
		if err != nil || r.Status != http.StatusForbidden || !strings.Contains(r.Body, "read-only") {
			t.Errorf("%s: POST data during grace = %+v, %v; want 403 mentioning read-only", d.who, r, err)
		}
		r, err = rawHTTP(netDial, addr, "POST", "/sets/"+newSetID(t)+"/?create=true", nil, 30*time.Second)
		if err != nil || r.Status != http.StatusForbidden {
			t.Errorf("%s: create a repository during grace = %+v, %v; want 403", d.who, r, err)
		}
		lock, lbody := randObject(t, "locks", 200)
		if r, err = rawHTTP(netDial, addr, "POST", lock, lbody, 30*time.Second); err != nil || r.Status != http.StatusOK {
			t.Errorf("%s: POST locks/ during grace = %+v, %v; want 200 (restic locks even to restore)", d.who, r, err)
		}
		if r, err = rawHTTP(netDial, addr, "DELETE", lock, nil, 30*time.Second); err != nil || r.Status != http.StatusOK {
			t.Errorf("%s: DELETE locks/ during grace = %+v, %v; want 200", d.who, r, err)
		}
	}
	// Deletes are refused too (not held: nothing may change).
	for name, rel := range copyB {
		if name == "config" {
			continue
		}
		typ := strings.SplitN(rel, string(filepath.Separator), 2)[0]
		r, err := rawHTTP(netDial, fwdAddr(repoURLA), "DELETE", "/sets/"+p.setID+"/"+typ+"/"+name, nil, 30*time.Second)
		if err != nil || r.Status != http.StatusForbidden {
			t.Errorf("DELETE of a copy object during grace = %+v, %v; want 403", r, err)
		}
		break
	}
	// A new backup on A stays on A: nothing goes to B any more.
	addFile(t, p.src, "after-unpair.bin", 100_000)
	a.backupNow(p.setID)
	time.Sleep(6 * time.Second)
	if now := objectNames(p.remote()); len(now) != len(copyB) {
		t.Errorf("B's copy changed during grace: %d -> %d objects", len(copyB), len(now))
	}
	if now := objectNames(remoteB); len(now) != len(copyA) {
		t.Errorf("A's copy of B's set changed during grace: %d -> %d objects", len(copyA), len(now))
	}
	if gone(p.remote()) || gone(remoteB) {
		t.Fatal("a copy was deleted before the grace period was over")
	}
	// Still unpaired and not yet deleted at about the middle of A's grace.
	if jbool(unpairOf(a.mustPJ(p.aPID)), "their_data_deleted") {
		t.Errorf("A's data of B deleted early")
	}

	// --- A deletes B's data at its own time; B tells it has deleted none yet.
	waitFor(t, 60*time.Second, "A to delete B's data", func() string {
		if !gone(a.repoDir(p.aPID)) {
			return "area still there"
		}
		return ""
	})
	if d := time.Since(atA); d < 29*time.Second {
		t.Errorf("A deleted B's data %v after its unpair, before grace (30 s) was over", d)
	}
	waitFor(t, 30*time.Second, "A to record the deletion", func() string {
		q := a.mustPJ(p.aPID)
		if !jbool(unpairOf(q), "their_data_deleted") {
			return dump(unpairOf(q))
		}
		return ""
	})
	waitFor(t, 20*time.Second, "A's background removal of the area", func() string {
		for _, n := range listing(filepath.Join(a.dataDir, "repos")) {
			if strings.HasPrefix(n, ".deleting-") {
				return n
			}
		}
		return ""
	})
	if a.eventCount("unpair", "deleted") < 1 {
		t.Errorf("A recorded no unpair event about the deletion: %s", a.eventsText())
	}
	if gone(p.remote()) {
		t.Errorf("B deleted A's data at A's time, not its own (B's grace is 60 s)")
	}
	// B shows that its partner's copy of its data is gone (from A's report).
	waitFor(t, 30*time.Second, "B to see that A deleted B's data", func() string {
		if q := b.mustPJ(p.bPID); !jbool(unpairOf(q), "my_data_deleted") {
			return dump(unpairOf(q))
		}
		return ""
	})

	// --- B deletes at its own time, then both records go.
	waitFor(t, 90*time.Second, "B to delete A's data", func() string {
		if !gone(b.repoDir(p.bPID)) {
			return "area still there"
		}
		return ""
	})
	if d := time.Since(atB); d < 59*time.Second {
		t.Errorf("B deleted A's data %v after its unpair, before its grace (60 s) was over", d)
	}
	waitFor(t, 90*time.Second, "both records to be removed", func() string {
		if sa, sb := a.pstatus(p.aPID), b.pstatus(p.bPID); sa != "gone" || sb != "gone" {
			return "A " + sa + ", B " + sb
		}
		return ""
	})
	if n := len(a.pairingIDs()) + len(b.pairingIDs()); n != 0 {
		t.Errorf("%d friends left in the status lists", n)
	}
	// Alerts: started and cleared once each; the grace_ending alerts too.
	waitFor(t, 30*time.Second, "the alerts to clear", func() string {
		for _, c := range []struct {
			h    *s2Webhook
			cond string
		}{{hookA, "unpaired"}, {hookB, "unpaired"}, {hookA, "grace_ending_their_data"}, {hookB, "grace_ending_their_data"}} {
			if s := strings.Join(alertSeq(c.h, c.cond), ","); s != "started,cleared" {
				return c.cond + ": " + s
			}
		}
		return ""
	})
	for _, h := range []*s2Webhook{hookA, hookB} {
		if s := alertSeq(h, "grace_ending_my_data"); len(s) > 0 && s[len(s)-1] != "cleared" {
			t.Errorf("grace_ending_my_data is left on: %v", s)
		}
	}

	// The quota is free and the forwarder port too: a new pairing works
	// and starts empty.
	w := p.w
	w.pair(a, b, 500_000_000, 500_000_000)
	if len(a.status().Partners) != 1 || len(b.status().Partners) != 1 {
		t.Errorf("after re-pairing: %d and %d friends", len(a.status().Partners), len(b.status().Partners))
	}
	if n := len(objectNames(b.repoDir(b.partnerID(a.name)))); n != 0 {
		t.Errorf("the new pairing's area holds %d objects, want none", n)
	}
}

// TestUnpairPartnerDown: B is down when A unpairs (§22.3.2, e2e 2). The
// unpair is local and works; A says it has not told B; when B is back it
// learns from A, records the unpair with its own clock, and counts its
// deletion from there.
func TestUnpairPartnerDown(t *testing.T) {
	t.Parallel()
	p := newPairLife(t, true)
	a, b := p.a, p.b
	port := b.status().Box.UDPPort
	b.stop()

	resp := a.mustUnpair(p.aPID)
	if resp["status"] != "unpaired" {
		t.Fatalf("unpair with the friend down = %v", resp)
	}
	pA := a.mustPJ(p.aPID)
	if got := jstr(unpairOf(pA), "notified"); got != "pending" {
		t.Errorf("unpair.notified = %q with the friend down, want pending", got)
	}
	if warningOf(pA, "unpair_notify_pending") == nil {
		t.Errorf("no unpair_notify_pending warning: %v", pA["warnings"])
	}
	if !destinationDropped(a.getSet(p.setID), p.aPID, b.name) {
		t.Errorf("the set still goes to the unpaired friend")
	}
	atA := jtime(unpairOf(pA), "at")

	// "Some days" pass with B down; then B starts.
	time.Sleep(6 * time.Second)
	b.cfg.UDPPort = &port
	b.start()
	pB := b.waitPJ(p.bPID, 90*time.Second, "B to learn of the unpair", func(q map[string]any) bool {
		return q != nil && q["status"] == "unpaired"
	})
	atB := jtime(unpairOf(pB), "at")
	if d := atB.Sub(atA); d < 5*time.Second {
		t.Errorf("B recorded the unpair %v after A, want at least the 6 s B was down (B's own clock, §22.3.3)", d)
	}
	near(t, "B: delete_at - at (30 days)", deleteAt(pB).Sub(atB), 30*lifeDay, 1500*time.Millisecond)
	near(t, "A: delete_at - at (30 days)", deleteAt(a.mustPJ(p.aPID)).Sub(atA), 30*lifeDay, 1500*time.Millisecond)
	waitFor(t, 30*time.Second, "A to know that B was told", func() string {
		q := a.mustPJ(p.aPID)
		if jstr(unpairOf(q), "notified") != "yes" || warningOf(q, "unpair_notify_pending") != nil {
			return dump(unpairOf(q)) + dump(q["warnings"])
		}
		return ""
	})
	// Both sides finish the same way as with a reachable partner.
	waitFor(t, 2*time.Minute, "both records to be removed", func() string {
		if sa, sb := a.pstatus(p.aPID), b.pstatus(p.bPID); sa != "gone" || sb != "gone" {
			return "A " + sa + ", B " + sb
		}
		return ""
	})
}

// TestUnpairHoldRules: the deletion at the end of the grace period obeys
// the delete hold and the freezes (§22.3.5, e2e 3). Three cases, in
// turn: a hold longer than the grace period delays the deletion; the
// owner's freeze keeps the area until it is lifted; "until approved"
// waits for "delete now", which a freeze by the storer refuses.
func TestUnpairHoldRules(t *testing.T) {
	t.Parallel()
	t.Run("hold_longer_than_grace", func(t *testing.T) {
		p := newPairLife(t, true)
		p.b.setGrace(7) // 3.5 s, shorter than the hold's 30 days (15 s)
		p.a.mustUnpair(p.aPID)
		pB := p.b.waitPJ(p.bPID, 30*time.Second, "B to learn of the unpair", func(q map[string]any) bool {
			return q != nil && q["status"] == "unpaired"
		})
		atB := jtime(unpairOf(pB), "at")
		near(t, "B: delete_at - at (the hold's 30 days, not the 7-day grace)", deleteAt(pB).Sub(atB), 30*lifeDay, 1500*time.Millisecond)
		time.Sleep(time.Until(atB.Add(8 * time.Second)))
		if gone(p.b.repoDir(p.bPID)) {
			t.Fatalf("B deleted A's data %v after the unpair: the 7-day grace ended but the 30-day hold did not", time.Since(atB))
		}
		waitFor(t, 40*time.Second, "B to delete at the end of the hold", func() string {
			if !gone(p.b.repoDir(p.bPID)) {
				return "still there"
			}
			return ""
		})
		if d := time.Since(atB); d < 14*time.Second {
			t.Errorf("B deleted %v after the unpair, before the hold's 15 s", d)
		}
	})

	t.Run("owner_freeze_keeps_the_area", func(t *testing.T) {
		p := newPairLife(t, true)
		a, b := p.a, p.b
		b.setGrace(7)
		hookB := newS2Webhook(t)
		b.alertsOn(hookB, nil)
		a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
		b.waitHoldArea(a.name, "here", 30*time.Second, "B learns A's freeze", func(h map[string]any) bool {
			return asBool(h["frozen_by_owner"])
		})
		a.mustUnpair(p.aPID)
		pB := b.waitPJ(p.bPID, 30*time.Second, "B to learn of the unpair", func(q map[string]any) bool {
			return q != nil && q["status"] == "unpaired"
		})
		atB := jtime(unpairOf(pB), "at")
		if !deleteAt(pB).IsZero() {
			t.Errorf("a frozen area has delete_at %v, want null", deleteAt(pB))
		}
		if f := jstr(unpairOf(pB), "their_data_frozen"); f != "partner" {
			t.Errorf("their_data_frozen = %q, want friend (A froze it)", f)
		}
		// Well past grace (3.5 s) and hold (15 s): still there.
		time.Sleep(time.Until(atB.Add(22 * time.Second)))
		if gone(b.repoDir(p.bPID)) {
			t.Fatalf("B deleted A's frozen data")
		}
		if warningOf(b.mustPJ(p.bPID), "unpair_frozen") == nil {
			t.Errorf("no unpair_frozen warning on B: %v", b.mustPJ(p.bPID)["warnings"])
		}
		// "Delete now" does not override A's freeze (§22.17 item 1, option a).
		if code, m := b.deleteNow(p.bPID, "", true); code != http.StatusConflict {
			t.Errorf("delete now over the owner's freeze = %d %v, want 409", code, m)
		}
		if gone(b.repoDir(p.bPID)) {
			t.Fatalf("delete now removed a frozen area")
		}
		// A lifts its freeze during the grace period, over the tunnel: B
		// deletes at once (the time has passed).
		if code, m := a.holdByID(p.aPID, "unfreeze", "there"); code/100 != 2 {
			t.Fatalf("A cannot unfreeze during grace: %d %v", code, m)
		}
		waitFor(t, 30*time.Second, "B to delete after the unfreeze", func() string {
			if !gone(b.repoDir(p.bPID)) {
				return "still there"
			}
			return ""
		})
	})

	t.Run("until_approved_waits_for_delete_now", func(t *testing.T) {
		p := newPairLife(t, true)
		a, b := p.a, p.b
		b.setGrace(7)
		a.mustSetHold(b.name, map[string]any{"until_approved": true})
		b.waitHoldArea(a.name, "here", 60*time.Second, "B applies until-approved", func(h map[string]any) bool {
			return holdValue(h["effective"]) == "until_approved"
		})
		a.mustUnpair(p.aPID)
		pB := b.waitPJ(p.bPID, 30*time.Second, "B to learn of the unpair", func(q map[string]any) bool {
			return q != nil && q["status"] == "unpaired"
		})
		atB := jtime(unpairOf(pB), "at")
		time.Sleep(time.Until(atB.Add(20 * time.Second)))
		pB = b.mustPJ(p.bPID)
		if gone(b.repoDir(p.bPID)) || !deleteAt(pB).IsZero() {
			t.Fatalf("until approved: area gone %v, delete_at %v", gone(b.repoDir(p.bPID)), deleteAt(pB))
		}
		if warningOf(pB, "unpair_waiting_approval") == nil {
			t.Errorf("no unpair_waiting_approval warning: %v", pB["warnings"])
		}
		// through is required (§21.5.2 bindings).
		if code, m := b.lifeCall(http.MethodPost, "/v1/partners/"+p.bPID+"/unpair/delete", map[string]any{}); code != http.StatusBadRequest {
			t.Errorf("delete now without through = %d %v, want 400", code, m)
		}
		// B's own freeze refuses it, naming who froze it.
		if code, m := b.holdByID(p.bPID, "freeze", "here"); code/100 != 2 {
			t.Fatalf("B cannot freeze: %d %v", code, m)
		}
		if code, m := b.deleteNow(p.bPID, "", true); code != http.StatusConflict {
			t.Errorf("delete now while B has frozen it = %d %v, want 409", code, m)
		}
		if gone(b.repoDir(p.bPID)) {
			t.Fatalf("delete now removed a frozen area")
		}
		if code, m := b.holdByID(p.bPID, "unfreeze", "here"); code/100 != 2 {
			t.Fatalf("B cannot unfreeze: %d %v", code, m)
		}
		code, m := b.deleteNow(p.bPID, "", true)
		if code/100 != 2 || asInt(m["deleted_bytes"]) <= 0 {
			t.Fatalf("delete now = %d %v, want 2xx with deleted_bytes", code, m)
		}
		if !gone(b.repoDir(p.bPID)) {
			t.Errorf("the area is still there after delete now answered")
		}
		// A learns that its data on B is gone.
		waitFor(t, 30*time.Second, "A to learn that B deleted its data", func() string {
			if u := unpairOf(a.mustPJ(p.aPID)); !jbool(u, "my_data_deleted") {
				return dump(u)
			}
			return ""
		})
		// B's record goes 30 days after its deletion (§22.3.6): A still
		// keeps B's area, so B never hears of A's deletion first.
		waitFor(t, 60*time.Second, "B's record to be removed", func() string {
			if sb := b.pstatus(p.bPID); sb != "gone" {
				return "B " + sb
			}
			return ""
		})
		// A's own setting is until_approved, and on A it is also the hold
		// of B's (empty) area there (§21.2: effective = longer(mine,
		// theirs)). So A keeps B's area and its record, long past A's
		// 30-day grace, until A's own "delete now" (§22.3.5, §22.3.6).
		pA := a.mustPJ(p.aPID)
		if pA["status"] != "unpaired" || jbool(unpairOf(pA), "their_data_deleted") || !deleteAt(pA).IsZero() || gone(a.repoDir(p.aPID)) {
			t.Fatalf("A under until approved: status %v, unpair %v, area gone %v; want B's area kept and no delete_at",
				pA["status"], dump(unpairOf(pA)), gone(a.repoDir(p.aPID)))
		}
		if warningOf(pA, "unpair_waiting_approval") == nil {
			t.Errorf("no unpair_waiting_approval warning on A: %v", pA["warnings"])
		}
		if code, m := a.deleteNow(p.aPID, "", true); code/100 != 2 {
			t.Fatalf("A's delete now = %d %v, want 2xx", code, m)
		}
		if !gone(a.repoDir(p.aPID)) {
			t.Errorf("B's area on A is still there after A's delete now answered")
		}
		// Both records are now gone: A already knows B deleted its data.
		waitFor(t, 30*time.Second, "both records to be removed", func() string {
			if sa, sb := a.pstatus(p.aPID), b.pstatus(p.bPID); sa != "gone" || sb != "gone" {
				return "A " + sa + ", B " + sb
			}
			return ""
		})
	})
}

// TestUnpairUndo: undo (§22.3.7, e2e 4).
func TestUnpairUndo(t *testing.T) {
	t.Parallel()
	t.Run("after_the_partner_learned", func(t *testing.T) {
		p := newPairLife(t, true)
		a, b := p.a, p.b
		hookA, hookB := newS2Webhook(t), newS2Webhook(t)
		a.alertsOn(hookA, nil)
		b.alertsOn(hookB, nil)
		a.mustUnpair(p.aPID)
		b.waitStatus(p.bPID, "unpaired", 30*time.Second)
		// The other side cannot undo what it did not do (§22.3.7).
		if code, m := b.unpairUndo(p.bPID); code != http.StatusConflict {
			t.Errorf("B's undo of A's unpair = %d %v, want 409", code, m)
		}
		if code, m := a.unpairUndo(p.aPID); code/100 != 2 {
			t.Fatalf("A's undo = %d %v", code, m)
		}
		a.waitStatus(p.aPID, "active", 60*time.Second)
		b.waitStatus(p.bPID, "active", 60*time.Second)
		// The destination is back and the mirror works again.
		set := a.getSet(p.setID)
		if destinationDropped(set, p.aPID, b.name) {
			t.Errorf("the destination was not restored: %v", set["destinations"])
		}
		addFile(t, p.src, "after-undo.bin", 100_000)
		a.backupNow(p.setID)
		a.waitMirrored(p.setID, p.remote(), 120*time.Second)
		a.setRestic(t, b.name, p.setID).restoreAndCompare(p.src)
		// B accepts uploads again (no 403).
		repoURL := jstr(a.mustPJ(p.aPID), "repo_url")
		path, body := randObject(t, "locks", 100)
		if r, err := rawHTTP(netDial, fwdAddr(repoURL), "POST", path, body, 30*time.Second); err != nil || r.Status != http.StatusOK {
			t.Errorf("a write after the undo = %+v, %v", r, err)
		}
		waitFor(t, 30*time.Second, "the unpaired alerts to clear", func() string {
			for _, h := range []*s2Webhook{hookA, hookB} {
				if s := strings.Join(alertSeq(h, "unpaired"), ","); s != "started,cleared" {
					return s
				}
			}
			return ""
		})
		if n := a.eventCount("unpair", ""); n < 2 {
			t.Errorf("A has %d unpair events, want the unpair and the resume", n)
		}
	})

	t.Run("before_the_partner_learned", func(t *testing.T) {
		p := newPairLife(t, true)
		a, b := p.a, p.b
		port := b.status().Box.UDPPort
		b.stop()
		a.mustUnpair(p.aPID)
		if code, m := a.unpairUndo(p.aPID); code/100 != 2 {
			t.Fatalf("A's undo with B down = %d %v", code, m)
		}
		// B is not told of the unpair, only of the undo, which it answers
		// as an active pairing (§22.3.7).
		b.cfg.UDPPort = &port
		b.start()
		a.waitStatus(p.aPID, "active", 90*time.Second)
		if s := b.pstatus(p.bPID); s != "active" {
			t.Errorf("B is %s, want active (it never learned the unpair)", s)
		}
		if n := b.eventCount("unpair", ""); n != 0 {
			t.Errorf("B has %d unpair events although it was never told", n)
		}
		if destinationDropped(a.getSet(p.setID), p.aPID, b.name) {
			t.Errorf("the destination was not restored")
		}
	})

	t.Run("refused_after_delete_now", func(t *testing.T) {
		p := newPairLife(t, true)
		a, b := p.a, p.b
		a.mustUnpair(p.aPID)
		b.waitStatus(p.bPID, "unpaired", 30*time.Second)
		if code, m := b.deleteNow(p.bPID, "", true); code/100 != 2 {
			t.Fatalf("B's delete now = %d %v", code, m)
		}
		// A may ask (it ended the pairing and deleted nothing), but B's
		// answer is 409 cannot_resume: nothing comes back (§22.3.7).
		if code, m := a.unpairUndo(p.aPID); code/100 != 2 && code != http.StatusConflict {
			t.Fatalf("A's undo = %d %v", code, m)
		}
		waitFor(t, 60*time.Second, "A to learn that B cannot resume", func() string {
			q := a.mustPJ(p.aPID)
			if q["status"] != "unpaired" || jstr(unpairOf(q), "cancel_error") == "" {
				return dump(unpairOf(q))
			}
			return ""
		})
		if s := b.pstatus(p.bPID); s != "unpaired" && s != "gone" {
			t.Errorf("B is %s after refusing, want unpaired", s)
		}
	})
}
