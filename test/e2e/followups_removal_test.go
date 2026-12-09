package e2e

// The owner follow-ups after M7 (contracts §23), end to end: removals by
// the storing box's owner and the notice to the friend (§23.15 scenarios
// 1 to 4). The boxes run in this process, as every e2e test here, with
// real restic, a loopback rendezvous and short hold days.

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// m7Wire makes a box behave as an M7 box on the wire (contracts §23.14).
func m7Wire(c *daemon.Config) { c.M7Wire = true }

// approvalOver is approval with the override of a freeze.
func (b *box) approvalOver(partner string, confirmBurst bool) map[string]any {
	b.w.t.Helper()
	body := b.approval(partner, confirmBurst)
	body["override_freeze"] = true
	return body
}

// deleteNowOver is deleteNow with override_freeze.
func (b *box) deleteNowOver(id string, confirmBurst bool) (int, map[string]any) {
	b.w.t.Helper()
	through := jstr(b.mustPJ(id), "hold", "as_of")
	return b.lifeCall(http.MethodPost, "/v1/partners/"+id+"/unpair/delete",
		map[string]any{"through": through, "confirm_burst": confirmBurst, "override_freeze": true})
}

// removalsOf is the pairing's "removals" (the storer's records).
func removalsOf(p map[string]any) []map[string]any {
	var out []map[string]any
	list, _ := p["removals"].([]any)
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// lastNotified is the "notified" of the pairing's newest record, "" if
// none.
func lastNotified(p map[string]any) string {
	rs := removalsOf(p)
	if len(rs) == 0 {
		return ""
	}
	s, _ := rs[len(rs)-1]["notified"].(string)
	return s
}

// partnerRemoval is the pairing's "removed_by_partner", nil if none.
func partnerRemoval(p map[string]any) map[string]any {
	m, _ := p["removed_by_partner"].(map[string]any)
	return m
}

func warned(p map[string]any, code string) bool {
	list, _ := p["warnings"].([]any)
	return slices.ContainsFunc(list, func(e any) bool {
		m, _ := e.(map[string]any)
		return m["code"] == code
	})
}

// removalPair starts Alice's and Bob's boxes (mods may be nil), pairs
// them, turns alerts on with a webhook on each and makes Alice's hold
// "until approved".
func removalPair(t *testing.T, modA, modB func(*daemon.Config)) (w *world, a, b *box, hookA, hookB *s2Webhook) {
	t.Helper()
	findRestic(t)
	w = newWorld(t)
	a = w.startLifeBox("alice-nas", 2, modA)
	b = w.startLifeBox("bob-pi", 3, modB)
	w.pair(a, b, 500_000_000, 500_000_000)
	hookA, hookB = newS2Webhook(t), newS2Webhook(t)
	a.alertsOn(hookA, nil)
	b.alertsOn(hookB, nil)
	a.mustSetHold(b.name, map[string]any{"until_approved": true})
	b.waitHoldArea(a.name, "here", 60*time.Second, "B applies until-approved", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "until_approved"
	})
	return w, a, b, hookA, hookB
}

