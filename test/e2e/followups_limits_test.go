package e2e

// The owner follow-ups after M7 (contracts §23), end to end: the set
// limit, the burst additions and the first hold value (§23.15 scenarios
// 5 to 7).

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// theirMaxSets is the storer's view of what it accepts from the partner:
// their_data.max_sets and its reason.
func theirMaxSets(p map[string]any) (int64, string) {
	return asInt(jn(p, "their_data", "max_sets")), jstr(p, "their_data", "max_sets_reason")
}

// fwdCreate creates a set repository on the friend through the owner's
// forwarder (what the mirror does before restic init), and uploads its
// config (a set directory without files is dropped at the next start).
func fwdCreate(t *testing.T, fwd, setID string) int {
	t.Helper()
	r, err := rawHTTP(netDial, fwd, "POST", "/sets/"+setID+"/?create=true", nil, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status == http.StatusOK {
		if c, err := rawHTTP(netDial, fwd, "POST", "/sets/"+setID+"/config", []byte("cfg"), 30*time.Second); err != nil || c.Status != http.StatusOK {
			t.Fatalf("config of set %s: %+v, %v", setID, c, err)
		}
	}
	return r.Status
}

// TestFollowupsSetLimit (§23.15 scenario 5): Bob accepts 3 sets from
// Alice: her fourth is refused, on her box (409 naming the limit) and on
// his (403); after Bob raises it to 5 it is accepted; lowering to 2
// keeps the 4. With Alice's box playing M7, Bob's limit for her is
// min(setting, 15).
func TestFollowupsSetLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startStorageBox("alice-nas", 2)
	b := w.startStorageBox("bob-pi", 3)
	w.pair(a, b, 500_000_000, 500_000_000)
	aliceID, bobID := b.partnerID(a.name), a.partnerID(b.name)
	// Bob's limit for Alice is 64 once her first status request said she
	// can see more than 16 entries (15 until then).
	b.waitPJ(aliceID, 60*time.Second, "Bob's limit for a current server", func(p map[string]any) bool {
		n, r := theirMaxSets(p)
		return n == 64 && r == ""
	})
	b.putSettings(map[string]any{"max_sets_per_friend": 3})
	a.waitPJ(bobID, 150*time.Second, "Alice's server sees Bob's limit 3", func(p map[string]any) bool {
		return asInt(jn(p, "my_data", "max_sets")) == 3
	})
	src := srcDir(t, 51)
	var ids []string
	for i := range 3 {
		ids = append(ids, setID(t, a.createSet(fmt.Sprintf("Set %d", i), []string{src}, b.name)))
	}
	code, text := a.apiText(http.MethodPost, "/v1/sets", map[string]any{"label": "Set 3", "sources": []string{src}, "destinations": []string{b.name}})
	if code != http.StatusConflict || !strings.Contains(text, "at most 3") {
		t.Errorf("the fourth set: %d %s; want 409 naming 3", code, text)
	}
	// An all_friends set is not refused on Alice's box (advisory, §23.5.4):
	// Bob's box answers 403 for it.
	every := setID(t, a.mustAPI(http.MethodPost, "/v1/sets", map[string]any{"label": "Everyone", "sources": []string{src}, "all_friends": true}))
	fwd := a.partner(b.name).Forwarder
	for _, id := range ids {
		if st := fwdCreate(t, fwd, id); st != http.StatusOK {
			t.Fatalf("set %s on Bob's server: %d", id, st)
		}
	}
	if st := fwdCreate(t, fwd, every); st != http.StatusForbidden {
		t.Errorf("the fourth set on Bob's server: %d, want 403", st)
	}
	// Raised to 5: accepted.
	b.putSettings(map[string]any{"max_sets_per_friend": 5})
	if st := fwdCreate(t, fwd, every); st != http.StatusOK {
		t.Errorf("the fourth set after raising the limit: %d, want 200", st)
	}
	// Lowered to 2: the 4 stay served, a fifth is refused.
	b.putSettings(map[string]any{"max_sets_per_friend": 2})
	for _, id := range append(ids, every) {
		if r, err := rawHTTP(netDial, fwd, "GET", "/sets/"+id+"/config", nil, 30*time.Second); err != nil || r.Status != http.StatusOK {
			t.Errorf("set %s after lowering: %+v %v", id, r, err)
		}
	}
	if st := fwdCreate(t, fwd, newSetID(t)); st != http.StatusForbidden {
		t.Errorf("a fifth set after lowering: %d, want 403", st)
	}
	a.waitPJ(bobID, 150*time.Second, "Alice's server sees the limit 2 and the 4 sets there", func(p map[string]any) bool {
		return asInt(jn(p, "my_data", "max_sets")) == 2 && warned(p, "sets_over_limit")
	})

	// Carol plays M7: Bob's box accepts at most 15 of her sets.
	c := w.startStorageBoxMod("carol-srv", 4, m7Wire)
	w.pair(c, b, 500_000_000, 500_000_000)
	b.putSettings(map[string]any{"max_sets_per_friend": 64})
	carolID := b.partnerID(c.name)
	pc := b.waitPJ(carolID, 60*time.Second, "Bob's limit for an older server", func(p map[string]any) bool {
		n, r := theirMaxSets(p)
		return n == 15 && r == "older_partner"
	})
	if !warned(pc, "sets_limit_older_partner") {
		t.Errorf("no sets_limit_older_partner warning: %s", dump(pc["warnings"]))
	}
}

