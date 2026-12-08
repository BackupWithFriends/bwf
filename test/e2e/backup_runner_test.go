package e2e

// The restic runner on its own (contracts §19.9): restic missing or too
// old, one operation at a time, cancellation on shutdown, and the
// backup_old alert.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBackupResticMissing: without a usable restic bwfd still runs (it is
// not fatal), box-run sets show the reason in run.last_error and an
// "unavailable" state, status carries a restic warning and an event of
// kind restic is recorded. A restic older than 0.18.0 is the same,
// with the version in the message. Mirroring and storage need no restic.
func TestBackupResticMissing(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	fakeDir := t.TempDir()
	fake := filepath.Join(fakeDir, "restic")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'restic 0.15.2 compiled with go1.20.1 on linux/amd64'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, bin, want string
	}{
		{"missing", filepath.Join(empty, "no-such-restic"), `(?i)(not found|no such|cannot find|missing|not installed|cannot run)`},
		{"too old", fake, `(?i)0\.15\.2.*too old.*0\.18\.0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The daemon is pointed at the bad binary through
			// daemon.Config.ResticPath (bwfd's --restic), which
			// restic.Locate takes before BWF_RESTIC and PATH, so the
			// environment (which t.Parallel forbids changing) plays no
			// part.
			w := newWorld(t)
			a := w.startS2BoxWith("alice-nas", 2, nil, tc.bin)
			src := srcDir(t, 3)
			id := setID(t, a.createSet("Docs", []string{src}))
			// A set that cannot run says why.
			a.runNow(id)
			waitFor(t, 30*time.Second, "run state unavailable", func() string {
				r := runOf(a.getSet(id))
				if r.State != "unavailable" || r.LastError == "" || !anyContains(r.LastError, tc.want) {
					return "run = " + dump(r.Raw)
				}
				if r.LastSuccessAt.IsZero() == false {
					return "a success without restic"
				}
				return ""
			})
			st := a.apiGetText("/v1/status")
			if !anyContains(st, `restic`) || !anyContains(st, tc.want) {
				t.Errorf("status has no restic warning matching %s:\n%s", tc.want, st)
			}
			// The names of contracts §19.9.1: Status.Restic.available is
			// false and Status.Warnings holds restic_unavailable.
			var raw map[string]any
			if err := json.Unmarshal([]byte(st), &raw); err != nil {
				t.Fatalf("status: %v", err)
			}
			if rs, _ := raw["restic"].(map[string]any); rs == nil || rs["available"] != false {
				t.Errorf("status.restic = %v, want available false", raw["restic"])
			}
			if warningOf(raw, "restic_unavailable") == nil {
				t.Errorf("status.warnings has no restic_unavailable:\n%s", st)
			}
			if warningOf(a.getSet(id), "restic_unavailable") == nil {
				t.Errorf("the set's warnings have no restic_unavailable")
			}
			if ev := a.eventsText(); !strings.Contains(ev, `"restic"`) {
				t.Errorf("no event of kind restic:\n%s", ev)
			}
			if !strings.Contains(logLinesOf(w, "alice-nas"), "restic") {
				t.Errorf("the log does not mention restic")
			}
		})
	}
}

// TestBackupRunnerSerialAndCancel: while a backup runs, a second `run` is
// 409 and only one restic process runs on the set; stopping bwfd during
// the backup stops restic (no child of ours is left) and bwfd returns
// promptly. After a restart the set can run again and the repository
// still opens.
func TestBackupRunnerSerialAndCancel(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startS2Box("alice-nas", 2, nil)
	src := filepath.Join(t.TempDir(), "big")
	// Incompressible data so that the backup lasts for a few seconds.
	genTree(t, src, 60_000_000, 21)
	id := setID(t, a.createSet("Big", []string{src}))
	a.runNow(id)

	// Wait for restic to be running the backup of this set.
	var seen []procInfo
	waitFor(t, 60*time.Second, "a restic backup child", func() string {
		seen = nil
		for _, p := range resticChildren() {
			if strings.Contains(strings.Join(p.Argv, " "), a.dataDir) && sliceHas(p.Argv, "backup") {
				seen = append(seen, p)
			}
		}
		if len(seen) == 0 {
			return "no restic backup of " + a.dataDir
		}
		return ""
	})
	if len(seen) != 1 {
		t.Errorf("%d restic backups of one set at once", len(seen))
	}
	if code, text := a.apiText(http.MethodPost, "/v1/sets/"+id+"/run", map[string]any{}); code != http.StatusConflict {
		t.Errorf("a second run while one runs = %d %s, want 409", code, text)
	}
	if r := runOf(a.getSet(id)); r.State != "running" {
		t.Errorf("run.state = %q while restic runs: %v", r.State, r.Raw)
	}
	port := a.status().Box.UDPPort

	// Stop the daemon mid-backup: it must come back within the harness's
	// 30 s and leave no restic behind.
	t0 := time.Now()
	a.stop()
	if d := time.Since(t0); d > 20*time.Second {
		t.Errorf("stopping bwfd took %v with a backup running", d)
	}
	waitFor(t, 10*time.Second, "no restic left", func() string {
		for _, p := range resticChildren() {
			if strings.Contains(strings.Join(p.Argv, " "), a.dataDir) {
				return "restic " + itoa(p.PID) + " still runs: " + strings.Join(p.Argv, " ")
			}
		}
		return ""
	})

	// Restart: the interrupted run is not a success, and a new run
	// completes on the same repository.
	a.cfg.UDPPort = &port
	a.start()
	r := a.backupNow(id)
	if r.LastError != "" {
		t.Errorf("run after the interruption: %v", r.Raw)
	}
	a.localRestic(t, id).must(2*time.Minute, "check")
}

func sliceHas(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// TestBackupOldAlert: with snapshot_max_age_s short, a set whose last
// success is older raises `backup_old` once (no partner, repository = the
// set id), says the label, and clears after the next success.
func TestBackupOldAlert(t *testing.T) {
	t.Parallel()
	findRestic(t)
	w := newWorld(t)
	a := w.startS2Box("alice-nas", 2, nil)
	hook := newS2Webhook(t)
	src := srcDir(t, 5)
	label := "Old " + randHex(3)
	id := setID(t, a.createSet(label, []string{src}))
	a.backupNow(id)
	a.alertsOn(hook, map[string]any{"snapshot_max_age_s": 4})

	// Break the source: runs fail, the last success ages.
	hidden := src + ".hidden"
	if err := os.Rename(src, hidden); err != nil {
		t.Fatal(err)
	}
	a.runNow(id)
	waitFor(t, 60*time.Second, "backup_old started", func() string {
		if hook.count("backup_old", "started", "") == 0 {
			return "deliveries: " + hook.dump()
		}
		return ""
	})
	r := runOf(a.getSet(id))
	if r.LastError == "" {
		t.Errorf("the failed run has no last_error: %v", r.Raw)
	}
	if hook.count("backup_old", "started", id) != 1 {
		t.Errorf("backup_old must carry repository=%s: %s", id, hook.dump())
	}
	for _, m := range hook.all() {
		if m["condition"] == "backup_old" && !strings.Contains(m["message"].(string), label) {
			t.Errorf("the alert message does not name the set %q: %v", label, m["message"])
		}
	}
	// Still once after more checks.
	time.Sleep(4 * time.Second)
	if n := hook.count("backup_old", "started", ""); n != 1 {
		t.Errorf("backup_old started %d times, want once", n)
	}
	// A success clears it.
	if err := os.Rename(hidden, src); err != nil {
		t.Fatal(err)
	}
	a.backupNow(id)
	waitFor(t, 30*time.Second, "backup_old cleared", func() string {
		if hook.count("backup_old", "cleared", "") != 1 {
			return "deliveries: " + hook.dump()
		}
		return ""
	})
}