// TestFollowupsHeldOverFreeze (§23.15 scenario 1): Alice's box deletes
// all of its data on Bob's box (the burst alert starts); Alice freezes
// it there; Bob's owner deletes the held files over the freeze. Alice's
// webhook gets the notice once; what is left on Bob's box still passes
// restic check (no deleted held file was ever served).
func TestFollowupsHeldOverFreeze(t *testing.T) {
	t.Parallel()
	_, a, b, hookA, hookB := removalPair(t, nil, nil)
	area := areaOf(b, a.name)
	src := filepath.Join(t.TempDir(), "src")
	r := a.byoRestic(t, b.name, "pw-followups-1")
	byoChurn(t, r, src, true, 4, 700)
	if n := byoForgetAll(t, r); n == 0 {
		t.Fatal("nothing forgotten")
	}
	held := heldNames(area, "default")
	if len(held) == 0 {
		t.Fatal("nothing held after the forget")
	}
	waitFor(t, 90*time.Second, "the burst alert on Bob's server", func() string {
		if hookB.count("hold_burst_their_data", "started", "") < 1 {
			return hookB.dump()
		}
		return ""
	})

	// Alice freezes her data there.
	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	b.waitHoldArea(a.name, "here", 60*time.Second, "Alice's freeze on Bob's server", func(h map[string]any) bool { return asBool(h["frozen_by_owner"]) })

	// Without the override: refused, naming it.
	if code, m := b.holdAction(a.name, "approve", b.approval(a.name, true)); code != http.StatusConflict || !strings.Contains(dump(m), "override") {
		t.Fatalf("approve over the freeze without the override = %d %v, want 409 naming the override", code, m)
	}
	// Without confirm_burst: still refused while the burst alert is on.
	if code, _ := b.holdAction(a.name, "approve", b.approvalOver(a.name, false)); code != http.StatusConflict {
		t.Fatalf("approve over the freeze without confirm_burst = %d, want 409", code)
	}
	res := b.mustHoldAction(a.name, "approve", b.approvalOver(a.name, true))
	if n := asInt(res["released_files"]); n != int64(len(held)) {
		t.Errorf("released %d files, %d were held: %s", n, len(held), dump(res))
	}
	if o, _ := res["overrode"].([]any); len(o) != 1 || o[0] != "owner_freeze" {
		t.Errorf("overrode = %v, want [owner_freeze]", res["overrode"])
	}
	if left := heldNames(area, "default"); len(left) != 0 {
		t.Errorf("%d files still held", len(left))
	}
	if h := b.holdArea(a.name, "here"); !asBool(h["frozen_by_owner"]) {
		t.Errorf("the freeze was lifted by the removal: %s", dump(h))
	}

	// Alice's box is told: one notice, the warning, the record delivered.
	bobID, aliceID := a.partnerID(b.name), b.partnerID(a.name)
	b.waitPJ(aliceID, 60*time.Second, "the record delivered", func(p map[string]any) bool { return lastNotified(p) == "yes" })
	p := a.waitPJ(bobID, 60*time.Second, "Alice learns the removal", func(p map[string]any) bool { return partnerRemoval(p) != nil })
	if pr := partnerRemoval(p); jstr(pr, "kind") != "held" || !strings.Contains(jstr(pr, "message"), "although you had frozen it") || !warned(p, "removed_by_partner") {
		t.Errorf("Alice's view: %s", dump(pr))
	}
	waitFor(t, 60*time.Second, "the notice on Alice's webhook", func() string {
		if hookA.count("removed_my_data", "notice", "") != 1 {
			return hookA.dump()
		}
		return ""
	})
	stable(t, 8*time.Second, "notice deliveries", func() string { return itoa(hookA.count("removed_my_data", "notice", "")) })

	// What is left is consistent: restic check passes.
	r.must(3*time.Minute, "check")
}

// TestFollowupsDeleteNowOverFreeze (§23.15 scenario 2): Alice ends the
// pairing and freezes her data on Bob's box; Bob deletes it now with the
// override. The area is gone; Alice gets the notice and sees her data
// there deleted.
func TestFollowupsDeleteNowOverFreeze(t *testing.T) {
	t.Parallel()
	_, a, b, hookA, _ := removalPair(t, nil, nil)
	bobID, aliceID := a.partnerID(b.name), b.partnerID(a.name)
	r := a.byoRestic(t, b.name, "pw-followups-2")
	byoChurn(t, r, filepath.Join(t.TempDir(), "src"), true, 2, 800)
	area := areaOf(b, a.name)

	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	b.waitHoldArea(a.name, "here", 60*time.Second, "Alice's freeze on Bob's server", func(h map[string]any) bool { return asBool(h["frozen_by_owner"]) })
	a.mustUnpair(bobID)
	b.waitStatus(aliceID, "unpaired", 60*time.Second)

	if code, m := b.deleteNow(aliceID, "", false); code != http.StatusConflict {
		t.Fatalf("delete now over the freeze without the override = %d %v", code, m)
	}
	code, res := b.deleteNowOver(aliceID, false)
	if code != http.StatusOK {
		t.Fatalf("delete now with the override = %d %v", code, res)
	}
	if _, err := os.Stat(area); !os.IsNotExist(err) {
		t.Errorf("the area is still there: %v", err)
	}
	if o, _ := res["overrode"].([]any); !slices.Contains(o, any("owner_freeze")) || !slices.Contains(o, any("grace")) {
		t.Errorf("overrode = %v", res["overrode"])
	}
	p := a.waitPJ(bobID, 60*time.Second, "Alice learns the deletion", func(p map[string]any) bool {
		return partnerRemoval(p) != nil && jbool(unpairOf(p), "my_data_deleted")
	})
	if pr := partnerRemoval(p); jstr(pr, "kind") != "area" || !strings.Contains(jstr(pr, "message"), "the pairing has ended") {
		t.Errorf("Alice's view: %s", dump(pr))
	}
	waitFor(t, 60*time.Second, "the notice on Alice's webhook", func() string {
		if hookA.count("removed_my_data", "notice", "") != 1 {
			return hookA.dump()
		}
		return ""
	})
}

