package e2e

// Repair of a damaged copy (contracts §21.8.4) and purge of a deleted set
// (§21.6).

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRepairDamagedObject: a byte flips in a pack of A's set on B's disk.
// B's scrub reports it (alerts start once on both boxes, the file is not
// touched by B). A's next mirror round deletes the damaged object on B
// (it goes to the hold) and uploads it again from A's own, verified copy.
// Afterwards the file on B hashes to its name, the scrub report clears
// (corrupt_files 0, the alerts clear once on both boxes), the round counts
// a repair, and B's copy passes restic check --read-data and restores.
func TestRepairDamagedObject(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	hookA, hookB := newS2Webhook(t), newS2Webhook(t)
	a.alertsOn(hookA, nil)
	b.alertsOn(hookB, nil)

	src := srcDir(t, 91)
	id := setID(t, a.createSet("Repaired", []string{src}, b.name))
	a.backupNow(id)
	remote := remoteSet(b, a.name, id)
	a.waitMirrored(id, remote, 90*time.Second)
	waitFor(t, 60*time.Second, "a clean scrub pass on B", func() string {
		s := scrubOf(b.rawPartner(a.name), "their_data", id)
		if !s.Found || s.LastPass.IsZero() || s.Checked == 0 {
			return dump(s.Raw)
		}
		return ""
	})

	// Damage the biggest pack on B only.
	pack := biggestPack(t, remote)
	name := filepath.Base(pack)
	flipByte(t, pack)
	if sha256File(pack) == name {
		t.Fatal("the flipped pack still hashes to its name")
	}
	waitFor(t, 90*time.Second, "B's scrub to report the damage", func() string {
		if s := scrubOf(b.rawPartner(a.name), "their_data", id); s.Corrupt < 1 {
			return dump(s.Raw)
		}
		return ""
	})
	waitFor(t, 60*time.Second, "the alerts to start", func() string {
		if hookB.count("scrub_corrupt_their_data", "started", id) != 1 || hookA.count("scrub_corrupt_my_data", "started", id) != 1 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})

	// A's next round repairs it. A new backup makes sure a round runs.
	addFile(t, src, "next.bin", 100_000)
	a.backupNow(id)
	waitFor(t, 3*time.Minute, "the damaged pack to be replaced on B", func() string {
		if got := sha256File(pack); got != name {
			return "B's " + name[:8] + " hashes to " + got
		}
		return ""
	})
	waitFor(t, 2*time.Minute, "the repair in A's mirror state", func() string {
		d := destOf(a.getSet(id), a.partner(b.name).ID, b.name)
		if n, _ := mirrorNum(d, "repaired_files"); n < 1 {
			return dump(d)
		}
		return ""
	})
	// The scrub report clears on B and then on A, each alert exactly once.
	waitFor(t, 3*time.Minute, "the scrub report to clear", func() string {
		s := scrubOf(b.rawPartner(a.name), "their_data", id)
		if s.Corrupt != 0 || s.LastPass.IsZero() {
			return "B: " + dump(s.Raw)
		}
		if hookB.count("scrub_corrupt_their_data", "cleared", id) != 1 || hookA.count("scrub_corrupt_my_data", "cleared", id) != 1 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
	waitFor(t, 60*time.Second, "A's view of the scrub to clear", func() string {
		if s := scrubOf(a.rawPartner(b.name), "my_data", id); s.Corrupt != 0 {
			return dump(s.Raw)
		}
		return ""
	})
	stable(t, 8*time.Second, "alert deliveries after the repair", func() string { return hookA.dump() + hookB.dump() })
	for _, c := range []struct {
		h         *s2Webhook
		cond, who string
	}{{hookB, "scrub_corrupt_their_data", "B"}, {hookA, "scrub_corrupt_my_data", "A"}} {
		if s, c2 := c.h.count(c.cond, "started", id), c.h.count(c.cond, "cleared", id); s != 1 || c2 != 1 {
			t.Errorf("%s: %s started %d, cleared %d; want once each", c.who, c.cond, s, c2)
		}
	}
	mirror := a.setRestic(t, b.name, id)
	mirror.must(3*time.Minute, "check", "--read-data")
	mirror.restoreAndCompare(src)
}

// TestSetDeletePurgesFriends: A deletes a set with "also delete its copies
// on friends" (DELETE /v1/sets/{id}?purge_friends=true). B's copy goes to
// the hold, and while it is held the slot stays used: with B's limit
// lowered to 3 and 2 other sets B refuses a 4th. After the hold B releases the slot (the directory and
// its held files are gone), A's purge record ends, a new set is accepted
// and A's own repository is untouched.
func TestSetDeletePurgesFriends(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHoldBox("alice-nas", 2, nil)
	b := w.startHoldBox("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	// 90 days: a 45 s hold, so the slot is still used when it is probed.
	a.mustSetHold(b.name, map[string]any{"days": 90})
	b.waitHoldArea(a.name, "here", 60*time.Second, "B applies 90 days", func(h map[string]any) bool {
		return holdValue(h["effective"]) == "90d"
	})

	src := srcDir(t, 111)
	id := setID(t, a.createSet("Doomed", []string{src}, b.name))
	a.backupNow(id)
	remote := remoteSet(b, a.name, id)
	a.waitMirrored(id, remote, 90*time.Second)
	area := areaOf(b, a.name)
	objs := objectNames(remote)

	// B accepts 3 of A's sets (contracts §23.5; the default is 64): 2
	// other sets through A's forwarder make 3 in all, the limit.
	b.putSettings(map[string]any{"max_sets_per_friend": 3})
	addr := fwdAddr(a.rawPartner(b.name)["repo_url"].(string))
	for i := 0; i < 2; i++ {
		other := newSetID(t)
		createSetRepo(t, netDial, addr, other)
		if r, err := rawHTTP(netDial, addr, "POST", "/sets/"+other+"/config", []byte("cfg"), 20*time.Second); err != nil || r.Status != http.StatusOK {
			t.Fatalf("config of set %d: %+v, %v", i, r, err)
		}
	}
	probe := func() int {
		r, err := rawHTTP(netDial, addr, "POST", "/sets/"+newSetID(t)+"/?create=true", nil, 20*time.Second)
		if err != nil {
			t.Fatalf("probing for a free slot: %v", err)
		}
		return r.Status
	}
	if st := probe(); st != http.StatusForbidden {
		t.Fatalf("the 4th set answered %d before the delete, want 403", st)
	}

	// Delete the set and ask for the friends' copies to go too.
	resp := a.mustAPI("DELETE", "/v1/sets/"+id+"?purge_friends=true", nil)
	if p, _ := resp["purges"].([]any); len(p) != 1 {
		t.Fatalf("DELETE ?purge_friends=true answered %s, want one purge", dump(resp))
	}
	waitFor(t, 90*time.Second, "the copy to leave B's served tree", func() string {
		if n := len(objectNames(remote)); n > 1 { // config may stay
			_, sp := a.rawAPI("GET", "/v1/set-purges", nil)
			return itoa(n) + " objects still served; A's purges: " + dump(sp) + "\nA's events: " + a.eventsText()
		}
		return ""
	})
	held := heldNames(area, id)
	for n, rel := range objs {
		if rel == "config" {
			continue
		}
		if _, ok := held[n]; !ok {
			t.Errorf("object %s (%s) is not in the holding area", n, rel)
		}
	}
	// The copy is held, the slot still used.
	if st := probe(); st != http.StatusForbidden {
		t.Errorf("a new set answered %d while the old one is held, want 403", st)
	}
	waitFor(t, 30*time.Second, "A's purge record to show the held state", func() string {
		_, m := a.rawAPI("GET", "/v1/set-purges", nil)
		l, _ := m["purges"].([]any)
		if len(l) != 1 {
			return dump(m)
		}
		if p, _ := l[0].(map[string]any); p["state"] != "held" {
			return dump(p)
		}
		return ""
	})

	// After the hold the slot is free.
	waitFor(t, 3*time.Minute, "the set's directory and held files to be removed on B", func() string {
		if dirExists(remote) || dirExists(filepath.Join(area, ".bwf-hold", id)) {
			return "sets/" + id[:8] + " or its hold directory still exists"
		}
		return ""
	})
	if st := probe(); st != http.StatusOK {
		t.Errorf("a new set answered %d after the release, want 200", st)
	}
	waitFor(t, 60*time.Second, "A's purge record to end", func() string {
		_, m := a.rawAPI("GET", "/v1/set-purges", nil)
		if l, _ := m["purges"].([]any); len(l) != 0 {
			return dump(m)
		}
		return ""
	})
	// A's own repository is not deleted (§21.6.2).
	if _, err := os.Stat(filepath.Join(a.localRepo(id), "config")); err != nil {
		t.Errorf("A's local repository of the deleted set is gone: %v", err)
	}
}
