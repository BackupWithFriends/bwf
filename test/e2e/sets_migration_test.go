package e2e

// An M5-era state file (schema 2) upgrades in place and its pairing keeps
// working (contracts §19.3.3, §19.15). The fixture in testdata/m5 was
// written by real M5 bwfd processes (commit 1a94230, built from a clean
// archive of that commit): two boxes paired through a loopback
// rendezvous, with a restic repository from A on B (password
// "m5-default-pw", the tree of genTree(size 60000, seed 5)). The keys in
// it are throwaway.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/state"
)

// copyTree copies a directory tree (files and directories only).
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// m5Box starts a box on a copy of the fixture directory fix ("a" or "b").
// The only edit to the v2 file is the pairing's rendezvous address (the
// recorded one was a loopback server of the capture run, long gone): it is
// pointed at this test's rendezvous. The patched file is returned.
func (w *world) m5Box(name, fix string, n int) (*box, []byte) {
	w.t.Helper()
	dir := w.t.TempDir()
	copyTree(w.t, filepath.Join("testdata", "m5", fix), dir)
	// The repository's empty type directories are not kept by git.
	for _, repo := range listing(filepath.Join(dir, "repos")) {
		for i := 0; i < 256; i++ {
			os.MkdirAll(filepath.Join(dir, "repos", repo, "data", hexByte(i)), 0o700)
		}
		for _, d := range []string{"index", "keys", "locks", "snapshots"} {
			os.MkdirAll(filepath.Join(dir, "repos", repo, d), 0o700)
		}
	}
	path := filepath.Join(dir, "state.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(raw, &st); err != nil {
		w.t.Fatal(err)
	}
	if v, _ := st["schema_version"].(float64); v != 2 {
		w.t.Fatalf("fixture %s is schema %v, want 2", fix, st["schema_version"])
	}
	for _, p := range st["pairings"].([]any) {
		p.(map[string]any)["rendezvous"] = w.rvAddr
	}
	patched, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(path, patched, 0o600); err != nil {
		w.t.Fatal(err)
	}
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		c.Timing = &tm
		c.DataDir = dir
	})
	b.dataDir = dir
	b.setManualEndpoint()
	return b, patched
}

func hexByte(i int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[i>>4], digits[i&15]})
}

// TestM5StateUpgrade: both boxes of the M5 fixture start on their v2
// state files. Each migrates to v3 and keeps state.json.v2.bak (0600, the
// bytes of the old file); the pairing, its ids and the bring-your-own
// restic repository keep working through the unchanged forwarder URL; and
// new sets can then be created and stored next to it.
func TestM5StateUpgrade(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a, aOld := w.m5Box("Alice's NAS", "a", 2)
	b, bOld := w.m5Box("Bob's Pi", "b", 3)
	pa := a.waitPartner(b.name, 90*time.Second, time.Time{})
	b.waitPartner(a.name, 90*time.Second, time.Time{})

	for _, c := range []struct {
		box *box
		old []byte
	}{{a, aOld}, {b, bOld}} {
		_, schema := c.box.recoveryOnDisk()
		if schema != state.SchemaVersion {
			t.Errorf("%s: state.json is schema %d after starting, want %d", c.box.name, schema, state.SchemaVersion)
		}
		bak := filepath.Join(c.box.dataDir, "state.json.v2.bak")
		got, err := os.ReadFile(bak)
		if err != nil {
			t.Errorf("%s: no state.json.v2.bak: %v", c.box.name, err)
			continue
		}
		if !bytes.Equal(got, c.old) {
			t.Errorf("%s: state.json.v2.bak is not the old file", c.box.name)
		}
		if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: state.json.v2.bak mode %v, want 0600", c.box.name, fi.Mode().Perm())
		}
		if rec, _ := c.box.recoveryOnDisk(); rec.HouseholdKey != "" {
			t.Errorf("%s: a migrated server already has a household key", c.box.name)
		}
		if st := c.box.mustAPI(http.MethodGet, "/v1/recovery", nil); st["initialized"] != false {
			t.Errorf("%s: recovery status %v, want not initialised", c.box.name, st)
		}
		if l, _ := c.box.mustAPI(http.MethodGet, "/v1/sets", nil)["sets"].([]any); l == nil || len(l) != 0 {
			t.Errorf("%s: sets = %v, want []", c.box.name, l)
		}
	}
	// Identity and pairing survived: same pairing id, key and quotas.
	var fixA struct {
		Pairings []struct {
			ID               string `json:"id"`
			PartnerPublicKey string `json:"partner_public_key"`
			Quota            uint64 `json:"quota_received_bytes"`
		} `json:"pairings"`
	}
	json.Unmarshal(aOld, &fixA)
	if pa.ID != fixA.Pairings[0].ID || pa.PublicKey != fixA.Pairings[0].PartnerPublicKey || pa.QuotaReceivedBytes != fixA.Pairings[0].Quota {
		t.Errorf("A's friend after the upgrade: %+v, fixture %+v", pa, fixA.Pairings[0])
	}

	// The M4 repository (default) on B works through A's forwarder, as
	// before: snapshots, listing a file, check.
	r := newRestic(t, pa.RepoURL, "m5-default-pw")
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshots of the M5 repository: %s", out)
	}
	if out := r.must(time.Minute, "ls", "latest"); !strings.Contains(out, "deep.txt") {
		t.Errorf("ls latest: %s", out)
	}
	r.must(2*time.Minute, "check")

	// Both sides' status show the old repository as "default".
	waitFor(t, 60*time.Second, "A's my_data shows the M5 repository", func() string {
		dv := view(a.rawPartner(b.name), "my_data")
		if len(dv.Repos) != 1 || !dv.Repos[0].Initialized || dv.Repos[0].LastSnapshot.IsZero() {
			return dump(dv.Raw)
		}
		return ""
	})

	// New: a set next to it works end to end.
	src := srcDir(t, 95)
	id := setID(t, a.createSet("Photos", []string{src}, b.name))
	rs := newRestic(t, setRepoURL(a.rawPartner(b.name), id), setPassword(t, a.householdKey(), id))
	rs.must(time.Minute, "init")
	rs.must(2*time.Minute, "backup", src)
	rs.restoreAndCompare(src)
	if _, err := os.Stat(filepath.Join(b.repoDir(b.partner(a.name).ID), "sets", id, "config")); err != nil {
		t.Errorf("the set is not on B under the old pairing's area: %v", err)
	}
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Errorf("the M5 repository changed when a set was added: %s", out)
	}

	// Restart: no second backup, still v3, the pairing reconnects.
	bakBefore, _ := os.ReadFile(filepath.Join(a.dataDir, "state.json.v2.bak"))
	port := a.status().Box.UDPPort
	a.stop()
	a.cfg.UDPPort = &port
	at := time.Now()
	a.start()
	a.waitPartner(b.name, 60*time.Second, at)
	if bakAfter, _ := os.ReadFile(filepath.Join(a.dataDir, "state.json.v2.bak")); !bytes.Equal(bakBefore, bakAfter) {
		t.Error("a second start rewrote state.json.v2.bak")
	}
	if _, schema := a.recoveryOnDisk(); schema != state.SchemaVersion {
		t.Errorf("schema %d after a restart, want %d", schema, state.SchemaVersion)
	}
}