// startStorageBoxMod is startStorageBox with a change to the config.
func (w *world) startStorageBoxMod(name string, n int, mod func(*daemon.Config)) *box {
	w.t.Helper()
	b := w.startBox(name, func(c *daemon.Config) {
		tm := daemon.FastTiming()
		c.Timing = &tm
		mod(c)
	})
	b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	b.setManualEndpoint()
	return b
}

// TestFollowupsBurstAdditions (§23.15 scenario 6): with the percentage
// off, deleting more than hold_burst_bytes within the window raises the
// burst alert on both boxes, once, and clears it once; then the same for
// the 7-day percentage (here a 60 s window).
func TestFollowupsBurstAdditions(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	week := func(c *daemon.Config) { setTiming(t, c.Timing, "HoldBurstWeekWindow", 60*time.Second) }
	a := w.startHoldBox("alice-nas", 2, week)
	b := w.startHoldBox("bob-pi", 3, week)
	w.pair(a, b, 500_000_000, 500_000_000)
	hookA, hookB := newS2Webhook(t), newS2Webhook(t)
	bytesOnly := map[string]any{"hold_burst_percent": 0, "hold_burst_bytes": 4 << 20, "hold_burst_snapshots": 0, "hold_burst_week_percent": 0}
	a.alertsOn(hookA, bytesOnly)
	b.alertsOn(hookB, bytesOnly)
	fwd := a.partner(b.name).Forwarder
	if r, err := rawHTTP(netDial, fwd, "POST", "/?create=true", nil, 30*time.Second); err != nil || r.Status != http.StatusOK {
		t.Fatalf("create: %+v %v", r, err)
	}
	upload := func(n, size int) []string {
		var paths []string
		for range n {
			p, body := randObject(t, "data", size)
			if r, err := rawHTTP(netDial, fwd, "POST", p, body, time.Minute); err != nil || r.Status != http.StatusOK {
				t.Fatalf("upload: %+v %v", r, err)
			}
			paths = append(paths, p)
		}
		return paths
	}
	del := func(paths []string) {
		for _, p := range paths {
			if r, err := rawHTTP(netDial, fwd, "DELETE", p, nil, time.Minute); err != nil || r.Status != http.StatusOK {
				t.Fatalf("delete: %+v %v", r, err)
			}
		}
	}
	// 5 MiB of a large repository: far below any percentage.
	upload(10, 4<<20)
	del(upload(5, 1<<20))
	// Each burst raises two alerts on each box, one for the repository and
	// one for all the partner's data (repository ""); they are delivered
	// one after the other, so both are waited for.
	waitAlert := func(what, state string, want int) {
		t.Helper()
		waitFor(t, 3*time.Minute, what, func() string {
			for _, repo := range []string{"default", ""} {
				if hookB.countRepo("hold_burst_their_data", state, repo) != want || hookA.countRepo("hold_burst_my_data", state, repo) != want {
					return "A: " + hookA.dump() + " B: " + hookB.dump()
				}
			}
			return ""
		})
	}
	waitAlert("the size burst alerts", "started", 1)
	if m := hookB.all(); !strings.Contains(dump(m), "the alert amount is 4") {
		t.Errorf("the size alert's text: %s", dump(m))
	}
	waitAlert("the size burst alerts to clear", "cleared", 1)

	// The 7-day percentage only: 20 MiB of 60 MiB, deleted.
	weekOnly := map[string]any{"hold_burst_percent": 0, "hold_burst_bytes": 0, "hold_burst_snapshots": 0, "hold_burst_week_percent": 20}
	a.alertsOn(hookA, weekOnly)
	b.alertsOn(hookB, weekOnly)
	del(upload(5, 4<<20))
	waitAlert("the week burst alerts", "started", 2)
	if p := b.rawPartner(a.name); asInt(jn(p, "hold", "here", "week_moved_bytes")) < 20<<20 {
		t.Errorf("week_moved_bytes: %s", dump(jn(p, "hold", "here")))
	}
	waitAlert("the week burst alerts to clear", "cleared", 2)
	stable(t, 5*time.Second, "burst deliveries", func() string { return hookA.dump() + hookB.dump() })
}

