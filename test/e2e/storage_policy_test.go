package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStoragePolicy covers plan §8.1 and §9 as amended by contracts §21
// (owner-approved delayed deletion, §21.4.2): a partner's delete of a
// restic object succeeds for restic but moves the object into the
// holding area (it still counts against the quota), a delete of the
// config is always refused, and a write beyond the quota offered to the
// partner fails the way restic expects for a full repository while what
// was stored stays intact.
func TestStoragePolicy(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startStorageBox("Alice's NAS", 2)
	b := w.startStorageBox("Bob's Pi", 3)
	const quota = 2_000_000 // what B stores for A
	_, pAB := w.pair(b, a, quota, 500_000_000)
	pBA := b.partner(a.name)
	if pBA.QuotaOfferedBytes != quota || pAB.QuotaReceivedBytes != quota {
		t.Fatalf("quotas: B offers %d, A sees %d", pBA.QuotaOfferedBytes, pAB.QuotaReceivedBytes)
	}
	fwd := strings.TrimPrefix(strings.TrimSuffix(pAB.RepoURL, "/"), "rest:http://")
	area := b.repoDir(pBA.ID)

	src := filepath.Join(t.TempDir(), "src")
	genTree(t, src, 600_000, 21)
	r := newRestic(t, pAB.RepoURL, "pw")
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)
	shortIDs := func() []string {
		var ids []string
		out := r.must(time.Minute, "snapshots", "--json")
		for rest := out; ; {
			i := strings.Index(rest, `"short_id":"`)
			if i < 0 {
				return ids
			}
			rest = rest[i+len(`"short_id":"`):]
			ids = append(ids, rest[:8])
		}
	}
	first := shortIDs()
	if len(first) != 1 {
		t.Fatalf("snapshots after the first backup: %v", first)
	}
	snapID := first[0]
	// A second snapshot of the same tree (restic 0.18 makes one even when
	// nothing changed), so one can be forgotten and one stays to restore.
	r.must(time.Minute, "backup", src)
	if ids := shortIDs(); len(ids) != 2 {
		t.Fatalf("snapshots after the second backup: %v", ids)
	}
	servedBefore := objectNames(area)
	usedBeforeForget := b.partner(a.name).StorageUsedBytes
	if usedBeforeForget == 0 {
		t.Fatalf("B counts no bytes for A after two backups")
	}

	// --- a delete goes to the hold (§21.4.2) ---
	// restic forget succeeds without any refusal, the snapshot is gone
	// from restic's view, and its file sits in the holding area, still on
	// B's disk.
	out, err := r.run(time.Minute, "forget", snapID)
	t.Logf("restic forget %s -> %v\n%s", snapID, err, out)
	if err != nil {
		t.Fatalf("restic forget %s failed: %v\n%s", snapID, err, out)
	}
	if strings.Contains(out, "403") || strings.Contains(strings.ToLower(out), "forbidden") || strings.Contains(out, "unable to remove") {
		t.Errorf("restic forget %s reports a refused delete:\n%s", snapID, out)
	}
	if ids := shortIDs(); len(ids) != 1 || ids[0] == snapID {
		t.Fatalf("snapshots after forgetting %s: %v, want only the second one", snapID, ids)
	}
	servedAfter := objectNames(area)
	gone := removedData(servedBefore, servedAfter)
	held := heldNames(area, "default")
	if len(gone) != 1 {
		t.Fatalf("forget removed %d objects from the served tree, want 1 snapshot: %v", len(gone), gone)
	}
	for n, rel := range gone {
		if !strings.HasPrefix(rel, "snapshots") {
			t.Errorf("forget removed %s from the served tree, want only a snapshot", rel)
		}
		hrel, ok := held[n]
		if !ok {
			t.Fatalf("forgotten snapshot %s is not in the holding area (held: %v)", n, held)
		}
		if got := sha256File(filepath.Join(area, ".bwf-hold", "default", hrel)); got != n {
			t.Errorf("held snapshot %s hashes to %s", n, got)
		}
	}
	if len(held) != 1 {
		t.Errorf("holding area has %d objects, want the 1 forgotten snapshot: %v", len(held), held)
	}
	// A held file still counts against the quota (§21.4.5): restic's
	// forget wrote nothing new besides its lock, which it removed again.
	if got := b.partner(a.name).StorageUsedBytes; got != usedBeforeForget {
		t.Errorf("B counts %d bytes for A after the forget, %d before: the held snapshot must still count", got, usedBeforeForget)
	}

	// Raw deletes. The config is always refused and stays byte for byte;
	// made-up objects (not served) answer 200 and change nothing, as
	// rest-server does (restic retries deletes).
	cfgPath := filepath.Join(area, "config")
	cfgBefore := sha256File(cfgPath)
	if cfgBefore == "" {
		t.Fatalf("no config on B at %s", cfgPath)
	}
	resp, err := rawHTTP(netDial, fwd, "DELETE", "/config", nil, 10*time.Second)
	if err != nil || resp.Status != http.StatusForbidden {
		t.Errorf("DELETE /config = %+v, %v; want 403", resp, err)
	}
	if got := sha256File(cfgPath); got != cfgBefore {
		t.Errorf("config changed after a refused delete: %q, was %q", got, cfgBefore)
	}
	for _, p := range []string{"/snapshots/" + strings.Repeat("0", 64), "/data/" + strings.Repeat("0", 64), "/keys/" + strings.Repeat("0", 64), "/index/" + strings.Repeat("0", 64)} {
		resp, err := rawHTTP(netDial, fwd, "DELETE", p, nil, 10*time.Second)
		if err != nil || resp.Status != http.StatusOK {
			t.Errorf("DELETE %s (not stored) = %+v, %v; want 200", p, resp, err)
		}
	}
	if got := heldNames(area, "default"); len(got) != 1 {
		t.Errorf("holding area after deletes of absent objects: %v, want only the forgotten snapshot", got)
	}
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshots after the deletes: %s", out)
	}
	r.must(2*time.Minute, "check")
	r.restoreAndCompare(src)

	// --- quota ---
	// A raw upload larger than the whole quota is refused at once. It is
	// a valid object (named after its SHA-256), so without the quota it
	// would be stored.
	big := make([]byte, quota+1)
	bigSum := sha256.Sum256(big)
	resp, err = rawHTTP(netDial, fwd, "POST", "/data/"+hex.EncodeToString(bigSum[:]), big, 30*time.Second)
	if err != nil || resp.Status != http.StatusInsufficientStorage {
		t.Errorf("oversized POST /data = %+v, %v; want 507 Insufficient Storage", resp, err)
	}
	used := dirSize(t, b.repoDir(pBA.ID))

	// restic backing up 3 MB of random data into the remaining space
	// fails with the full-repository error. (restic retries a 507 with
	// back-off for minutes, so we stop it once the error has shown.)
	srcBig := filepath.Join(t.TempDir(), "big")
	genTree(t, srcBig, 3_000_000, 22)
	out, err = r.run(25*time.Second, "backup", srcBig)
	if err == nil {
		t.Fatalf("a backup beyond the quota succeeded:\n%s", out)
	}
	t.Logf("restic backup over quota -> %v\n%s", err, out)
	if !strings.Contains(out, "507") && !strings.Contains(strings.ToLower(out), "insufficient storage") {
		t.Errorf("restic's error does not name 507 Insufficient Storage:\n%s", out)
	}
	if n := dirSize(t, b.repoDir(pBA.ID)); n > quota {
		t.Errorf("repository holds %d bytes, over the quota %d (was %d)", n, quota, used)
	}

	// The repository is still readable and the earlier backup restores.
	// (The killed backup left its lock; remove it.)
	r.must(time.Minute, "unlock", "--remove-all")
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshots after the quota failure: %s", out)
	}
	r.restoreAndCompare(src)
	r.must(2*time.Minute, "check", "--read-data")

	// The count and the quota survive a restart of the storing box (the
	// count is rebuilt by a walk at start).
	usedBefore := b.partner(a.name).StorageUsedBytes
	if usedBefore == 0 || usedBefore > quota {
		t.Fatalf("B counts %d bytes for A (quota %d)", usedBefore, quota)
	}
	port := b.status().Box.UDPPort
	b.stop()
	restart := time.Now()
	b.cfg.UDPPort = &port
	b.start()
	if got := b.waitPartner(a.name, 60*time.Second, restart).StorageUsedBytes; got != usedBefore {
		t.Errorf("B counts %d bytes for A after a restart, %d before", got, usedBefore)
	}
	a.waitPartner(b.name, 60*time.Second, restart)
	fill := make([]byte, quota-usedBefore+1)
	fillSum := sha256.Sum256(fill)
	resp, err = rawHTTP(netDial, fwd, "POST", "/data/"+hex.EncodeToString(fillSum[:]), fill, 30*time.Second)
	if err != nil || resp.Status != http.StatusInsufficientStorage {
		t.Errorf("after a restart, an upload one byte over the quota = %+v, %v; want 507", resp, err)
	}
}
