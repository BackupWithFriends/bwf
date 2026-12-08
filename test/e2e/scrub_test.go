package e2e

// Scrub on the storing box (contracts §19.11).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scrubEntry is the "scrub" object of one repository in a data view of a
// partner ("my_data" or "their_data" of GET /v1/status).
type scrubEntry struct {
	Found            bool
	LastPass         time.Time
	Checked, Corrupt int
	Raw              any
}

func scrubOf(p map[string]any, side, repoID string) scrubEntry {
	dv, _ := p[side].(map[string]any)
	l, _ := dv["repositories"].([]any)
	for _, e := range l {
		em, _ := e.(map[string]any)
		if em == nil || em["id"] != repoID {
			continue
		}
		s, _ := em["scrub"].(map[string]any)
		if s == nil {
			return scrubEntry{Raw: em}
		}
		return scrubEntry{Found: true, LastPass: asTime(s["last_pass_at"]),
			Checked: int(asUint(s["checked_files"])), Corrupt: int(asUint(s["corrupt_files"])), Raw: s}
	}
	return scrubEntry{}
}

// flipByte flips one byte in the middle of the file and returns the new
// content.
func flipByte(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0x5a
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return raw
}

// biggestPack returns the path of the largest data pack under a
// repository directory.
func biggestPack(t *testing.T, repo string) string {
	t.Helper()
	var best string
	var size int64
	for _, rel := range objectNames(repo) {
		if strings.HasPrefix(rel, "data") {
			p := filepath.Join(repo, rel)
			if st, err := os.Stat(p); err == nil && st.Size() > size {
				best, size = p, st.Size()
			}
		}
	}
	if best == "" {
		t.Fatalf("no data pack under %s", repo)
	}
	return best
}

