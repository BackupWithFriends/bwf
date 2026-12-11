package e2e

// A device backing up to its box (contracts §24.7, §24.9, §24.19.2 items
// 1, 2 and 6): the device's restic writes the device set over the tunnel,
// the box mirrors it to a friend, the files come back byte for byte, the
// data directory is never backed up, the set password is never stored on
// the laptop, and a backup requested while the box is away waits for it.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// TestDeviceBackupMirrorRestore: enrol, choose a folder with `bwf backup
// edit`, `bwf backup now --wait`; the box's set has the snapshot (with the
// device's tags) and the box's device list shows the backup; the friend
// gets the set (ids only) and it passes `restic check`; `bwf snapshots`,
// `bwf ls` and `bwf restore` on the device give the files back byte for
// byte, whole and as a single file; a second backup adds a snapshot and
// the history shows both; and the set password appears nowhere on the
// laptop, in a log or in any answer.
func TestDeviceBackupMirrorRestore(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	b := w.startHome("box-b", 3, nil)
	w.pair(a, b, 500_000_000, 500_000_000)
	d := w.startDevice("device-1", false, nil)
	// Every friend, asked for: a new device's set is home only by default
	// (contracts §25.3).
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"all_friends": true})
	setID := deviceSetID(t, dev)

	// No folders yet: the status says so, and no run starts.
	if warn := dump(d.deviceSelf()["warnings"]); !strings.Contains(warn, "no_sources") {
		t.Errorf("a client without folders shows no no_sources warning: %s", warn)
	}

	src := srcDir(t, 21)
	d.mustCLI("", "backup", "edit", "--source", src)
	d.mustCLI("", "backup", "now", "--wait")

	// The box's side of the run.
	set := a.getSet(setID)
	r := runOf(set)
	if r.Snapshots != 1 || r.LastSuccessAt.IsZero() || r.LastError != "" {
		t.Fatalf("the server's set after one backup: run = %v", r.Raw)
	}
	if jstr(set, "source") != "device" || jstr(set, "device") != "Client A" {
		t.Errorf("the set does not say it is backed up by Client A: %v", set)
	}
	dv := a.device("Client A")
	if jtime(dv, "last_backup_at").IsZero() || jtime(dv, "last_snapshot_arrived_at").IsZero() || asUint(dv["size_bytes"]) == 0 {
		t.Errorf("the client list lacks last backup, arrival time or size: %v", dv)
	}
	if rs, _ := dv["runs"].([]any); len(rs) != 1 {
		t.Errorf("client runs = %v, want one", rs)
	} else if res := jstr(rs[0], "result"); res != "ok" && res != "warning" {
		t.Errorf("the client's run result is %q", res)
	}
	if out := a.mustCLI("", "client", "list"); !strings.Contains(out, "Client A") {
		t.Errorf("bwf client list does not show the client:\n%s", out)
	}
	// What is in the repository: one snapshot, written by the device's
	// restic with the tags of §24.9.2 and the fixed host name.
	snaps := snapshotsJSON(t, a.localRestic(t, setID))
	if len(snaps) != 1 {
		t.Fatalf("the repository has %d snapshots, want 1", len(snaps))
	}
	tags := dump(snaps[0]["tags"])
	for _, want := range []string{"bwf-set", "bwf-device", "bwf-label:"} {
		if !strings.Contains(tags, want) {
			t.Errorf("snapshot tags %s lack %q", tags, want)
		}
	}
	if h, _ := snaps[0]["hostname"].(string); h != "bwf-device" {
		t.Errorf("the snapshot's host is %q, want the fixed bwf-device (the client's host name never enters the repository)", h)
	}

	// Mirrored to the friend, by id only.
	remB := remoteSet(b, a.name, setID)
	a.waitMirrored(setID, remB, 120*time.Second)
	rb := a.setRestic(t, b.name, setID)
	rb.must(3*time.Minute, "check")
	rb.restoreAndCompare(src)
	if hits := treeContains(t, b.dataDir, canaryForms("Client A")); len(hits) > 0 {
		t.Errorf("the friend's disk knows the client's name: %v", hits)
	}
	if hits := leaks(canaryForms("Client A"), "the friend's status", []byte(dump(b.mustAPI("GET", "/v1/status", nil)))); len(hits) > 0 {
		t.Errorf("the friend's status knows the client's name: %v", hits)
	}

	// Snapshots, browsing and restore on the device.
	var sl struct {
		From      string `json:"from"`
		Snapshots []struct {
			ID string `json:"id"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal([]byte(d.mustCLI("", "snapshots", "--json")), &sl); err != nil || len(sl.Snapshots) != 1 {
		t.Fatalf("bwf snapshots --json: %v %+v", err, sl)
	}
	snapID := sl.Snapshots[0].ID
	entries, _ := os.ReadDir(src)
	if len(entries) == 0 {
		t.Fatal("the source has no entries")
	}
	if out := d.mustCLI("", "ls", snapID, src); !strings.Contains(out, entries[0].Name()) {
		t.Errorf("bwf ls %s %s does not list %s:\n%s", snapID, src, entries[0].Name(), out)
	}
	whole := filepath.Join(t.TempDir(), "restored")
	d.mustCLI("", "restore", "--snapshot", snapID, "--target", whole, "--wait")
	compareTrees(t, src, filepath.Join(whole, filepath.Base(src)))
	// One file only.
	var oneFile string
	filepath.WalkDir(src, func(p string, de os.DirEntry, err error) error {
		if err == nil && oneFile == "" && de.Type().IsRegular() {
			if fi, _ := de.Info(); fi != nil && fi.Size() > 0 {
				oneFile = p
			}
		}
		return nil
	})
	part := filepath.Join(t.TempDir(), "one")
	d.mustCLI("", "restore", "--target", part, "--include", oneFile, "--wait")
	want, _ := os.ReadFile(oneFile)
	if got, err := os.ReadFile(filepath.Join(part, filepath.Base(src), strings.TrimPrefix(oneFile, src))); err != nil || string(got) != string(want) {
		t.Errorf("restoring one file: %v (%d vs %d bytes)", err, len(got), len(want))
	}
	// A destination that is not empty is refused (§19.10, §19.12 rules):
	// whole now holds the restored folder.
	if _, _, code := d.cli("", "restore", "--target", whole, "--wait"); code == 0 {
		t.Errorf("a restore into a directory that already has files succeeded")
	}

	// A second backup: a new snapshot, and the history shows both.
	addFile(t, src, "later.bin", 50_000)
	d.mustCLI("", "backup", "now", "--wait")
	if n := len(snapshotsJSON(t, a.localRestic(t, setID))); n != 2 {
		t.Errorf("after a second backup the repository has %d snapshots, want 2", n)
	}
	var hist struct {
		Runs []map[string]any `json:"runs"`
	}
	if err := json.Unmarshal([]byte(d.mustCLI("", "backup", "history", "--json")), &hist); err != nil || len(hist.Runs) < 2 {
		t.Errorf("bwf backup history --json: %v %v", err, hist.Runs)
	} else if !jtime(hist.Runs[0], "started_at").After(jtime(hist.Runs[1], "started_at")) {
		t.Errorf("history is not newest first: %v", hist.Runs)
	}
	a.waitMirrored(setID, remB, 120*time.Second)

	// The set password is on the box (and in the friend's reach only through
	// the household key); on the laptop it never is (§24.9.1: it is received
	// for each run and kept in memory).
	pw := setPassword(t, a.householdKey(), setID)
	forms := canaryForms(pw)
	if hits := treeContains(t, d.dataDir, forms); len(hits) > 0 {
		t.Errorf("the set password is on the client's disk: %v", hits)
	}
	if hits := leaks(forms, "the logs", []byte(w.logs.String())); len(hits) > 0 {
		t.Errorf("the set password is logged: %v", hits)
	}
	for _, p := range []string{"/v1/device", "/v1/status", "/v1/events", "/v1/device/history", "/v1/device/snapshots"} {
		if _, text := d.apiText(http.MethodGet, p, nil); len(leaks(forms, p, []byte(text))) > 0 {
			t.Errorf("the client's %s answer holds the set password", p)
		}
	}
	for _, p := range []string{"/v1/devices", "/v1/status", "/v1/events", "/v1/sets/" + setID} {
		if _, text := a.apiText(http.MethodGet, p, nil); len(leaks(forms, p, []byte(text))) > 0 {
			t.Errorf("the server's %s answer holds the set password", p)
		}
	}
	// The password must also not be in restic's argv or environment while
	// it runs, but that is a process-level fact checked by the unit tests;
	// here the process list of this test's children has none.
	for _, pr := range resticChildren() {
		if strings.Contains(strings.Join(pr.Argv, " "), pw) {
			t.Errorf("restic runs with the password in argv: %v", pr.Argv)
		}
	}
}

// TestDeviceBackupWaitsForBox: a backup that is asked for while the box is
// away is "waiting" (202), and runs as soon as the box is back.
func TestDeviceBackupWaitsForBox(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	d := w.startDevice("device-1", false, nil)
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"home_only": true})
	setID := deviceSetID(t, dev)
	src := srcDir(t, 22)
	d.setDeviceSources(src)
	d.deviceBackup(2 * time.Minute)

	port := a.status().Box.UDPPort
	a.stop()
	waitFor(t, 60*time.Second, "the client to notice the server is gone", func() string {
		if c := jstr(d.deviceSelf(), "box", "connection"); c == "connected" {
			return "server connection " + c
		}
		return ""
	})
	prev := jtime(d.deviceRun(), "last_success_at")
	addFile(t, src, "while-away.bin", 20_000)
	if code := d.startDeviceRun(); code != http.StatusAccepted {
		t.Errorf("POST /v1/device/run with the server away = %d, want 202 waiting", code)
	}
	if st := jstr(d.deviceRun(), "state"); st != "waiting" {
		t.Errorf("run state with the server away = %q, want waiting", st)
	}
	a.cfg.UDPPort = &port
	a.start()
	waitFor(t, 120*time.Second, "the waiting backup to run once the server is back", func() string {
		run := d.deviceRun()
		if !jtime(run, "last_success_at").After(prev) {
			return "run = " + dump(run)
		}
		return ""
	})
	if n := runOf(a.getSet(setID)).Snapshots; n != 2 {
		t.Errorf("the server's set has %d snapshots, want 2", n)
	}
}

// TestDeviceBackupSettings: the schedule defaults (§24.9.3), the checks on
// folders, "back up now" while paused, and that the data directory is
// never backed up even when its parent is a source.
func TestDeviceBackupSettings(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startHome("box-a", 2, nil)
	holder := t.TempDir()
	d := w.startDevice("device-1", false, func(c *daemon.Config) { c.DataDir = filepath.Join(holder, "bwf-data") })
	d.dataDir = d.cfg.DataDir
	dev := enrolDevice(t, a, d, "Client A", map[string]any{"home_only": true})
	setID := deviceSetID(t, dev)

	// Folder checks (§24.9.3): relative, missing and the data directory.
	for name, p := range map[string]string{"relative": "some/dir", "missing": filepath.Join(holder, "nowhere"), "the data directory": d.dataDir} {
		if c, m := d.call(http.MethodPut, "/v1/device", map[string]any{"sources": []string{p}}); c/100 != 4 {
			t.Errorf("a %s source = %d %v, want 4xx", name, c, m)
		}
	}
	// Defaults: every 24 h, at a minute between 10:00 and 15:59, jitter 1 h.
	user := filepath.Join(holder, "documents")
	genTree(t, user, 100_000, 23)
	self := d.setDeviceSources(holder)
	sch, _ := self["schedule"].(map[string]any)
	if asInt(sch["interval_s"]) != 86400 || asInt(sch["jitter_s"]) != 3600 {
		t.Errorf("default schedule = %v, want every 24 h with 1 h jitter", sch)
	}
	if at, _ := sch["at"].(string); !regexp.MustCompile(`^1[0-5]:[0-5]\d$`).MatchString(at) || at < "10:00" || at > "15:59" {
		t.Errorf("default start time %q is not between 10:00 and 15:59", at)
	}
	if next := jtime(self, "run", "next_run_at"); next.IsZero() || time.Until(next) > 26*time.Hour || time.Until(next) < -time.Minute {
		t.Errorf("next_run_at = %v", next)
	}

	// Pause, and back up now anyway.
	d.mustAPI(http.MethodPut, "/v1/device", map[string]any{"paused": true})
	if st := jstr(d.deviceRun(), "state"); st != "paused" {
		t.Errorf("a paused client's run state is %q", st)
	}
	run := d.deviceBackup(2 * time.Minute)
	if jtime(run, "last_success_at").IsZero() {
		t.Errorf("back up now did not run while paused: %v", run)
	}

	// The data directory (the device's WireGuard key and device secret) is
	// not in the snapshot although its parent is a source.
	out := a.localRestic(t, setID).must(2*time.Minute, "ls", "latest")
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), d.dataDir) {
			t.Errorf("the snapshot holds %q, from the client's data directory", line)
		}
	}
	if !strings.Contains(out, user) {
		t.Errorf("the snapshot lacks the user's folder %s:\n%s", user, out)
	}
}
