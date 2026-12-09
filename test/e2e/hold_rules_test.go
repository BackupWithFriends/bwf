package e2e

// The hold setting rules (contracts §21.2): longer of both sides,
// lengthening at once, shortening only after the old period, "until
// approved" released only by the storing box's owner (§21.5.2).

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// near fails the test unless got is within slack of want.
func near(t *testing.T, what string, got, want, slack time.Duration) {
	t.Helper()
	if d := got - want; d < -slack || d > slack {
		t.Errorf("%s = %v, want %v (+-%v)", what, got.Round(100*time.Millisecond), want, slack)
	}
}

// TestHoldRules walks §21.2 with two boxes and a 500 ms hold day (30 days
// are 15 s):
//   - both sides start at 30 days; the values outside 7..365 and
//     malformed requests are refused; allow-prune answers its message;
//   - each box stores the other's first data (§25.6: before it, changes
//     apply at once);
//   - A asks for 7 days: a shortening, pending for the old 30 days on A's
//     own record, and on B (which records it on arrival, with its own
//     clock), where it raises hold_shortening once; a re-send changes
//     nothing (the pending times stay);
//   - B lengthens to 60 days: at once, on B and in what A sees;
//   - the 7 days take effect on both boxes only after their 30 days, and
//     the effective hold stays the longer 60 days;
//   - B shortens to 14 days: B keeps applying 60 days, for 60 more days.
func TestHoldRules(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	hookB := newS2Webhook(t)
	b.alertsOn(hookB, nil)

	// --- start: 30 days both ways, B has heard from A.
	b.waitHoldArea(a.name, "here", 60*time.Second, "B has A's first push", func(h map[string]any) bool {
		o, _ := h["owner_setting"].(map[string]any)
		return asBool(o["known"])
	})
	for _, c := range []struct {
		box     *box
		partner string
	}{{a, b.name}, {b, a.name}} {
		hv := c.box.holdView(c.partner)
		if v, p, _, _ := settingOf(hv["mine"]); v != "30d" || p != "" {
			t.Errorf("%s: mine = %s %s, want 30d, nothing pending: %s", c.box.name, v, p, dump(hv))
		}
		if e := holdValue(c.box.holdArea(c.partner, "here")["effective"]); e != "30d" {
			t.Errorf("%s: effective here = %s, want 30d", c.box.name, e)
		}
	}

	// --- refused requests change nothing.
	for name, body := range map[string]any{
		"3 days":            map[string]any{"days": 3},
		"400 days":          map[string]any{"days": 400},
		"days and approval": map[string]any{"days": 7, "until_approved": true},
		"nothing":           map[string]any{},
		"unknown key":       map[string]any{"days": 7, "extra": 1},
		"0 days":            map[string]any{"days": 0},
	} {
		if code, m := a.setHold(b.name, body); code != http.StatusBadRequest {
			t.Errorf("PUT hold with %s = %d %v, want 400", name, code, m)
		}
	}
	if v, p, _, _ := settingOf(a.holdView(b.name)["mine"]); v != "30d" || p != "" {
		t.Errorf("a refused request changed A's setting: %s %s", v, p)
	}
	if code, m := a.rawAPI(http.MethodPost, "/v1/partners/"+a.partnerID(b.name)+"/allow-prune", map[string]any{}); code != http.StatusBadRequest ||
		!strings.Contains(dump(m), "hold") {
		t.Errorf("allow-prune = %d %v, want 400 pointing to the hold", code, m)
	}

	// --- Each box stores the other's first data: from then on the delay
	// rules apply (before it, every change applies at once, contracts
	// §25.6).
	byoChurn(t, a.byoRestic(t, b.name, "pw-rules-a"), srcDir(t, 211), true, 1, 211)
	byoChurn(t, b.byoRestic(t, a.name, "pw-rules-b"), srcDir(t, 212), true, 1, 212)
	for _, c := range []struct{ box, peer *box }{{a, b}, {b, a}} {
		c.box.waitHoldArea(c.peer.name, "here", 30*time.Second, "records the friend's first data", func(h map[string]any) bool {
			return h["first_data_at"] != nil && !asBool(h["changes_at_once"])
		})
	}

	// --- A shortens to 7 days: pending for A's old 30 days.
	resp := a.mustSetHold(b.name, map[string]any{"days": 7})
	mine, _ := resp["mine"].(map[string]any)
	if mine == nil {
		mine = a.holdView(b.name)["mine"].(map[string]any)
	}
	v, p, rec, eff := settingOf(mine)
	if v != "30d" || p != "7d" {
		t.Fatalf("A's mine after asking for 7 days = %s, pending %s; want 30d in force and 7d pending: %s", v, p, dump(mine))
	}
	near(t, "A's pending delay", eff.Sub(rec), 30*holdDay, 1500*time.Millisecond)
	aEff := eff
	aRec := rec

	// B records it on arrival, with its own clock, and warns once.
	var bRec, bEff time.Time
	b.waitHoldArea(a.name, "here", 30*time.Second, "B records A's 7 days as pending", func(h map[string]any) bool {
		v, p, r, e := settingOf(h["owner_setting"])
		bRec, bEff = r, e
		return v == "30d" && p == "7d"
	})
	near(t, "B's pending delay for A's 7 days", bEff.Sub(bRec), 30*holdDay, 1500*time.Millisecond)
	waitFor(t, 30*time.Second, "hold_shortening on B", func() string {
		if hookB.countRepo("hold_shortening", "started", "") != 1 {
			return hookB.dump()
		}
		return ""
	})
	if hv := b.rawPartner(a.name); warningOf(hv, "hold_pending_change") == nil {
		t.Errorf("B shows no hold_pending_change warning: %s", dump(hv["warnings"]))
	}

	// A re-send of the same value changes nothing, on either box (G3).
	time.Sleep(2 * time.Second)
	a.mustSetHold(b.name, map[string]any{"days": 7})
	time.Sleep(4 * time.Second) // more than a status poll: A pushes again if it wants
	_, _, rec2, eff2 := settingOf(a.holdView(b.name)["mine"])
	if !rec2.Equal(aRec) || !eff2.Equal(aEff) {
		t.Errorf("a re-send moved A's pending change: %v..%v -> %v..%v", aRec, aEff, rec2, eff2)
	}
	_, _, r2, e2 := settingOf(b.holdArea(a.name, "here")["owner_setting"])
	if !r2.Equal(bRec) || !e2.Equal(bEff) {
		t.Errorf("a re-send moved B's pending change: %v..%v -> %v..%v", bRec, bEff, r2, e2)
	}

	// --- B lengthens to 60 days: at once.
	resp = b.mustSetHold(a.name, map[string]any{"days": 60})
	if v, p, _, _ := settingOf(b.holdView(a.name)["mine"]); v != "60d" || p != "" {
		t.Errorf("B's mine after 60 days = %s, pending %s; want 60d at once: %s", v, p, dump(resp))
	}
	if e := holdValue(b.holdArea(a.name, "here")["effective"]); e != "60d" {
		t.Errorf("B applies %s to A's data right after lengthening; want 60d", e)
	}
	a.waitHoldArea(b.name, "there", 30*time.Second, "A sees B's 60 days", func(h map[string]any) bool {
		sv, _, _, _ := settingOf(h["storer_setting"])
		return sv == "60d" && holdValue(h["effective"]) == "60d"
	})

	// --- A's 7 days take effect after A's old 30 days, and not before.
	if v, _, _, _ := settingOf(a.holdView(b.name)["mine"]); v != "30d" && time.Now().Before(aEff.Add(-time.Second)) {
		t.Errorf("A's 7 days took effect early: mine = %s", v)
	}
	waitFor(t, time.Until(aEff)+30*time.Second, "A's 7 days to take effect", func() string {
		v, p, _, _ := settingOf(a.holdView(b.name)["mine"])
		if v != "7d" || p != "" {
			return "mine = " + v + ", pending " + p
		}
		return ""
	})
	if time.Now().Before(aEff.Add(-time.Second)) {
		t.Errorf("A's 7 days applied at %v, before %v", time.Now(), aEff)
	}
	waitFor(t, time.Until(bEff)+30*time.Second, "B to apply A's 7 days", func() string {
		v, p, _, _ := settingOf(b.holdArea(a.name, "here")["owner_setting"])
		if v != "7d" || p != "" {
			return "A's setting on B = " + v + ", pending " + p
		}
		return ""
	})
	// The longer one rules: B's own 60 days.
	if e := holdValue(b.holdArea(a.name, "here")["effective"]); e != "60d" {
		t.Errorf("effective on B = %s with A at 7 and B at 60, want 60d", e)
	}
	a.waitHoldArea(b.name, "there", 30*time.Second, "A's effective hold there", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "60d"
	})
	waitFor(t, 30*time.Second, "hold_shortening cleared on B", func() string {
		if hookB.countRepo("hold_shortening", "cleared", "") != 1 {
			return hookB.dump()
		}
		return ""
	})

	// --- B shortens 60 -> 14: pending for 60 days on B; still 60 meanwhile.
	b.mustSetHold(a.name, map[string]any{"days": 14})
	bm := b.holdView(a.name)["mine"]
	v, p, rec, eff = settingOf(bm)
	if v != "60d" || p != "14d" {
		t.Fatalf("B's mine after shortening to 14 = %s, pending %s; want 60d in force, 14d pending: %s", v, p, dump(bm))
	}
	near(t, "B's pending delay", eff.Sub(rec), 60*holdDay, 2*time.Second)
	if e := holdValue(b.holdArea(a.name, "here")["effective"]); e != "60d" {
		t.Errorf("B applies %s right after shortening itself, want 60d", e)
	}
	// And the other direction: what A applies to B's data is still the
	// longer of A's 7 and B's 14 asked-for... B's request is only pending
	// on A too, so A applies B's old 60 days until the delay has run.
	waitFor(t, 30*time.Second, "A learns B's pending 14 days", func() string {
		h := a.holdArea(b.name, "here")
		if _, p, _, _ := settingOf(h["owner_setting"]); p != "14d" {
			return dump(h)
		}
		return ""
	})
	if e := holdValue(a.holdArea(b.name, "here")["effective"]); e != "60d" {
		t.Errorf("A applies %s to B's data right after B asked for 14, want 60d", e)
	}
}

