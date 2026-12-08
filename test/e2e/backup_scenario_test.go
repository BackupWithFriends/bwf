package e2e

// Scenario A of M5b slice 2 (contracts §19.9, §19.10): two paired boxes,
// A backs a folder up with its own restic, and the repository is mirrored
// to B over the tunnel.

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestBackupScenarioA: A creates a set over a temporary folder with B as
// its destination and runs it (with `bwf set run`). The local repository
// holds a snapshot; the mirror on B appears, object for object; `restic
// check --read-data` against B's copy, through A's forwarder with the
// derived password, passes; status on both sides shows the set, and only
// A's side knows the label (checked on the wire, on B's disk, in B's log
// and in B's local answers). A second backup of an unchanged folder is
// cheap on the wire (no re-upload of what B already has), and no mirror
// round reports local corruption.
func TestBackupScenarioA(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	recA, recB := &recorder{}, &recorder{}
	a := w.startS2Box("alice-nas", 2, recA)
	b := w.startS2Box("bob-pi", 3, recB)
	w.pair(a, b, 500_000_000, 500_000_000)
	hook := newS2Webhook(t)
	a.alertsOn(hook, nil)

	label := "bwf-canary-" + randHex(8)
	src := filepath.Join(t.TempDir(), "photos")
	genTree(t, src, 1_500_000, 7)
	set := a.createSet(label, []string{src}, b.name)
	id := setID(t, set)

	// Run it now, with the CLI of the task text (`bwf set run SET`).
	if out, errOut, code := a.cli("", "set", "run", label); code != 0 {
		t.Fatalf("bwf set run %q: exit %d\n%s\n%s", label, code, out, errOut)
	}
	run := a.waitBackupAfter(id, time.Time{}, 2*time.Minute)
	if run.Snapshots < 1 || run.SizeBytes == 0 || run.LastError != "" {
		t.Fatalf("after the first run: %v", run.Raw)
	}

	// The local repository: restic's layout under <data>/sets/<id>/repo,
	// opened with the derived password.
	local := a.localRestic(t, id)
	snaps := snapshotsJSON(t, local)
	if len(snaps) < 1 {
		t.Fatalf("the local repository has no snapshot")
	}
	tags, _ := snaps[len(snaps)-1]["tags"].([]any)
	var gotTags []string
	for _, x := range tags {
		gotTags = append(gotTags, x.(string))
	}
	wantLabelTag := "bwf-label:" + base64.RawURLEncoding.EncodeToString([]byte(label))
	if !slices.Contains(gotTags, "bwf-set") || !slices.Contains(gotTags, wantLabelTag) {
		t.Errorf("snapshot tags = %v, want bwf-set and %s (§19.9)", gotTags, wantLabelTag)
	}
	if h, _ := snaps[len(snaps)-1]["hostname"].(string); h != "bwf" {
		t.Errorf("snapshot host = %q, want the fixed host bwf (§19.9)", h)
	}

	// The mirror on B, object for object, then restic's own opinion.
	remote := remoteSet(b, a.name, id)
	a.waitMirrored(id, remote, 90*time.Second)
	if miss := missingFrom(objectNames(a.localRepo(id)), objectNames(remote)); len(miss) > 0 {
		t.Fatalf("objects missing on B: %v", miss)
	}
	mirror := a.setRestic(t, b.name, id)
	mirror.must(3*time.Minute, "check", "--read-data")
	if n := len(snapshotsJSON(t, mirror)); n < 1 {
		t.Errorf("the mirror has %d snapshots", n)
	}
	// The same password opens both, and restic reads the label from the
	// mirror too (recovery, §19.10).
	mt, _ := snapshotsJSON(t, mirror)[0]["tags"].([]any)
	if !slices.Contains(mt, any(wantLabelTag)) {
		t.Errorf("the mirror's snapshot tags = %v, want %s", mt, wantLabelTag)
	}

	// Status on A: the set with its run and the destination's mirror state.
	waitFor(t, 30*time.Second, "A's per-destination mirror state", func() string {
		d := destOf(a.getSet(id), a.partner(b.name).ID, b.name)
		if d == nil {
			return "no destination entry"
		}
		if mirrorTime(d, "last_complete_at").IsZero() || mirrorTime(d, "newest_snapshot_mirrored_at").IsZero() {
			return "mirror state of the destination: " + dump(d)
		}
		if n, ok := mirrorNum(d, "files_behind"); !ok || n != 0 {
			return "files_behind: " + dump(d)
		}
		if n, ok := mirrorNum(d, "bytes_behind"); !ok || n != 0 {
			return "bytes_behind: " + dump(d)
		}
		return ""
	})
	statusA := a.apiGetText("/v1/status")
	if !strings.Contains(statusA, id) || !strings.Contains(statusA, label) {
		t.Errorf("A's status does not show the set (id and label)")
	}
	cliStatus := a.mustCLI("", "status")
	if !strings.Contains(cliStatus, label) {
		t.Errorf("`bwf status` has no per-set line with the label:\n%s", cliStatus)
	}
	if show := a.mustCLI("", "set", "show", label); !strings.Contains(show, "bob-pi") || !regexp.MustCompile(`(?i)last.*(success|backup)|snapshots`).MatchString(show) {
		t.Errorf("`bwf set show` lacks the run or the destination:\n%s", show)
	}
	// ... and on B: the set's id, initialised, with a snapshot time, and
	// no label field.
	waitFor(t, 30*time.Second, "B's view of the set", func() string {
		pb := b.rawPartner(a.name)
		for _, e := range view(pb, "their_data").Raw.(map[string]any)["repositories"].([]any) {
			em := e.(map[string]any)
			if em["id"] == id {
				r := parseRepo(em)
				if !r.Initialized || r.LastSnapshot.IsZero() || r.Used == 0 {
					return "entry " + dump(em)
				}
				return ""
			}
		}
		return "B's partner view has no repository " + id
	})
	// A's view of B's copy (my_data) shows it too, with the label.
	waitFor(t, 30*time.Second, "A's my_data entry of the set", func() string {
		pa := a.rawPartner(b.name)
		for _, e := range view(pa, "my_data").Raw.(map[string]any)["repositories"].([]any) {
			em := e.(map[string]any)
			if em["id"] == id {
				if em["label"] != label || parseRepo(em).LastSnapshot.IsZero() || em["missing"] == true {
					return "entry " + dump(em)
				}
				return ""
			}
		}
		return "no entry"
	})

	// Bandwidth: a run on an unchanged folder adds a snapshot and an
	// index at most. What A writes into the tunnel stays far below the
	// repository's size (status polls and pings are a few KB).
	time.Sleep(3 * time.Second) // let the status polls settle
	before := len(recA.bytes())
	a.backupNow(id)
	a.waitMirrored(id, remote, 90*time.Second)
	time.Sleep(2 * time.Second)
	sent := len(recA.bytes()) - before
	if repo := int(dirSize(t, remote)); sent > repo/3 {
		t.Errorf("a run on an unchanged folder wrote %d bytes into the tunnel, the mirror holds %d: the round re-uploads what B has", sent, repo)
	}

	// Mirror rounds during a local backup must not find "corruption"
	// (restic's in-progress files, §19.10).
	addFile(t, src, "more.bin", 800_000)
	a.backupNow(id)
	a.waitMirrored(id, remote, 90*time.Second)
	mirror.must(3*time.Minute, "check")
	if n := hook.count("local_corrupt", "started", ""); n != 0 {
		t.Errorf("%d local_corrupt alerts in a clean run: %s", n, hook.dump())
	}
	if anyContains(a.eventsText(), "corrupt") {
		t.Errorf("A's events talk of corruption in a clean run:\n%s", a.eventsText())
	}

	// Labels are on A only (plan §4, §19.8): the wire, B's disk, B's log
	// and B's local answers.
	forms := canaryForms(label)
	var hits []string
	hits = append(hits, leaks(forms, "bytes A wrote into the tunnel", recA.bytes())...)
	hits = append(hits, leaks(forms, "bytes B wrote into the tunnel", recB.bytes())...)
	hits = append(hits, treeContains(t, b.dataDir, forms)...)
	hits = append(hits, leaks(forms, "B's log lines", []byte(logLinesOf(w, "bob-pi")))...)
	for _, path := range []string{"/v1/status", "/v1/partners/alice-nas", "/v1/events", "/v1/alerts", "/v1/settings"} {
		hits = append(hits, leaks(forms, "B's GET "+path, []byte(b.apiGetText(path)))...)
	}
	bStatus := b.mustCLI("", "status")
	hits = append(hits, leaks(forms, "`bwf status` on B", []byte(bStatus))...)
	if len(hits) > 0 {
		t.Errorf("the label leaked to B: %v", hits)
	}
	// The mirror holds only restic object names (and its config).
	filepath.WalkDir(remote, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			rel, _ := filepath.Rel(remote, p)
			if rel != "config" && !objectName.MatchString(d.Name()) {
				t.Errorf("B holds %q, not a restic object name (§19.10)", rel)
			}
		}
		return nil
	})
	if out := a.mustCLI("", "set", "list"); !strings.Contains(out, label) {
		t.Errorf("bwf set list lacks the label:\n%s", out)
	}
}
