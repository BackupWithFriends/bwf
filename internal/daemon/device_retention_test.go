package daemon

// Retention of device sets over arrival times (contracts §24.10): forged
// snapshot times (dated in the future or back-dated) are excluded, kept,
// and cannot push a genuine snapshot out of the retention's buckets.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// deviceSetForTest turns a new box set into a device set whose device
// was revoked (no device needed) and initialises its repository.
func deviceSetForTest(t *testing.T, box *testBox, keepDaily int) state.BackupSet {
	t.Helper()
	ctx := context.Background()
	src := sourceDir(t, "x")
	set, err := box.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("laptop-a"), Sources: &[]string{src},
		Retention: &localapi.SetRetentionRequest{KeepDaily: ptr(keepDaily), KeepWeekly: ptr(0), KeepMonthly: ptr(0), KeepYearly: ptr(0)},
		Paused:    ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	now := box.d.now().UTC()
	if err := box.d.store.Update(func(s *state.State) error {
		b, _ := s.BackupSet(set.ID)
		b.Source, b.Sources, b.Excludes, b.DeviceRevokedAt, b.Paused = state.SetSourceDevice, []string{}, []string{}, now, false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, err := box.d.resticFor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := box.d.initDeviceRepoLocked(ctx, r, set.ID); err != nil {
		t.Fatal(err)
	}
	b, _ := box.d.store.Get().BackupSet(set.ID)
	return *b
}

// writeSnapshot writes a snapshot claiming time claimed into the set's
// repository, as a device's restic would, and sets its arrival time
// (zero: now). It returns the snapshot's file name.
func writeSnapshot(t *testing.T, box *testBox, setID string, claimed, arrived time.Time) string {
	t.Helper()
	return writeSnapshotTags(t, box, setID, claimed, arrived, "bwf-set", deviceTag)
}

// writeSnapshotTags is writeSnapshot with the snapshot's tags chosen (a
// thief's restic can leave bwf-device out).
func writeSnapshotTags(t *testing.T, box *testBox, setID string, claimed, arrived time.Time, tags ...string) string {
	t.Helper()
	repo, err := box.d.setRepo(box.d.store.Get(), setID)
	if err != nil {
		t.Fatal(err)
	}
	dir := box.d.setLocalRepo(setID)
	before := snapshotNames(dir)
	src := sourceDir(t, claimed.String())
	args := []string{"-r", dir, "--no-cache", "backup", "--host", "laptop-a"}
	for _, tag := range tags {
		args = append(args, "--tag", tag)
	}
	args = append(args, "--time", claimed.Local().Format("2006-01-02 15:04:05"), src)
	cmd := exec.Command(os.Getenv("BWF_RESTIC"), args...)
	cmd.Env = []string{"RESTIC_PASSWORD=" + repo.Password.Reveal(), "USER=bwf", "HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restic backup: %v\n%s", err, out)
	}
	var name string
	for n := range snapshotNames(dir) {
		if !before[n] {
			name = n
		}
	}
	if name == "" {
		t.Fatal("no new snapshot")
	}
	if !arrived.IsZero() {
		if err := os.Chtimes(filepath.Join(dir, "snapshots", name), arrived, arrived); err != nil {
			t.Fatal(err)
		}
	}
	return name
}

func TestDeviceRetentionIgnoresForgedTimes(t *testing.T) {
	t.Parallel()
	needRestic(t)
	ctx := context.Background()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	set := deviceSetForTest(t, box, 3)
	now := time.Now()
	noon := func(days int) time.Time {
		y, m, d := now.AddDate(0, 0, days).Date()
		return time.Date(y, m, d, 12, 0, 0, 0, time.Local)
	}
	// Six genuine daily backups: each arrived a few minutes after it
	// started.
	var genuine []string
	for day := -6; day <= -1; day++ {
		genuine = append(genuine, writeSnapshot(t, box, set.ID, noon(day), noon(day).Add(5*time.Minute)))
	}
	// A thief's forgeries, all arriving now: five dated in the future
	// (they would fill every daily bucket) and three back-dated.
	var forged []string
	for day := 1; day <= 5; day++ {
		forged = append(forged, writeSnapshot(t, box, set.ID, noon(day), time.Time{}))
	}
	for day := -30; day <= -28; day++ {
		forged = append(forged, writeSnapshot(t, box, set.ID, noon(day), time.Time{}))
	}
	// A clock 5 minutes fast is within the skew: consistent.
	skewed := writeSnapshot(t, box, set.ID, now.Add(5*time.Minute), time.Time{})

	r, err := box.d.resticFor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l := box.d.live(set.ID)
	l.op.Lock()
	box.d.deviceMaintain(ctx, r, l, set, true)
	l.op.Unlock()

	left := snapshotNames(box.d.setLocalRepo(set.ID))
	for _, f := range forged {
		if !left[f] {
			t.Errorf("forged snapshot %s was forgotten; excluded snapshots must be kept", f[:8])
		}
	}
	// Consistent: six genuine and the skewed one; keep-daily 3 keeps the
	// skewed one (today) and the two newest genuine days.
	want := []string{skewed, genuine[5], genuine[4]}
	for _, g := range want {
		if !left[g] {
			t.Errorf("snapshot %s was forgotten", g[:8])
		}
	}
	for _, g := range genuine[:4] {
		if left[g] {
			t.Errorf("old genuine snapshot %s was kept", g[:8])
		}
	}
	if len(left) != len(forged)+len(want) {
		t.Fatalf("%d snapshots left, want %d", len(left), len(forged)+len(want))
	}
	b, _ := box.d.store.Get().BackupSet(set.ID)
	if b.Run.TimeMismatch != len(forged) || b.Run.LastPruneAt.IsZero() || b.Run.Snapshots != len(left) {
		t.Fatalf("run = %+v", b.Run)
	}
	fi, _ := os.Stat(filepath.Join(box.d.setLocalRepo(set.ID), "snapshots", skewed))
	if !b.Run.LastSnapshotArrivedAt.Equal(fi.ModTime().UTC()) {
		t.Fatalf("last arrival %v, want %v", b.Run.LastSnapshotArrivedAt, fi.ModTime())
	}
	v, err := box.api.Set(ctx, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(v.Warnings, func(w localapi.Warning) bool { return w.Code == localapi.WarnDeviceSnapshotTime }) ||
		!slices.ContainsFunc(v.Warnings, func(w localapi.Warning) bool { return w.Code == localapi.WarnDeviceRevoked }) {
		t.Fatalf("warnings = %+v", v.Warnings)
	}
}

// TestBackdateFetchedDeviceSnapshots: snapshots a fetch wrote get their
// claimed time as arrival; only those named for a merge.
func TestBackdateFetchedDeviceSnapshots(t *testing.T) {
	t.Parallel()
	needRestic(t)
	ctx := context.Background()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	set := deviceSetForTest(t, box, 3)
	old := time.Now().Add(-72 * time.Hour).Truncate(time.Second)
	a := writeSnapshot(t, box, set.ID, old, time.Time{})
	b := writeSnapshot(t, box, set.ID, old.Add(time.Hour), time.Time{})
	box.d.backdateDeviceSnapshots(ctx, set.ID, map[string]bool{a: true})
	dir := filepath.Join(box.d.setLocalRepo(set.ID), "snapshots")
	fa, _ := os.Stat(filepath.Join(dir, a))
	fb, _ := os.Stat(filepath.Join(dir, b))
	if !fa.ModTime().Equal(old) {
		t.Fatalf("a arrives at %v, want %v", fa.ModTime(), old)
	}
	if time.Since(fb.ModTime()) > time.Hour {
		t.Fatalf("b was backdated: %v", fb.ModTime())
	}
}

// TestUnreportedSnapshotsGetTheArrivalPass: a session whose end reports no
// snapshot (a thief's restic, or a device that crashed) but that left new
// snapshot files still gets the arrival pass: the box goes by its own
// disk, not by the device's report (§24.10).
func TestUnreportedSnapshotsGetTheArrivalPass(t *testing.T) {
	t.Parallel()
	needRestic(t)
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	set := deviceSetForTest(t, box, 3)
	// Bring the recorded count up to date, as the end of an earlier
	// session would have.
	box.d.updateRun(set.ID, func(run *state.SetRun) error {
		run.Snapshots, _ = repoStats(box.d.setLocalRepo(set.ID))
		return nil
	})
	forged := writeSnapshot(t, box, set.ID, time.Now().AddDate(0, 0, 7), time.Time{})
	s := &devSession{id: "s1", setID: set.ID, kind: control.DeviceSessionBackup, started: time.Now()}
	box.d.recordSession(s, control.DeviceSessionEnd{Result: state.RunResultFailed, Error: "nothing to report"})
	// The pass runs in the background (a failed or expired session must
	// not wait on restic).
	waitFor(t, 30*time.Second, "the arrival pass to flag forged snapshot "+forged[:8], func() bool {
		b, _ := box.d.store.Get().BackupSet(set.ID)
		return b.Run.TimeMismatch == 1
	})
}

// TestDeviceRetentionBucketsByArrival: a thief's snapshot back-dated
// into yesterday, within DeviceSnapshotLag, is consistent; bucketed by
// its claimed time it would become yesterday's newest snapshot and push
// the genuine one of yesterday out of every bucket. The box buckets by
// arrival time (contracts §24.10 step 5), so the forgery lands in
// today's bucket and the genuine history is kept under the default
// policy. Every time is explicit, so the test does not depend on the
// time of day it runs at.
func TestDeviceRetentionBucketsByArrival(t *testing.T) {
	t.Parallel()
	needRestic(t)
	ctx := context.Background()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	set := deviceSetForTest(t, box, 7)
	set.Retention = state.DefaultRetention()
	y, m, d := time.Now().Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	genuine := func(claimed time.Time) string {
		return writeSnapshot(t, box, set.ID, claimed, claimed.Add(5*time.Minute))
	}
	g3 := genuine(midnight.Add(-60 * time.Hour))
	g2 := genuine(midnight.Add(-36 * time.Hour))
	gYesterday := genuine(midnight.Add(-12 * time.Hour)) // the newest genuine snapshot before the theft
	// The thief: claims yesterday 23:59, arrives today.
	forged := writeSnapshot(t, box, set.ID, midnight.Add(-time.Minute), midnight.Add(time.Minute))
	junk := writeSnapshot(t, box, set.ID, midnight.Add(2*time.Minute), midnight.Add(3*time.Minute))
	if !box.d.consistentArrival(midnight.Add(-time.Minute), midnight.Add(time.Minute)) {
		t.Fatal("the back-dated forgery must be consistent for this test to mean anything")
	}

	r, err := box.d.resticFor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l := box.d.live(set.ID)
	l.op.Lock()
	box.d.deviceMaintain(ctx, r, l, set, true)
	l.op.Unlock()

	left := snapshotNames(box.d.setLocalRepo(set.ID))
	for name, id := range map[string]string{"genuine yesterday": gYesterday, "genuine -2": g2, "genuine -3": g3} {
		if !left[id] {
			t.Errorf("%s (%s) was forgotten: a back-dated snapshot pushed it out of its bucket", name, id[:8])
		}
	}
	// Today's bucket keeps its newest arrival; the forgery is not it.
	if !left[junk] {
		t.Errorf("today's newest snapshot %s was forgotten", junk[:8])
	}
	if left[forged] {
		t.Errorf("forged snapshot %s was kept: by arrival it is not today's newest", forged[:8])
	}
	if b, _ := box.d.store.Get().BackupSet(set.ID); b.Run.LastPruneAt.IsZero() {
		t.Fatal("the retention did not run")
	}
}

// TestDeviceRetentionExclusive: a device set's retention runs only under
// its exclusive operation, with no session active (contracts §24.10 steps
// 1 and 6), so a device never appends while unlock --remove-all, forget
// and prune run. While retention holds the set, a new session is refused
// with "busy" (tidying); while a session is open, the retention waits
// deviceExclusiveWait and is then postponed, forgetting nothing; once the
// session ends, it runs.
//
// Not parallel: it shortens the package variable deviceExclusiveWait,
// which every daemon reads. Serial tests run before the parallel ones
// start.
func TestDeviceRetentionExclusive(t *testing.T) {
	needRestic(t)
	ctx := context.Background()
	w := newEchoWorld(t)
	box := w.newBox("Home", deviceBoxConfig)
	dev := w.newBox("laptop-a", deviceConfig)
	dv := enrolDevice(t, box, dev, "laptop-a")
	dev.stop() // only this test opens sessions from here on
	l := box.d.live(dv.SetID)

	// Retention holds the set: a session is refused, busy, tidying.
	l.rw.Lock()
	_, err := box.d.controlDeviceSession(dv.ID, control.DeviceSessionRequest{Kind: control.DeviceSessionBackup})
	l.rw.Unlock()
	var busy *control.BusyError
	if !errors.As(err, &busy) || !strings.Contains(busy.Reason, "tidying") {
		t.Fatalf("a session while retention runs = %v, want busy (tidying)", err)
	}

	// A session is open: the retention is postponed and forgets nothing.
	se, err := box.d.controlDeviceSession(dv.ID, control.DeviceSessionRequest{Kind: control.DeviceSessionRead})
	if err != nil {
		t.Fatal(err)
	}
	y, m, d := time.Now().Date()
	noon := time.Date(y, m, d, 12, 0, 0, 0, time.Local)
	for day := -3; day <= -1; day++ {
		c := noon.AddDate(0, 0, day)
		writeSnapshot(t, box, dv.SetID, c, c.Add(5*time.Minute))
	}
	b, _ := box.d.store.Get().BackupSet(dv.SetID)
	set := *b
	set.Retention = state.Retention{KeepDaily: 1}
	old := deviceExclusiveWait
	deviceExclusiveWait = 300 * time.Millisecond
	t.Cleanup(func() { deviceExclusiveWait = old })
	r, err := box.d.resticFor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	maintain := func() {
		l.op.Lock()
		defer l.op.Unlock()
		box.d.deviceMaintain(ctx, r, l, set, true)
	}
	maintain()
	if n := len(snapshotNames(box.d.setLocalRepo(dv.SetID))); n != 3 {
		t.Fatalf("%d snapshots left while a session was open, want 3 (nothing forgotten)", n)
	}
	if b, _ := box.d.store.Get().BackupSet(dv.SetID); b.Run.PrunePostponedAt.IsZero() || !b.Run.LastPruneAt.IsZero() {
		t.Fatalf("run after a postponed retention = %+v", b.Run)
	}

	// The session ends: the retention runs and clears the postponement.
	if err := box.d.controlDeviceEnd(dv.ID, se.ID, control.DeviceSessionEnd{Result: state.RunResultOK}); err != nil {
		t.Fatal(err)
	}
	maintain()
	if n := len(snapshotNames(box.d.setLocalRepo(dv.SetID))); n != 1 {
		t.Fatalf("%d snapshots left after the retention, want 1", n)
	}
	if b, _ := box.d.store.Get().BackupSet(dv.SetID); !b.Run.PrunePostponedAt.IsZero() || b.Run.LastPruneAt.IsZero() {
		t.Fatalf("run after the retention = %+v", b.Run)
	}
}

// TestRevokedDeviceSetKeepsMaintenance: a device set without a device (its
// device was revoked) is kept as a normal set, with its retention and
// checks (contracts §24.8.4). No session ever ends on it again, so the
// box's runner runs them on the set's schedule, over arrival times.
func TestRevokedDeviceSetKeepsMaintenance(t *testing.T) {
	t.Parallel()
	needRestic(t)
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	set := deviceSetForTest(t, box, 2)
	y, m, d := time.Now().Date()
	noon := time.Date(y, m, d, 12, 0, 0, 0, time.Local)
	var genuine []string
	for day := -4; day <= -1; day++ {
		c := noon.AddDate(0, 0, day)
		genuine = append(genuine, writeSnapshot(t, box, set.ID, c, c.Add(5*time.Minute)))
	}
	// The set is 40 days old: its retention and both checks are due, and its
	// schedule says now.
	if err := box.d.store.Update(func(s *state.State) error {
		b, _ := s.BackupSet(set.ID)
		b.CreatedAt = b.CreatedAt.AddDate(0, 0, -40)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l := box.d.live(set.ID)
	box.d.runner.mu.Lock()
	l.next = time.Time{}
	box.d.runner.mu.Unlock()
	box.d.wakeRunner()

	waitFor(t, 2*time.Minute, "the runner's retention and checks of the revoked client's set", func() bool {
		b, _ := box.d.store.Get().BackupSet(set.ID)
		return !b.Run.LastPruneAt.IsZero() && !b.Run.LastCheckAt.IsZero() && !b.Run.LastReadCheckAt.IsZero()
	})
	left := snapshotNames(box.d.setLocalRepo(set.ID))
	if len(left) != 2 || !left[genuine[3]] || !left[genuine[2]] {
		t.Fatalf("snapshots left %v, want the two newest genuine ones", left)
	}
	b, _ := box.d.store.Get().BackupSet(set.ID)
	if b.Run.CheckError != "" || b.Run.ReadCheckError != "" {
		t.Fatalf("checks failed: %+v", b.Run)
	}
	waitFor(t, 10*time.Second, "the set idle with a next slot", func() bool {
		box.d.runner.mu.Lock()
		defer box.d.runner.mu.Unlock()
		return l.state == localapi.RunIdle && l.next.After(time.Now())
	})
}
