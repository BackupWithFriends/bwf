package e2e

import (
	"strings"
	"testing"
	"time"
)

// Owner follow-ups after laptop app slice 1 (contracts §25.6, §25.9):
// hold changes apply at once until the first data, then the shortening
// delay applies.

// TestAppFollowupsHoldFirstData: two fresh boxes both choose 7 days
// before any upload and get 7 at once, on both boxes and both settings;
// each reports that changes apply at once (also to the owner, through
// the status report). After Alice's first upload to Bob's box, a
// shortening of her hold for her data there waits for the old period,
// and the owner sees when her first data arrived; `bwf hold` says so.
func TestAppFollowupsHoldFirstData(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("box-a", 2, nil)
	b := w.startHoldBox("box-b", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	// Each box's own default reaches the other first (§21.3.2).
	for _, x := range []struct{ box, peer *box }{{a, b}, {b, a}} {
		x.box.waitHoldArea(x.peer.name, "here", 60*time.Second, "knows the friend's setting", func(h map[string]any) bool {
			v, _, _, _ := settingOf(x.box.holdView(x.peer.name)["theirs"])
			return v == "30d"
		})
	}
	a.mustSetHold(b.name, map[string]any{"days": 7})
	b.mustSetHold(a.name, map[string]any{"days": 7})
	for _, x := range []struct{ box, peer *box }{{a, b}, {b, a}} {
		waitFor(t, 60*time.Second, x.box.name+" applies 7 days at once", func() string {
			hv := x.box.holdView(x.peer.name)
			mine, mp, _, _ := settingOf(hv["mine"])
			theirs, tp, _, _ := settingOf(hv["theirs"])
			here, there := x.box.holdArea(x.peer.name, "here"), x.box.holdArea(x.peer.name, "there")
			if mine != "7d" || mp != "" || theirs != "7d" || tp != "" || holdValue(here["effective"]) != "7d" ||
				!asBool(here["changes_at_once"]) || here["first_data_at"] != nil ||
				!asBool(there["changes_at_once"]) || holdValue(there["effective"]) != "7d" {
				return dump(hv)
			}
			return ""
		})
	}
	if out, _, code := a.cli("", "hold", b.name); code != 0 || !strings.Contains(out, "none yet: a change of either setting applies at once") {
		t.Errorf("bwf hold before any data: %d %q", code, out)
	}

	// Alice's first data on Bob's box.
	byoChurn(t, a.byoRestic(t, b.name, "pw-first-data"), srcDir(t, 251), true, 1, 251)
	here := b.waitHoldArea(a.name, "here", 30*time.Second, "records Alice's first data", func(h map[string]any) bool {
		return h["first_data_at"] != nil && !asBool(h["changes_at_once"])
	})
	a.waitHoldArea(b.name, "there", 60*time.Second, "Alice sees her first data there", func(h map[string]any) bool {
		return h["first_data_at"] == here["first_data_at"] && !asBool(h["changes_at_once"])
	})
	if out, _, code := a.cli("", "hold", b.name); code != 0 || !strings.Contains(out, "a shorter setting waits for the old period") {
		t.Errorf("bwf hold after the first data: %d %q", code, out)
	}

	// Now a lengthening applies at once and a shortening waits.
	a.mustSetHold(b.name, map[string]any{"days": 30})
	b.waitHoldArea(a.name, "here", 60*time.Second, "applies Alice's 30 days", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "30d"
	})
	a.mustSetHold(b.name, map[string]any{"days": 7})
	waitFor(t, 60*time.Second, "Alice's shortening waits on Bob's server", func() string {
		v, pending, rec, e := settingOf(b.holdView(a.name)["theirs"])
		if v != "30d" || pending != "7d" {
			return v + " " + pending
		}
		near(t, "the shortening's wait", e.Sub(rec), 30*holdDay, 2*time.Second)
		return ""
	})
	if h := b.holdArea(a.name, "here"); holdValue(h["effective"]) != "30d" {
		t.Errorf("Bob's server applies %s to Alice's data, want 30d until the delay ends", holdValue(h["effective"]))
	}
	// Bob has stored nothing on Alice's box: there, changes still apply
	// at once.
	if h := a.holdArea(b.name, "here"); !asBool(h["changes_at_once"]) || h["first_data_at"] != nil {
		t.Errorf("Alice's server, holding nothing of Bob's: %s", dump(h))
	}
}
