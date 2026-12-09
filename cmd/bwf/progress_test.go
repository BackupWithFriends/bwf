package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// Contracts §28.5.5: a running backup's progress and the wait for the
// box in bwf backup, bwf status, bwf set show and bwf backup now --wait.

var testProgress = &localapi.RunProgress{FilesDone: 1234, FilesTotal: 5678, BytesDone: 2_100_000_000,
	BytesTotal: 8_400_000_000, SecondsLeft: 720}

const testProgressText = "2.1 GB of 8.4 GB (25%), 1,234 of 5,678 files, about 12 minutes left"

func deviceFake(t *testing.T, run localapi.DeviceRunInfo, box localapi.DeviceBox) map[string]string {
	t.Helper()
	f := localapitest.New(t)
	self := localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: "active", BoxName: "Home"}, Box: box,
		Sources: []string{"/x"}, Excludes: []string{}, Run: run, Warnings: []localapi.Warning{}}
	f.Set("GET /v1/device", 200, self)
	f.Set("GET /v1/status", 200, localapi.Status{Role: "device", Device: &self})
	return map[string]string{"BWF_SOCKET": f.Socket}
}

func TestBackupShowProgress(t *testing.T) {
	env := deviceFake(t, localapi.DeviceRunInfo{State: "running", Operation: "backup", Progress: testProgress},
		localapi.DeviceBox{Name: "Home", Connection: "connected"})
	for _, args := range [][]string{{"backup"}, {"status"}} {
		code, out, errs := runCLI(t, env, "", args...)
		if code != 0 || !strings.Contains(out, "  progress         "+testProgressText+"\n") || strings.Contains(out, "waiting") {
			t.Errorf("%v: %d %q %q", args, code, out, errs)
		}
	}
	// --json carries the field as it is.
	code, out, _ := runCLI(t, env, "", "backup", "--json")
	var self localapi.DeviceSelf
	if code != 0 || json.Unmarshal([]byte(out), &self) != nil || self.Run.Progress == nil || *self.Run.Progress != *testProgress {
		t.Errorf("json: %d %q", code, out)
	}
	// Running before the first progress: no line.
	env = deviceFake(t, localapi.DeviceRunInfo{State: "running"}, localapi.DeviceBox{Name: "Home", Connection: "connected"})
	if _, out, _ := runCLI(t, env, "", "backup"); strings.Contains(out, "progress") {
		t.Errorf("no progress yet: %q", out)
	}
}

func TestStatusWaiting(t *testing.T) {
	chicago(t)
	since := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	seen := time.Date(2026, 12, 8, 14, 50, 0, 0, time.UTC)
	env := deviceFake(t, localapi.DeviceRunInfo{State: "waiting", WaitingSince: since},
		localapi.DeviceBox{Name: "Home", Connection: "connecting", LastSeenAt: seen})
	want := "  waiting          for Home since 2026-12-08 09:00 CST (Home not reachable since 2026-12-08 08:50 CST)\n"
	for _, args := range [][]string{{"status"}, {"backup"}} {
		code, out, errs := runCLI(t, env, "", args...)
		if code != 0 || !strings.Contains(out, want) || strings.Contains(out, "progress") {
			t.Errorf("%v: %d %q %q", args, code, out, errs)
		}
	}
	env = deviceFake(t, localapi.DeviceRunInfo{State: "waiting"}, localapi.DeviceBox{Name: "Home", Connection: "connecting"})
	if _, out, _ := runCLI(t, env, "", "status"); !strings.Contains(out, "  waiting          for Home (Home has not been reachable yet)\n") {
		t.Errorf("never seen, no since: %q", out)
	}
}

func TestBoxSetShowProgress(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	set := localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Destinations: []localapi.SetDestination{},
		Run: localapi.SetRun{State: "running", Operation: "backup", Progress: testProgress}}
	f.Set("GET /v1/sets/docs", 200, set)
	f.Set("GET /v1/status", 200, localapi.Status{Role: "box", Sets: []localapi.Set{set}})
	if code, out, errs := runCLI(t, env, "", "set", "show", "docs"); code != 0 || !strings.Contains(out, "  progress           "+testProgressText+"\n") {
		t.Errorf("set show: %d %q %q", code, out, errs)
	}
	if code, out, errs := runCLI(t, env, "", "status"); code != 0 || !strings.Contains(out, "    progress: "+testProgressText+"\n") {
		t.Errorf("status: %d %q %q", code, out, errs)
	}
}

// TestBackupNowWaitProgress: --wait prints progress lines on a terminal
// only, at most every progressPrintEvery and only when they change.
func TestBackupNowWaitProgress(t *testing.T) {
	oldPoll, oldEvery, oldTerm := enrolPoll, progressPrintEvery, stdoutIsTerminal
	t.Cleanup(func() { enrolPoll, progressPrintEvery, stdoutIsTerminal = oldPoll, oldEvery, oldTerm })
	enrolPoll, progressPrintEvery = time.Millisecond, 0
	for _, terminal := range []bool{true, false} {
		stdoutIsTerminal = func(io.Writer) bool { return terminal }
		f := localapitest.New(t)
		env := map[string]string{"BWF_SOCKET": f.Socket}
		var polls atomic.Int32
		f.Handle("GET /v1/device/history", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			h := localapi.DeviceHistory{Runs: []localapi.DeviceRun{}}
			if polls.Add(1) > 4 {
				h.Runs = []localapi.DeviceRun{{ID: "r1", Result: "ok", Snapshot: "abcdef0123456789", FilesNew: 3}}
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(h)
		})
		f.Set("POST /v1/device/run", 200, localapi.DeviceRunInfo{State: "running"})
		f.Set("GET /v1/device", 200, localapi.DeviceSelf{Run: localapi.DeviceRunInfo{State: "running", Progress: testProgress},
			Sources: []string{}, Excludes: []string{}, Warnings: []localapi.Warning{}})
		code, out, errs := runCLI(t, env, "", "backup", "now", "--wait")
		if code != 0 || !strings.Contains(out, "Backup ok") {
			t.Fatalf("terminal %v: %d %q %q", terminal, code, out, errs)
		}
		n := strings.Count(out, "Backing up: "+testProgressText+"\n")
		if terminal && n != 1 || !terminal && n != 0 {
			t.Errorf("terminal %v: %d progress lines:\n%s", terminal, n, out)
		}
	}
}
