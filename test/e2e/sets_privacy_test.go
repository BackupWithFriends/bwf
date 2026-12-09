package e2e

// The label privacy test of contracts §19.8: a backup set's label never
// reaches a friend, on the wire or on disk.

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// startHookedBox is startHealthBox with every tunnel connection of the box
// recorded (daemon.Config.TunnelConnHook).
func (w *world) startHookedBox(name string, n int, rec *recorder) *box {
	w.t.Helper()
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		c.Timing = &tm
		hookTunnel(w.t, c, rec)
	})
	b.putSettings(map[string]any{"forwarder_bind": w.loopbackAddr(n)})
	b.setManualEndpoint()
	return b
}

// TestSetLabelPrivacy: box A creates a set for B and an all_friends set,
// each with a random canary as its label, and backs both up with real
// restic through its forwarder while status polls and liveness pings run
// both ways. The canary, in every encoding of §19.8, must not appear in
// anything A wrote on any tunnel connection (requests and answers
// alike), in any file or file name under B's data directory, in B's log
// lines, or in B's local API answers (status, partner, events, alerts,
// diagnose, settings). A's own local answers do carry it, which proves
// the search can find it.
func TestSetLabelPrivacy(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	recA, recB := &recorder{}, &recorder{}
	a := w.startHookedBox("alice-nas", 2, recA)
	b := w.startHookedBox("bob-pi", 3, recB)
	w.pair(b, a, 500_000_000, 500_000_000)

	var raw [8]byte
	rand.Read(raw[:])
	canary1 := "bwf-canary-" + hex.EncodeToString(raw[:])
	rand.Read(raw[:])
	canary2 := "bwf-canary-" + hex.EncodeToString(raw[:])
	src1, src2 := srcDir(t, 91), srcDir(t, 92)
	id1 := setID(t, a.createSet(canary1, []string{src1}, b.name))
	set2 := a.mustAPI(http.MethodPost, "/v1/sets", map[string]any{"label": canary2, "sources": []string{src2}, "all_friends": true})
	id2 := setID(t, set2)

	key := a.householdKey()
	pm := a.rawPartner(b.name)
	for _, j := range []struct{ id, src string }{{id1, src1}, {id2, src2}} {
		r := newRestic(t, setRepoURL(pm, j.id), setPassword(t, key, j.id))
		r.must(time.Minute, "init")
		r.must(2*time.Minute, "backup", j.src)
	}
	// Status polls both ways, the label in A's own view (so that the
	// polls have something to leak), and several liveness pings.
	time.Sleep(10 * time.Second)

	// Control: the search finds the labels where they belong.
	_, aStatus := a.apiText(http.MethodGet, "/v1/status", nil)
	for _, c := range []string{canary1, canary2} {
		if !strings.Contains(aStatus, c) {
			t.Fatalf("A's own status does not show the label %s (the test cannot detect a leak)", c)
		}
	}
	sent := recA.bytes()
	if !strings.Contains(string(sent), "/sets/"+id1+"/") || !strings.Contains(string(sent), "/sets/"+id2+"/") {
		t.Fatalf("the tunnel recorder did not capture the storage requests for the sets (%d bytes): the hook is not wrapping every connection", len(sent))
	}
	if !strings.Contains(string(sent), "/v1/status") {
		t.Errorf("the recorder did not capture A's control status calls")
	}

	for _, canary := range []string{canary1, canary2} {
		forms := canaryForms(canary)
		var hits []string
		hits = append(hits, leaks(forms, "bytes A wrote into the tunnel", sent)...)
		hits = append(hits, treeContains(t, b.dataDir, forms)...)
		hits = append(hits, leaks(forms, "B's log lines", []byte(logLinesOf(w, "bob-pi")))...)
		for _, path := range []string{"/v1/status", "/v1/partners/alice-nas", "/v1/events", "/v1/alerts", "/v1/diagnose", "/v1/settings"} {
			_, text := b.apiText(http.MethodGet, path, nil)
			hits = append(hits, leaks(forms, "B's GET "+path, []byte(text))...)
		}
		// What B itself wrote back to A (control answers, storage answers)
		// must not hold the label either: B never had it.
		hits = append(hits, leaks(forms, "bytes B wrote into the tunnel", recB.bytes())...)
		if len(hits) > 0 {
			t.Errorf("label %s leaked: %v", canary, hits)
		}
	}
	// B knows the two sets by id, as directories, and nothing more.
	area := b.repoDir(b.partner("alice-nas").ID)
	if got := listing(area + "/sets"); strings.Join(got, " ") != strings.Join(wantIDs(id1, id2)[1:], " ") {
		t.Errorf("B's sets/ = %v, want the two ids", got)
	}
	// B's view lists the ids and no label key at all.
	pb := b.rawPartner("alice-nas")
	for _, e := range pb["their_data"].(map[string]any)["repositories"].([]any) {
		em := e.(map[string]any)
		for k := range em {
			if strings.Contains(k, "label") || strings.Contains(k, "name") {
				t.Errorf("B's repository entry has the field %q: %v", k, em)
			}
		}
	}
}