// TestFollowupsEndAndDelete (§23.15 scenario 3): Bob ends an active
// pairing and deletes Alice's data at once. Bob: unpaired, data deleted,
// no undo. Alice: the pairing ended by Bob, her sets drop Bob, her data
// there deleted, the notice.
func TestFollowupsEndAndDelete(t *testing.T) {
	t.Parallel()
	_, a, b, hookA, _ := removalPair(t, nil, nil)
	bobID, aliceID := a.partnerID(b.name), b.partnerID(a.name)
	src := srcDir(t, 31)
	a.createSet("Photos", []string{src}, b.name)
	area := areaOf(b, a.name)

	code, res := b.deleteNow(aliceID, "", false)
	if code != http.StatusOK {
		t.Fatalf("end and delete = %d %v", code, res)
	}
	pb := b.mustPJ(aliceID)
	if u := unpairOf(pb); jstr(u, "by") != "me" || !jbool(u, "their_data_deleted") || jbool(u, "can_undo") {
		t.Errorf("Bob's view: %s", dump(u))
	}
	if _, err := os.Stat(area); !os.IsNotExist(err) {
		t.Errorf("the area is still there: %v", err)
	}
	if code, _ := b.unpairUndo(aliceID); code != http.StatusConflict {
		t.Errorf("undo after end and delete = %d, want 409", code)
	}
	p := a.waitPJ(bobID, 60*time.Second, "Alice learns the end and the deletion", func(p map[string]any) bool {
		u := unpairOf(p)
		return u != nil && jstr(u, "by") == "partner" && partnerRemoval(p) != nil && jbool(u, "my_data_deleted")
	})
	if pr := partnerRemoval(p); !jbool(pr, "pairing_ended") {
		t.Errorf("Alice's view: %s", dump(pr))
	}
	sets := a.mustAPI(http.MethodGet, "/v1/sets", nil)["sets"].([]any)
	for _, s := range sets {
		for _, d := range jn(s, "destinations").([]any) {
			if jstr(d, "partner_id") == bobID {
				t.Errorf("Alice's set still goes to Bob: %s", dump(s))
			}
		}
	}
	waitFor(t, 60*time.Second, "the notice on Alice's webhook", func() string {
		if hookA.count("removed_my_data", "notice", "") != 1 {
			return hookA.dump()
		}
		return ""
	})
}

// TestFollowupsOlderFriend (§23.15 scenario 4): scenarios 1 and 3 with
// Alice's box playing M7. Nothing breaks; Bob's records say "cannot be
// told"; Alice's box raises no notice and shows M7's views.
func TestFollowupsOlderFriend(t *testing.T) {
	t.Parallel()
	_, a, b, hookA, _ := removalPair(t, m7Wire, nil)
	bobID, aliceID := a.partnerID(b.name), b.partnerID(a.name)
	r := a.byoRestic(t, b.name, "pw-followups-4")
	byoChurn(t, r, filepath.Join(t.TempDir(), "src"), true, 2, 900)
	byoForgetAll(t, r)
	if len(heldNames(areaOf(b, a.name), "default")) == 0 {
		t.Fatal("nothing held")
	}
	a.mustHoldAction(b.name, "freeze", map[string]any{"where": "there"})
	b.waitHoldArea(a.name, "here", 60*time.Second, "Alice's freeze on Bob's server", func(h map[string]any) bool { return asBool(h["frozen_by_owner"]) })
	confirm := asBool(b.holdView(a.name)["burst_here"])
	b.mustHoldAction(a.name, "approve", b.approvalOver(a.name, confirm))
	p := b.waitPJ(aliceID, 60*time.Second, "the record marked unsupported", func(p map[string]any) bool { return lastNotified(p) == "unsupported" })
	if !warned(p, "removal_unsupported") {
		t.Errorf("no removal_unsupported warning: %s", dump(p["warnings"]))
	}

	// (c) on the older friend.
	if code, res := b.deleteNowOver(aliceID, asBool(b.holdView(a.name)["burst_here"])); code != http.StatusOK {
		t.Fatalf("end and delete = %d %v", code, res)
	}
	pa := a.waitPJ(bobID, 60*time.Second, "Alice's server learns the unpair (M7)", func(p map[string]any) bool {
		return jstr(unpairOf(p), "by") == "partner"
	})
	if partnerRemoval(pa) != nil {
		t.Errorf("an M7 server shows a friend removal: %s", dump(pa))
	}
	stable(t, 5*time.Second, "notices on Alice's webhook", func() string { return itoa(hookA.count("removed_my_data", "notice", "")) })
	if n := hookA.count("removed_my_data", "notice", ""); n != 0 {
		t.Errorf("%d notices on an M7 server", n)
	}
	if n := len(removalsOf(b.mustPJ(aliceID))); n != 2 {
		t.Errorf("Bob's server has %d records, want 2", n)
	}
}