// TestHoldUntilApproved: A asks the friend to hold its deletes until the
// friend's owner approves. A's box then deletes everything in its default
// repository (bring-your-own restic, forget --prune). The files sit in B's
// holding area for as long as B does not approve, however long that is;
// nothing on A's side can approve; B's approval releases what is held at
// that moment and nothing deleted later.
func TestHoldUntilApproved(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)

	a.mustSetHold(b.name, map[string]any{"until_approved": true}) // a lengthening: at once
	b.waitHoldArea(a.name, "here", 60*time.Second, "B applies until-approved", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "until_approved"
	})
	a.waitHoldArea(b.name, "there", 30*time.Second, "A sees until-approved", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "until_approved"
	})

	area := areaOf(b, a.name)
	src := filepath.Join(t.TempDir(), "src")
	r := a.byoRestic(t, b.name, "pw-until")
	byoChurn(t, r, src, true, 4, 300)
	pre := objectNames(area)
	byoForgetAll(t, r)
	gone := removedData(pre, objectNames(area))
	if len(gone) == 0 {
		t.Fatal("the forget removed nothing from B's served tree")
	}
	held := heldNames(area, "default")
	for n := range gone {
		if _, ok := held[n]; !ok {
			t.Errorf("deleted object %s is not held on B", n)
		}
	}

	// It waits for B's approval, longer than the 30 days of B's own setting
	// (15 s here) and visible on both boxes.
	ha := b.waitHoldArea(a.name, "here", 30*time.Second, "B shows the files waiting", func(h map[string]any) bool {
		return asInt(h["held_files"]) > 0 && asBool(h["waiting_approval"])
	})
	a.waitHoldArea(b.name, "there", 30*time.Second, "A shows its files waiting for the friend", func(h map[string]any) bool {
		return asBool(h["waiting_approval"])
	})
	if warningOf(b.rawPartner(a.name), "hold_waiting_approval") == nil || warningOf(a.rawPartner(b.name), "hold_waiting_approval") == nil {
		t.Errorf("hold_waiting_approval is not shown on both servers")
	}
	time.Sleep(25 * time.Second)
	if n := len(heldNames(area, "default")); n != len(held) {
		t.Errorf("%d of %d held files were purged without an approval", len(held)-n, len(held))
	}
	if h := b.holdArea(a.name, "here"); !asTime(h["approved_through"]).IsZero() || !asTime(h["next_purge_at"]).IsZero() {
		t.Errorf("approved_through or next_purge_at set without an approval: %s", dump(h))
	}

	// B's owner approves: what is held now goes, within a purge pass.
	res := b.mustHoldAction(a.name, "approve", b.approval(a.name, true))
	if n := asInt(res["released_files"]); n < int64(len(held)) {
		t.Errorf("approve released %d files, %d were held: %s", n, len(held), dump(res))
	}
	waitFor(t, 30*time.Second, "the approved files to be purged", func() string {
		if n := len(heldNames(area, "default")); n > 0 {
			return itoa(n) + " files still held"
		}
		return ""
	})
	b.waitHoldArea(a.name, "here", 30*time.Second, "B's counts drop", func(h map[string]any) bool {
		return asInt(h["held_files"]) == 0 && !asBool(h["waiting_approval"])
	})
	_ = ha

	// A second wave of deletes is not covered by the approval.
	byoChurn(t, r, src, false, 3, 400)
	byoForgetAll(t, r)
	time.Sleep(6 * time.Second)
	if n := len(heldNames(area, "default")); n == 0 {
		t.Errorf("files deleted after the approval were purged without a new one")
	}
	if h := b.holdArea(a.name, "here"); !asBool(h["waiting_approval"]) {
		t.Errorf("B does not show the second wave as waiting: %s", dump(h))
	}
}
