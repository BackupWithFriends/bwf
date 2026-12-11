package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/restic"
	"github.com/backupwithfriends/bwf/internal/restoreplan"
)

func TestPickSnapshot(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	snaps := []restic.Snapshot{{ID: "aaaa1111", Time: t0.Add(time.Hour)}, {ID: "aaaa2222", Time: t0}, {ID: "bbbb3333", Time: t0.Add(-time.Hour)}}
	if s, err := pickSnapshot(snaps, "latest"); err != nil || s.ID != "aaaa1111" {
		t.Errorf("latest: %v %v", s.ID, err)
	}
	if s, err := pickSnapshot(snaps, "bbbb"); err != nil || s.ID != "bbbb3333" {
		t.Errorf("prefix: %v %v", s.ID, err)
	}
	if _, err := pickSnapshot(snaps, "aaaa"); !hasStatus(err, 400) {
		t.Errorf("ambiguous: %v", err)
	}
	if _, err := pickSnapshot(snaps, "cccc"); !hasStatus(err, 404) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := pickSnapshot(nil, "latest"); !hasStatus(err, 409) {
		t.Errorf("none: %v", err)
	}
}

func hasStatus(err error, status int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.status == status
}

// fakeRun restores each include (relative to the snapshot path's folder)
// as a folder with one file, as restic does.
type fakeRun struct {
	calls []string
	fail  error
}

func (f *fakeRun) run(_ context.Context, snapshot, target string, includes []string) ([]string, error) {
	f.calls = append(f.calls, snapshot+" -> "+target+" "+strings.Join(includes, ","))
	for _, inc := range includes {
		dir := filepath.Join(target, filepath.FromSlash(inc))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600)
	}
	return []string{"a warning"}, f.fail
}

// TestRunPlan: a folder that keeps its name is restored straight into
// its destination's parent; one with another name goes through a staging
// folder beside it and is renamed into place; an empty destination that
// exists makes way; nothing is left behind.
func TestRunPlan(t *testing.T) {
	top := t.TempDir()
	plan, err := restoreplan.Plan(restoreplan.Request{
		Paths: []string{"/home/me/Documents", "/srv/data"}, Target: filepath.Join(top, "out"),
		Destinations: map[string]string{"/srv/data": filepath.Join(top, "elsewhere", "data-back")},
		Join:         filepath.Join, Escape: func(s string) string { return s },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(plan[0].To, 0o700); err != nil { // empty, exists
		t.Fatal(err)
	}
	f := &fakeRun{}
	w, err := runPlan(context.Background(), f.run, "job1", "snap1", plan)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"snap1:/home/me -> " + filepath.Join(top, "out") + " /Documents",
		"snap1:/srv -> " + filepath.Join(top, "elsewhere", ".bwf-restore-job1-1") + " /data",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("runs:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
	for _, p := range []string{filepath.Join(top, "out", "Documents", "f"), filepath.Join(top, "elsewhere", "data-back", "f")} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	if ents, _ := os.ReadDir(filepath.Join(top, "elsewhere")); len(ents) != 1 {
		t.Errorf("left beside the destination: %v", ents)
	}
	if len(w) != 2 || w[0] != "/home/me/Documents: a warning" {
		t.Errorf("warnings %q", w)
	}
	if n, _ := restoreTotals(plan); n != 2 {
		t.Errorf("files %d", n)
	}
}

// TestRunPlanReadOnlyFolder: a folder restored read-only (mode 0555) can
// still be moved to a destination with another name (Linux refuses to
// move a directory one cannot write to another parent), and keeps its
// mode.
func TestRunPlanReadOnlyFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	top := t.TempDir()
	plan, _ := restoreplan.Plan(restoreplan.Request{Paths: []string{"/srv/ro"}, Target: top,
		Destinations: map[string]string{"/srv/ro": filepath.Join(top, "other")},
		Join:         filepath.Join, Escape: func(s string) string { return s }})
	run := func(_ context.Context, _, target string, includes []string) ([]string, error) {
		dir := filepath.Join(target, filepath.FromSlash(includes[0]))
		os.MkdirAll(dir, 0o700)
		return nil, os.Chmod(dir, 0o555)
	}
	if _, err := runPlan(context.Background(), run, "j", "s", plan); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(top, "other"))
	if err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("moved folder: %v %v", fi, err)
	}
	os.Chmod(filepath.Join(top, "other"), 0o700)
}

