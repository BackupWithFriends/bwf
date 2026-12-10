package scrub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

// putObject stores content under its hash in dir/typ (data: in its
// two-digit subdirectory) and returns its path relative to dir.
func putObject(t *testing.T, dir, typ string, content []byte) string {
	t.Helper()
	sum := sha256.Sum256(content)
	name := hex.EncodeToString(sum[:])
	rel := filepath.Join(typ, name)
	if typ == "data" {
		rel = filepath.Join(typ, name[:2], name)
	}
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(rel)
}

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func TestPassFindsFlippedAndTruncated(t *testing.T) {
	area := t.TempDir()
	set := filepath.Join(area, "sets", "fedcba98765432100123456789abcdef")
	var flipped, truncated string
	for _, dir := range []string{area, set} {
		putObject(t, dir, "keys", random(400))
		putObject(t, dir, "index", random(3000))
		putObject(t, dir, "snapshots", random(300))
		for range 5 {
			putObject(t, dir, "data", random(100_000))
		}
	}
	flipped = putObject(t, area, "data", random(50_000))
	truncated = putObject(t, set, "index", random(5_000))
	raw, _ := os.ReadFile(filepath.Join(area, flipped))
	raw[1234] ^= 0x80
	os.WriteFile(filepath.Join(area, flipped), raw, 0o600)
	os.Truncate(filepath.Join(set, truncated), 17)
	// Not objects: skipped without a report.
	os.WriteFile(filepath.Join(area, "config"), []byte("config"), 0o600)
	os.MkdirAll(filepath.Join(area, "locks"), 0o700)
	os.WriteFile(filepath.Join(area, "locks", hex.EncodeToString(random(32))), []byte("lock"), 0o600)
	os.WriteFile(filepath.Join(set, "index", hex.EncodeToString(random(32))+".rest-server-temp"), []byte("tmp"), 0o600)

	res, err := Pass(context.Background(), []Repo{{"default", area}, {"fedcba98765432100123456789abcdef", set}}, NewLimiter(0))
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 {
		t.Fatalf("results: %+v", res)
	}
	if r := res[0]; r.ID != "default" || r.Checked != 9 || r.Corrupt != 1 || !slices.Equal(r.CorruptFiles, []string{flipped}) {
		t.Errorf("default: %+v", r)
	}
	if r := res[1]; r.Checked != 9 || r.Corrupt != 1 || !slices.Equal(r.CorruptFiles, []string{truncated}) {
		t.Errorf("set: %+v", r)
	}
	// Report only: the damaged files are still there, unchanged.
	if now, _ := os.ReadFile(filepath.Join(area, flipped)); string(now) != string(raw) {
		t.Error("the damaged file was changed")
	}
	if fi, err := os.Stat(filepath.Join(set, truncated)); err != nil || fi.Size() != 17 {
		t.Errorf("the truncated file: %v %v", fi, err)
	}
}

func TestPassUnreadableIsCorrupt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	if runtime.GOOS == "windows" {
		t.Skip("chmod 0 only sets the read-only attribute on Windows")
	}
	dir := t.TempDir()
	rel := putObject(t, dir, "snapshots", random(100))
	os.Chmod(filepath.Join(dir, rel), 0)
	defer os.Chmod(filepath.Join(dir, rel), 0o600)
	res, err := Pass(context.Background(), []Repo{{"default", dir}}, NewLimiter(0))
	if err != nil || res[0].Corrupt != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPassEmptyAndMissing(t *testing.T) {
	res, err := Pass(context.Background(), []Repo{{"default", filepath.Join(t.TempDir(), "none")}}, NewLimiter(0))
	if err != nil || res[0].Checked != 0 || res[0].Corrupt != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPassRateLimitedAndCancellable(t *testing.T) {
	dir := t.TempDir()
	for range 4 {
		putObject(t, dir, "data", random(500_000))
	}
	// 2 MB at 4 MB/s: at least about half a second.
	t0 := time.Now()
	res, err := Pass(context.Background(), []Repo{{"default", dir}}, NewLimiter(4<<20))
	if err != nil || res[0].Checked != 4 {
		t.Fatal(res, err)
	}
	if d := time.Since(t0); d < 350*time.Millisecond {
		t.Errorf("2 MB at 4 MB/s took %v", d)
	}
	// A slow pass stops when its context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	t0 = time.Now()
	_, err = Pass(ctx, []Repo{{"default", dir}}, NewLimiter(100<<10))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("stopping took %v", d)
	}
}

// TestPassChargesBytesRead: tiny files cost their size plus FileCost, not
// a whole read chunk each (a review found 300 files of a few bytes took
// 18 s at 8 MiB/s: 512 KiB charged per file).
func TestPassChargesBytesRead(t *testing.T) {
	dir := t.TempDir()
	for range 300 {
		putObject(t, dir, "index", random(4))
	}
	// 300 * (4 KiB + 4 B) is about 1.2 MB: about 1.2 s at 1 MiB/s; at a
	// chunk (or two) per file it would take minutes.
	t0 := time.Now()
	res, err := Pass(context.Background(), []Repo{{"default", dir}}, NewLimiter(1<<20))
	if err != nil || res[0].Checked != 300 || res[0].Corrupt != 0 {
		t.Fatal(res, err)
	}
	if d := time.Since(t0); d > 15*time.Second {
		t.Errorf("300 tiny files at 1 MiB/s took %v", d)
	} else if d < 500*time.Millisecond {
		t.Errorf("300 tiny files at 1 MiB/s took only %v: FileCost is not charged", d)
	}
}