// TestScrubCorruption: B re-hashes the stored objects of A's repositories
// (a set and the default one). After a clean pass, a byte flipped in a
// stored pack makes the next pass report it: the count shows in B's and
// A's views of the repository, `scrub_corrupt_their_data` on B and
// `scrub_corrupt_my_data` on A start exactly once for that repository
// however many more passes run. Scrub itself only reports. The default
// repository (bring your own restic, not mirrored by bwf) keeps its
// damaged file untouched until it is fixed by hand; the set's damaged pack
// is repaired by A's next mirror round (contracts §21.8.4: deleted into
// the hold and uploaded again), which clears the set's alerts once.
func TestScrubCorruption(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startS2Box("alice-nas", 2, nil)
	b := w.startS2Box("bob-pi", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	hookA, hookB := newS2Webhook(t), newS2Webhook(t)
	a.alertsOn(hookA, nil)
	b.alertsOn(hookB, nil)

	src := srcDir(t, 91)
	id := setID(t, a.createSet("Scrubbed", []string{src}, b.name))
	a.backupNow(id)
	remote := remoteSet(b, a.name, id)
	a.waitMirrored(id, remote, 90*time.Second)
	// The default repository too (bring your own restic, §19.5).
	def := newRestic(t, a.rawPartner(b.name)["repo_url"].(string), "pw-default")
	def.must(time.Minute, "init")
	def.must(time.Minute, "backup", src)
	defDir := b.repoDir(b.partner(a.name).ID)

	// A clean pass first: nothing is reported.
	waitFor(t, 60*time.Second, "a clean scrub pass over both repositories", func() string {
		for _, rid := range []string{id, "default"} {
			s := scrubOf(b.rawPartner(a.name), "their_data", rid)
			if !s.Found || s.LastPass.IsZero() || s.Checked == 0 {
				return "B's view of " + rid + ": " + dump(s.Raw)
			}
			if s.Corrupt != 0 {
				t.Fatalf("a clean repository is reported corrupt: %v", s.Raw)
			}
		}
		return ""
	})
	waitFor(t, 30*time.Second, "A's view of B's scrub", func() string {
		if s := scrubOf(a.rawPartner(b.name), "my_data", id); !s.Found || s.LastPass.IsZero() {
			return dump(s.Raw)
		}
		return ""
	})
	if n := hookA.count("scrub_corrupt_my_data", "started", "") + hookB.count("scrub_corrupt_their_data", "started", ""); n != 0 {
		t.Fatalf("scrub alerts on clean data: %s %s", hookA.dump(), hookB.dump())
	}
	a.setRestic(t, b.name, id).must(3*time.Minute, "check", "--read-data")

	// Flip a byte in a stored pack of the set and of the default repository.
	setPack := biggestPack(t, remote)
	defPack := biggestPack(t, defDir)
	flipByte(t, setPack)
	defBad := flipByte(t, defPack)

	// Each view must show the damage; each is latched once seen, because
	// A's timer-driven mirror rounds repair the set's pack (§21.8.4) soon
	// after A's view shows it, which clears the set's count again.
	seen := map[string]bool{}
	waitFor(t, 90*time.Second, "the corruption in both views", func() string {
		for _, c := range []struct {
			v    func() map[string]any
			side string
			rid  string
		}{{func() map[string]any { return b.rawPartner(a.name) }, "their_data", id}, {func() map[string]any { return a.rawPartner(b.name) }, "my_data", id}, {func() map[string]any { return b.rawPartner(a.name) }, "their_data", "default"}} {
			k := c.side + "/" + c.rid
			if seen[k] {
				continue
			}
			if s := scrubOf(c.v(), c.side, c.rid); s.Corrupt < 1 {
				return k + ": " + dump(s.Raw)
			}
			seen[k] = true
		}
		return ""
	})
	waitFor(t, 60*time.Second, "the alerts", func() string {
		if hookB.count("scrub_corrupt_their_data", "started", id) == 0 ||
			hookA.count("scrub_corrupt_my_data", "started", id) == 0 ||
			hookB.count("scrub_corrupt_their_data", "started", "default") == 0 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
	// Scrub only reports: the default repository's damaged pack, which no
	// mirror round touches, is still in place byte for byte. (The set's
	// pack may already be repaired: A's mirror rounds also run on a timer
	// and repair as soon as B's report names the object.)
	if got, err := os.ReadFile(defPack); err != nil || string(got) != string(defBad) {
		t.Errorf("scrub changed or removed the damaged default pack (%v)", err)
	}
	// A's mirror rounds (on the timer, and the one after this backup)
	// meet the damaged set pack on B and repair it (§21.8.4), so the pack
	// on B hashes to its name again and the set's alerts clear exactly
	// once on both boxes. The default repository is not mirrored: its
	// pack stays damaged and untouched and its alert stays started (once)
	// through more passes.
	addFile(t, src, "next.bin", 100_000)
	a.backupNow(id)
	setName := filepath.Base(setPack)
	waitFor(t, 90*time.Second, "the damaged set pack repaired on B", func() string {
		if got := sha256File(setPack); got != setName {
			return "the set pack on B hashes to " + got
		}
		return ""
	})
	waitFor(t, 60*time.Second, "the set's alerts cleared after the repair", func() string {
		if hookB.count("scrub_corrupt_their_data", "cleared", id) == 0 || hookA.count("scrub_corrupt_my_data", "cleared", id) == 0 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
	time.Sleep(8 * time.Second)
	for _, c := range []struct {
		h         *s2Webhook
		cond, rid string
		cleared   int
	}{{hookB, "scrub_corrupt_their_data", id, 1}, {hookA, "scrub_corrupt_my_data", id, 1}, {hookB, "scrub_corrupt_their_data", "default", 0}} {
		if n := c.h.count(c.cond, "started", c.rid); n != 1 {
			t.Errorf("%s started %d times for %s, want once: %s", c.cond, n, c.rid[:min(8, len(c.rid))], c.h.dump())
		}
		if n := c.h.count(c.cond, "cleared", c.rid); n != c.cleared {
			t.Errorf("%s cleared %d times for %s, want %d: %s", c.cond, n, c.rid[:min(8, len(c.rid))], c.cleared, c.h.dump())
		}
	}
	// The re-upload dropped the damaged copy the repair's delete had
	// moved to the hold (§21.4.6).
	if held := heldNames(b.repoDir(b.partner(a.name).ID), id); held[setName] != "" {
		t.Errorf("the damaged copy of %s is still held after the repair: %v", setName[:8], held)
	}
	if s := scrubOf(b.rawPartner(a.name), "their_data", id); s.Corrupt != 0 {
		t.Errorf("B still reports the repaired set as corrupt: %v", s.Raw)
	}
	if got, err := os.ReadFile(defPack); err != nil || string(got) != string(defBad) {
		t.Errorf("scrub changed or removed the damaged default pack (%v)", err)
	}
	a.setRestic(t, b.name, id).must(3*time.Minute, "check", "--read-data")
	// The message to the people names the way out and the set by id on B.
	for _, m := range hookB.all() {
		if m["condition"] == "scrub_corrupt_their_data" && m["repository"] == id {
			if msg, _ := m["message"].(string); strings.Contains(msg, "Scrubbed") {
				t.Errorf("B's alert names the label: %s", msg)
			}
		}
	}
	// Restoring the default pack's byte makes the next pass clean and
	// clears its alert once.
	os.WriteFile(defPack, flipBack(defBad), 0o600)
	waitFor(t, 60*time.Second, "the default repository's alert cleared after a clean pass", func() string {
		if hookB.count("scrub_corrupt_their_data", "cleared", "default") != 1 {
			return "B: " + hookB.dump()
		}
		return ""
	})
	def.must(2*time.Minute, "check", "--read-data")
}

// flipBack undoes flipByte.
func flipBack(b []byte) []byte {
	out := append([]byte(nil), b...)
	out[len(out)/2] ^= 0x5a
	return out
}
