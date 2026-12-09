package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restic"
	"github.com/backupwithfriends/bwf/internal/restic/restictest"
	"github.com/backupwithfriends/bwf/internal/state"
)

// Tests of contracts §28.5: a backup's progress and the waiting time.

// TestDeviceProgressRate: the first status line is stored at once; the
// 49 lines restic sends within the next second are dropped; the next is
// stored once 2 s have passed since the stored one.
func TestDeviceProgressRate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	var stored []localapi.RunProgress
	rec := progressRecorder(func() time.Time { return now }, func(p localapi.RunProgress) { stored = append(stored, p) })
	for i := range 50 {
		rec(restic.BackupProgress{BytesDone: uint64(i), BytesTotal: 100, FilesDone: uint64(i), FilesTotal: 50, SecondsRemaining: 30})
		now = now.Add(20 * time.Millisecond)
	}
	if len(stored) != 1 || stored[0].BytesDone != 0 || stored[0].BytesTotal != 100 || stored[0].FilesTotal != 50 ||
		stored[0].SecondsLeft != 30 || !stored[0].UpdatedAt.Equal(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("after 50 lines in 1 s: %+v, want the first line only", stored)
	}
	// 1 s after the stored line: still dropped.
	rec(restic.BackupProgress{BytesDone: 60, BytesTotal: 100})
	if len(stored) != 1 {
		t.Fatalf("a line 1 s after the stored one was stored: %+v", stored)
	}
	now = time.Date(2026, 12, 8, 10, 0, 2, 0, time.UTC)
	rec(restic.BackupProgress{BytesDone: 70, BytesTotal: 100, SecondsRemaining: -1})
	if len(stored) != 2 || stored[1].BytesDone != 70 || stored[1].SecondsLeft != 0 {
		t.Fatalf("2 s after the stored line: %+v", stored)
	}
	rec(restic.BackupProgress{BytesDone: 71, BytesTotal: 100})
	if len(stored) != 2 {
		t.Fatalf("a line right after a stored one was stored: %+v", stored)
	}
}

// TestWaitingSince: the time is set when the run state becomes waiting,
// kept while it stays so, cleared when it leaves, and shown by DeviceSelf.
func TestWaitingSince(t *testing.T) {
	t.Parallel()
	d, err := newRoleDaemon(t, roleConfig(t, t.TempDir(), state.RoleDevice))
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	now := t1
	d.now = func() time.Time { return now }
	set := func(st string) localapi.DeviceRunInfo {
		d.dev.mu.Lock()
		d.setDevRunStateLocked(st)
		d.dev.mu.Unlock()
		return d.deviceSelf().Run
	}
	if r := set(localapi.DeviceRunWaiting); r.State != localapi.DeviceRunWaiting || !r.WaitingSince.Equal(t1) {
		t.Fatalf("waiting: %+v", r)
	}
	now = t1.Add(time.Hour)
	if r := set(localapi.DeviceRunWaiting); !r.WaitingSince.Equal(t1) {
		t.Fatalf("still waiting an hour later: since %v, want %v", r.WaitingSince, t1)
	}
	if r := set(localapi.DeviceRunRunning); !r.WaitingSince.IsZero() {
		t.Fatalf("running: waiting since %v", r.WaitingSince)
	}
	now = t1.Add(2 * time.Hour)
	if r := set(localapi.DeviceRunWaiting); !r.WaitingSince.Equal(now) {
		t.Fatalf("waiting again: since %v, want %v", r.WaitingSince, now)
	}
	if r := set(localapi.DeviceRunIdle); !r.WaitingSince.IsZero() || r.State != localapi.DeviceRunIdle {
		t.Fatalf("idle: %+v", r)
	}
}

// gatedRestic is a fake restic whose backup prints two status lines (one
// naming a file), then waits for the file gate before it prints its
// summary. It also records whether RESTIC_PROGRESS_FPS=1 was set.
func gatedRestic(t *testing.T, dir string) (bin, gate string) {
	t.Helper()
	gate = filepath.Join(dir, "gate")
	bin = restictest.Fake(t, `log=`+dir+`
case "$1" in version) echo "restic 0.18.0 compiled with go1.24.0 on linux/amd64"; exit 0;; esac
cat > /dev/null
op=$1
[ "$1" = "-r" ] && op=$3
case "$op" in
init) mkdir -p "$2/snapshots" "$2/data" "$2/index" "$2/keys"; echo cfg > "$2/config";;
backup)
  echo "$RESTIC_PROGRESS_FPS" > "$log/fps"
  echo '{"message_type":"status","percent_done":0.25,"total_files":40,"files_done":10,"total_bytes":8400000000,"bytes_done":2100000000,"seconds_remaining":720,"current_files":["/secret/plans.txt"]}'
  echo '{"message_type":"status","percent_done":0.26,"total_files":40,"files_done":11,"total_bytes":8400000000,"bytes_done":2200000000}'
  while [ ! -e "$log/gate" ]; do sleep 0.05; done
  [ "$1" = "-r" ] && echo x > "$2/snapshots/$(printf '%064d' $$)"
  echo '{"message_type":"summary","snapshot_id":"'$(printf '%064d' $$)'","files_new":40,"data_added":100}';;
esac
exit 0
`)
	return bin, gate
}