// TestFollowupsFirstHoldValue (§23.15 scenario 7, as amended by §25.6):
// on a new pairing Alice's 90 days apply on Bob's box at once; once her
// first data is stored there, her next push of 14 is pending for 90 days
// (§21.2 C3; before the first data it would apply at once, which
// TestAppFollowupsHoldFirstData covers). With Dave's box playing M7,
// Carol's 7 days wait 30 days.
//
// Each box pushes its own setting (the default 30 days) as soon as the
// pairing connects, so on a pairing made here that default is the first
// value learned, and 90 days is a lengthening. The daemon tests
// TestFirstHoldValueAfterUpgrade and ...WithData cover a first value of 7
// days that reaches a box which could not take a push before, without
// and with the partner's data there (contracts §25.6.2).
func TestFollowupsFirstHoldValue(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	a.mustSetHold(b.name, map[string]any{"days": 90})
	h := b.waitHoldArea(a.name, "here", 60*time.Second, "Bob's server applies 90 days", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "90d"
	})
	if v, pending, _, _ := settingOf(b.holdView(a.name)["theirs"]); v != "90d" || pending != "" {
		t.Errorf("Bob's record of Alice's setting: %s pending %q (%s)", v, pending, dump(h))
	}
	// Alice's first data on Bob's box closes the first-data window.
	byoChurn(t, a.byoRestic(t, b.name, "pw-first-value"), srcDir(t, 207), true, 1, 207)
	b.waitHoldArea(a.name, "here", 30*time.Second, "Bob's server records Alice's first data", func(h map[string]any) bool {
		return h["first_data_at"] != nil && !asBool(h["changes_at_once"])
	})
	a.mustSetHold(b.name, map[string]any{"days": 14})
	waitFor(t, 30*time.Second, "the shortening pending on Bob's server", func() string {
		v, pending, rec, e := settingOf(b.holdView(a.name)["theirs"])
		if v != "90d" || pending != "14d" {
			return v + " " + pending
		}
		near(t, "the shortening's wait", e.Sub(rec), 90*holdDay, 2*time.Second)
		return ""
	})

	// Bob's box plays M7: Carol's first push of 7 days waits 30 days.
	c := w.startHoldBox("carol-srv", 4, nil)
	d := w.startHoldBox("dave-box", 5, m7Wire)
	w.pair(c, d, 500_000_000, 500_000_000)
	c.mustSetHold(d.name, map[string]any{"days": 7})
	waitFor(t, 60*time.Second, "Dave's server records Carol's 7 days as pending", func() string {
		v, pending, rec, e := settingOf(d.holdView(c.name)["theirs"])
		if v != "30d" || pending != "7d" {
			return v + " " + pending
		}
		near(t, "the M7 first value's wait", e.Sub(rec), 30*holdDay, 2*time.Second)
		return ""
	})
}
