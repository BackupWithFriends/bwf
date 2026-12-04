package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStoragePolicy covers plan §8.1 and §9: a repository is append-only
// (restic's forget and forget --prune fail, as does a raw DELETE), and a
// write beyond the quota offered to the partner fails the way restic
// expects for a full repository while what was stored stays intact.
func TestStoragePolicy(t *testing.T) {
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

	src := filepath.Join(t.TempDir(), "src")
	genTree(t, src, 600_000, 21)
	r := newRestic(t, pAB.RepoURL, "pw")
	r.must(time.Minute, "init")
	r.must(time.Minute, "backup", src)
	snaps := r.must(time.Minute, "snapshots", "--json")
	idRe := strings.Index(snaps, `"short_id":"`)
	if idRe < 0 {
		t.Fatalf("snapshots --json: %s", snaps)
	}
	snapID := snaps[idRe+len(`"short_id":"`):][:8]

	// --- append-only: deletes are rejected ---
	for _, tc := range []struct {
		args     []string
		mustFail bool
	}{
		// restic 0.18.0 reports a refused snapshot delete
		// ("Remove(<snapshot/..>) failed: unexpected HTTP response (403):
		// 403 Forbidden", "unable to remove snapshot/..") but treats it as
		// a warning: plain forget exits 0. Its proof is the 403 in the
		// output and the snapshot still being there afterwards.
		{[]string{"forget", snapID}, false},
		// With --prune, restic goes on to prune and stops with "Fatal:
		// unexpected HTTP response (403)" when it cannot delete the old
		// index: a non-zero exit.
		{[]string{"forget", snapID, "--prune"}, true},
	} {
		args := tc.args
		out, err := r.run(time.Minute, args...)
		t.Logf("restic %s -> %v\n%s", strings.Join(args, " "), err, out)
		if tc.mustFail && err == nil {
			t.Errorf("restic %s succeeded on an append-only repository:\n%s", strings.Join(args, " "), out)
		}
		if !strings.Contains(out, "403") && !strings.Contains(strings.ToLower(out), "forbidden") {
			t.Errorf("restic %s: the output does not say 403/forbidden:\n%s", strings.Join(args, " "), out)
		}
		if out := r.must(time.Minute, "snapshots", "--json"); !strings.Contains(out, `"short_id":"`+snapID+`"`) {
			t.Fatalf("restic %s removed snapshot %s from an append-only repository:\n%s", strings.Join(args, " "), snapID, out)
		}
	}
	// Raw deletes of the config, made-up objects, and every real
	// snapshot, key and data pack. (The REST protocol names a data pack
	// /data/<id>; the <id[:2]>/ subdirectory exists only on disk.)
	pathsToDelete := []string{"/config", "/snapshots/" + strings.Repeat("0", 64), "/data/" + strings.Repeat("0", 64), "/keys/" + strings.Repeat("0", 64)}
	for _, typ := range []string{"snapshots", "keys", "data"} {
		filepath.WalkDir(filepath.Join(b.repoDir(pBA.ID), typ), func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				pathsToDelete = append(pathsToDelete, "/"+typ+"/"+d.Name())
			}
			return nil
		})
	}
	if len(pathsToDelete) < 7 {
		t.Fatalf("expected a snapshot, a key and a data pack on B, got %v", pathsToDelete)
	}
	for _, p := range pathsToDelete {
		resp, err := rawHTTP(netDial, fwd, "DELETE", p, nil, 10*time.Second)
		if err != nil || resp.Status != http.StatusForbidden {
			t.Errorf("DELETE %s = %+v, %v; want 403", p, resp, err)
		}
	}
	if out := r.must(time.Minute, "snapshots"); !strings.Contains(out, "1 snapshots") {
		t.Fatalf("snapshot gone after rejected deletes: %s", out)
	}
	r.restoreAndCompare(src)

	// --- quota ---
	// A raw upload larger than the whole quota is refused at once. It is
	// a valid object (named after its SHA-256), so without the quota it
	// would be stored.
	big := make([]byte, quota+1)
	bigSum := sha256.Sum256(big)
	resp, err := rawHTTP(netDial, fwd, "POST", "/data/"+hex.EncodeToString(bigSum[:]), big, 30*time.Second)
	if err != nil || resp.Status != http.StatusInsufficientStorage {
		t.Errorf("oversized POST /data = %+v, %v; want 507 Insufficient Storage", resp, err)
	}
	used := dirSize(t, b.repoDir(pBA.ID))

	// restic backing up 3 MB of random data into the remaining space
	// fails with the full-repository error. (restic retries a 507 with
	// back-off for minutes, so we stop it once the error has shown.)
	srcBig := filepath.Join(t.TempDir(), "big")
	genTree(t, srcBig, 3_000_000, 22)
	out, err := r.run(25*time.Second, "backup", srcBig)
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