func checkFirstProgress(t *testing.T, p *localapi.RunProgress) {
	t.Helper()
	if p == nil || p.BytesDone != 2_100_000_000 || p.BytesTotal != 8_400_000_000 || p.FilesDone != 10 || p.FilesTotal != 40 ||
		p.SecondsLeft != 720 || p.UpdatedAt.IsZero() {
		t.Fatalf("progress = %+v, want the first status line", p)
	}
}

// TestDeviceProgressCleared: a device backup's progress is in DeviceSelf
// while it runs (restic got RESTIC_PROGRESS_FPS=1) and gone when it ends.
func TestDeviceProgressCleared(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logDir := t.TempDir()
	bin, gate := gatedRestic(t, logDir)
	w := newEchoWorld(t)
	// The box needs a restic to serve a device session; the fake does.
	box := w.newBox("Home", func(c *Config) { deviceBoxConfig(c); c.ResticPath = bin })
	dev := w.newBox("laptop-p", func(c *Config) { deviceConfig(c); c.ResticPath = bin })
	enrolDevice(t, box, dev, "laptop-p")
	src := sourceDir(t, "progress")
	if _, err := dev.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &[]string{src}}); err != nil {
		t.Fatal(err)
	}
	if _, err := dev.api.DeviceRunNow(ctx); err != nil {
		t.Fatal(err)
	}
	var self localapi.DeviceSelf
	waitFor(t, 30*time.Second, "the client's backup to report progress", func() bool {
		var err error
		self, err = dev.api.DeviceSelf(ctx)
		if h, _ := dev.api.DeviceHistory(ctx); len(h.Runs) > 0 {
			t.Fatalf("the backup ended: %+v", h.Runs[0])
		}
		return err == nil && self.Run.Progress != nil
	})
	if self.Run.State != localapi.DeviceRunRunning {
		t.Errorf("state %q with progress", self.Run.State)
	}
	// The second line came within 2 s of the first: dropped.
	checkFirstProgress(t, self.Run.Progress)
	if b, _ := os.ReadFile(filepath.Join(logDir, "fps")); string(b) != "1\n" {
		t.Errorf("RESTIC_PROGRESS_FPS = %q, want 1", b)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the client's backup to end", func() bool {
		h, err := dev.api.DeviceHistory(ctx)
		return err == nil && len(h.Runs) > 0
	})
	waitFor(t, 10*time.Second, "the run state to be idle", func() bool {
		var err error
		self, err = dev.api.DeviceSelf(ctx)
		return err == nil && self.Run.State == localapi.DeviceRunIdle
	})
	if self.Run.Progress != nil || !self.Run.WaitingSince.IsZero() {
		t.Errorf("after the run: progress %+v, waiting since %v", self.Run.Progress, self.Run.WaitingSince)
	}
}

// TestBoxSetProgress: a box set's backup reports its progress in SetRun
// while it runs, and not once it ended.
func TestBoxSetProgress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logDir := t.TempDir()
	bin, gate := gatedRestic(t, logDir)
	w := newTestWorld(t)
	a := w.newBox("Alice", func(c *Config) { c.ResticPath = bin })
	set, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Docs"), Sources: &[]string{t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	pollUntil(t, 5*time.Second, "a next run for the new set", func() bool {
		s, _ := a.api.Set(ctx, set.ID)
		return s.Run.State == localapi.RunIdle && s.Run.NextRunAt.After(time.Now())
	})
	start := time.Now()
	if _, err := a.api.RunSet(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	var s localapi.Set
	pollUntil(t, 30*time.Second, "the set's backup to report progress", func() bool {
		s, err = a.api.Set(ctx, set.ID)
		return err == nil && s.Run.Progress != nil
	})
	if s.Run.State != localapi.RunRunning || s.Run.Operation != "backup" {
		t.Errorf("run with progress: %+v", s.Run)
	}
	checkFirstProgress(t, s.Run.Progress)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s = waitRun(t, a, set.ID, start.Add(-time.Second))
	if s.Run.Progress != nil || s.Run.LastError != "" {
		t.Errorf("after the run: %+v", s.Run)
	}
}
