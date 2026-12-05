// Package restictest finds the restic binary for tests and writes fake
// restic programs. It is imported only by tests.
package restictest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// Find returns the real restic binary: $BWF_RESTIC, then "restic" on
// PATH, then .cache/restic/restic at the module root. It skips the test
// when there is none.
func Find(t testing.TB) string {
	t.Helper()
	if p := os.Getenv("BWF_RESTIC"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("BWF_RESTIC=%q: %v", p, err)
		}
		abs, _ := filepath.Abs(p)
		return abs
	}
	if p, err := exec.LookPath("restic"); err == nil {
		return p
	}
	if root := moduleRoot(); root != "" {
		cached := filepath.Join(root, ".cache", "restic", "restic")
		if _, err := os.Stat(cached); err == nil {
			return cached
		}
	}
	t.Skip("restic not found: set BWF_RESTIC, put restic on PATH, or place it at .cache/restic/restic")
	return ""
}

// moduleRoot returns the directory holding go.mod, found from this file.
func moduleRoot() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// Fake writes an executable shell script named "restic" into a new
// temporary directory and returns its path. body is the script after the
// shebang line. The script runs with the environment the caller gives
// restic, which is built from scratch, so it must not rely on variables
// of the test process: bake paths into body.
func Fake(t testing.TB, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake restic scripts need a POSIX shell")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "restic")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
