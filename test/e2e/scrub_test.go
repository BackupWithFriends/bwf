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
// however many more passes run, and the file is left in place, untouched
// (report only; the append-only mirror cannot replace it either).
func TestScrubCorruption(t *testing.T) {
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
	setBad := flipByte(t, setPack)
	defBad := flipByte(t, defPack)

	waitFor(t, 90*time.Second, "the corruption in both views", func() string {
		for _, c := range []struct {
			v    map[string]any
			side string
			rid  string
		}{{b.rawPartner(a.name), "their_data", id}, {a.rawPartner(b.name), "my_data", id}, {b.rawPartner(a.name), "their_data", "default"}} {
			if s := scrubOf(c.v, c.side, c.rid); s.Corrupt < 1 {
				return c.side + "/" + c.rid + ": " + dump(s.Raw)
			}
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
	// More passes, and another backup (whose mirror round meets the
	// damaged file on B): still one alert each, nothing cleared, nothing
	// deleted or rewritten.
	addFile(t, src, "next.bin", 100_000)
	a.backupNow(id)
	time.Sleep(8 * time.Second)
	for _, c := range []struct {
		h         *s2Webhook
		cond, rid string
	}{{hookB, "scrub_corrupt_their_data", id}, {hookA, "scrub_corrupt_my_data", id}, {hookB, "scrub_corrupt_their_data", "default"}} {
		if n := c.h.count(c.cond, "started", c.rid); n != 1 {
			t.Errorf("%s started %d times for %s, want once: %s", c.cond, n, c.rid[:min(8, len(c.rid))], c.h.dump())
		}
		if n := c.h.count(c.cond, "cleared", c.rid); n != 0 {
			t.Errorf("%s cleared while the file is still damaged", c.cond)
		}
	}
	if got, err := os.ReadFile(setPack); err != nil || string(got) != string(setBad) {
		t.Errorf("scrub or the mirror changed or removed the damaged set pack (%v)", err)
	}
	if got, err := os.ReadFile(defPack); err != nil || string(got) != string(defBad) {
		t.Errorf("scrub changed or removed the damaged default pack (%v)", err)
	}
	// The message to the people names the way out and the set by id on B.
	for _, m := range hookB.all() {
		if m["condition"] == "scrub_corrupt_their_data" && m["repository"] == id {
			if msg, _ := m["message"].(string); strings.Contains(msg, "Scrubbed") {
				t.Errorf("B's alert names the label: %s", msg)
			}
		}
	}
	// Restoring the byte makes the next pass clean and clears both alerts.
	os.WriteFile(setPack, flipBack(setBad), 0o600)
	waitFor(t, 60*time.Second, "the alert cleared after a clean pass", func() string {
		if hookB.count("scrub_corrupt_their_data", "cleared", id) != 1 || hookA.count("scrub_corrupt_my_data", "cleared", id) != 1 {
			return "A: " + hookA.dump() + " B: " + hookB.dump()
		}
		return ""
	})
}

// flipBack undoes flipByte.
func flipBack(b []byte) []byte {
	out := append([]byte(nil), b...)
	out[len(out)/2] ^= 0x5a
	return out
}