// TestRunPlanFailure: a folder that fails does not stop the others; what
// it restored is still moved into place, and messages name the
// destination, not the staging folder; a run that restores nothing is an
// error. (Measured on Windows: a symbolic link on the Desktop, which a
// normal user may not create, failed the Desktop folder.)
func TestRunPlanFailure(t *testing.T) {
	top := t.TempDir()
	plan, _ := restoreplan.Plan(restoreplan.Request{
		Paths: []string{"/a/one", "/a/two"}, Target: top,
		Destinations: map[string]string{"/a/one": filepath.Join(top, "first")},
		Join:         filepath.Join, Escape: func(s string) string { return s },
	})
	stage := filepath.Join(top, ".bwf-restore-j-0", "one")
	f := &fakeRun{fail: errors.New("boom at " + filepath.Join(stage, "link"))}
	_, err := runPlan(context.Background(), f.run, "j", "s", plan)
	want := "/a/one: boom at " + filepath.Join(top, "first", "link") + "; /a/two: boom at " + filepath.Join(top, ".bwf-restore-j-0", "one", "link")
	if err == nil || err.Error() != want || len(f.calls) != 2 {
		t.Fatalf("err %v\nwant %s\ncalls %v", err, want, f.calls)
	}
	for _, p := range []string{filepath.Join(top, "first", "f"), filepath.Join(top, "two", "f")} {
		if _, err := os.Stat(p); err != nil {
			t.Error("a restore was not moved into place:", err)
		}
	}
	empty := func(context.Context, string, string, []string) ([]string, error) { return nil, nil }
	for _, dest := range []map[string]string{nil, {"/a/two": filepath.Join(t.TempDir(), "renamed")}} {
		fresh, _ := restoreplan.Plan(restoreplan.Request{Paths: []string{"/a/two"}, Target: t.TempDir(), Destinations: dest,
			Join: filepath.Join, Escape: func(s string) string { return s }})
		if _, err := runPlan(context.Background(), empty, "k", "s", fresh); err == nil || !strings.Contains(err.Error(), "nothing in the snapshot matched") {
			t.Fatalf("nothing restored (%v): %v", dest, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runPlan(ctx, (&fakeRun{}).run, "c", "s", plan); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

// TestPlanRestoreDestinations: every destination is checked as a target
// was, and none may hold another.
func TestPlanRestoreDestinations(t *testing.T) {
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	top := t.TempDir()
	snap := restic.Snapshot{ID: "s", Paths: []string{"/a/one", "/b/two"}}
	if _, err := a.d.planRestore(snap, top, nil, map[string]string{"/b/two": filepath.Join(top, "one", "x")}, false); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Errorf("nested destinations: %v", err)
	}
	full := filepath.Join(top, "one")
	os.MkdirAll(full, 0o700)
	os.WriteFile(filepath.Join(full, "z"), nil, 0o600)
	if _, err := a.d.planRestore(snap, top, nil, nil, false); err == nil || !strings.Contains(err.Error(), "destination of /a/one: the directory is not empty") {
		t.Errorf("a destination that is not empty: %v", err)
	}
	if _, err := a.d.planRestore(snap, "", nil, map[string]string{"/a/one": filepath.Join(a.cfg.DataDir, "x"), "/b/two": ""}, false); err == nil || !strings.Contains(err.Error(), "data directory") {
		t.Errorf("a destination in the data directory: %v", err)
	}
	fs, err := a.d.planRestore(snap, filepath.Join(top, "new"), nil, nil, false)
	if err != nil || len(fs) != 2 || fs[1].To != filepath.Join(top, "new", "two") {
		t.Errorf("plan: %+v %v", fs, err)
	}
}
