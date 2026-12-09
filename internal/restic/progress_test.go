package restic

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/restic/restictest"
)

// TestBackupProgressLines: each status line reaches the callback with its
// values, no path enters progress, and RESTIC_PROGRESS_FPS=1 is in
// restic's environment only when there is a callback (contracts §28.5.6).
func TestBackupProgressLines(t *testing.T) {
	out := `{"message_type":"status","percent_done":0.1,"total_files":10,"total_bytes":5000,"bytes_done":500}
{"message_type":"status","percent_done":0.5,"seconds_elapsed":3,"seconds_remaining":7,"files_done":4,"total_files":10,"total_bytes":5000,"bytes_done":2500}
{"message_type":"status","percent_done":0.9,"seconds_elapsed":5,"files_done":9,"total_files":12,"total_bytes":6000,"bytes_done":5400,"error_count":2,"current_files":["/home/someone/secret plans.txt"]}
{"message_type":"summary","files_new":12,"data_added":6000,"snapshot_id":"abcd"}`
	want := []BackupProgress{
		{FilesTotal: 10, BytesTotal: 5000, BytesDone: 500},
		{FilesDone: 4, FilesTotal: 10, BytesDone: 2500, BytesTotal: 5000, SecondsElapsed: 3, SecondsRemaining: 7},
		{FilesDone: 9, FilesTotal: 12, BytesDone: 5400, BytesTotal: 6000, SecondsElapsed: 5, Errors: 2},
	}
	for _, withProgress := range []bool{true, false} {
		t.Run(fmt.Sprint("progress=", withProgress), func(t *testing.T) {
			dir := t.TempDir()
			r := &Restic{Path: recorder(t, dir, out, 0)}
			var got []BackupProgress
			o := BackupOptions{Sources: []string{"/srv"}}
			if withProgress {
				o.Progress = func(p BackupProgress) { got = append(got, p) }
			}
			res, err := r.Backup(context.Background(), Repo{URL: "/r", Password: testPassword}, o)
			if err != nil || res.SnapshotID != "abcd" || res.FilesNew != 12 {
				t.Fatalf("backup: %+v %v", res, err)
			}
			env, err := os.ReadFile(filepath.Join(dir, "env"))
			if err != nil {
				t.Fatal(err)
			}
			if has := strings.Contains(string(env), "RESTIC_PROGRESS_FPS=1"); has != withProgress {
				t.Errorf("RESTIC_PROGRESS_FPS=1 in env: %v, want %v", has, withProgress)
			}
			if !withProgress {
				return
			}
			if len(got) != len(want) {
				t.Fatalf("got %d callbacks, want %d: %+v", len(got), len(want), got)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("line %d: %+v, want %+v", i, got[i], want[i])
				}
			}
			// BackupProgress holds numbers only: no path can be in it.
			if s := fmt.Sprintf("%+v", got); strings.Contains(s, "secret") || strings.Contains(s, "/home") {
				t.Errorf("progress holds a path: %s", s)
			}
		})
	}
}

// TestBackupProgressReal: with the real restic, a backup that takes more
// than 1.5 s reports progress, and the last report's total is the data's
// size. A shorter one only checks that the summary is still read. The
// real restic runs through a shell wrapper, so not on Windows.
func TestBackupProgressReal(t *testing.T) {
	r := realRestic(t) // skips without BWF_RESTIC
	// One CPU makes a small backup last long enough to report progress
	// (restic writes its first status line after a second), and is kind
	// to a shared test host.
	r.Path = restictest.Fake(t, "GOMAXPROCS=1 exec '"+r.Path+"' \"$@\"\n")
	ctx := context.Background()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	const files, size = 8, 32 << 20
	for i := range files {
		writeRandom(t, filepath.Join(src, fmt.Sprintf("f%d.bin", i)), size)
	}
	repo := Repo{URL: filepath.Join(base, "repo"), Password: testPassword}
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []BackupProgress
	t0 := time.Now()
	res, err := r.Backup(ctx, repo, BackupOptions{Sources: []string{src}, Progress: func(p BackupProgress) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
	}})
	took := time.Since(t0)
	if err != nil || len(res.SnapshotID) != 64 {
		t.Fatalf("backup: %+v %v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("backup took %v, %d progress lines", took, len(got))
	if took < 1500*time.Millisecond {
		return
	}
	if len(got) == 0 {
		t.Fatalf("a backup of %v reported no progress", took)
	}
	if last := got[len(got)-1]; last.BytesTotal != files*size || last.FilesTotal != files {
		t.Errorf("last progress %+v, want %d bytes in %d files", last, files*size, files)
	}
}
