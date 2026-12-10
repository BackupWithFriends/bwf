package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
)

// TestRotateLog: launchd's log is rotated only when it is bwfd's stderr
// and has reached the rotation size; then stdout and stderr move to a
// new file (contracts §35.2.2).
func TestRotateLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS only: Windows does not rename an open file")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "bwfd.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cur, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	var got *os.File
	redirect := func(f *os.File) error { got = f; return nil }

	// Small: nothing happens.
	if err := rotateLog(path, cur, redirect); err != nil || got != nil {
		t.Fatalf("small log: %v, redirected %v", err, got != nil)
	}
	// Another file as stderr: nothing happens, also when the log is big.
	if err := os.Truncate(path, bwfdlog.RotateSize); err != nil {
		t.Fatal(err)
	}
	other, err := os.Create(filepath.Join(dir, "other"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := rotateLog(path, other, redirect); err != nil || got != nil {
		t.Fatalf("other stderr: %v, redirected %v", err, got != nil)
	}
	if err := rotateLog(filepath.Join(dir, "missing.log"), cur, redirect); err != nil || got != nil {
		t.Fatalf("missing log: %v", err)
	}
	// Big and stderr: renamed to .1, a new empty file given to redirect.
	if err := rotateLog(path, cur, redirect); err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("not redirected")
	}
	if fi, err := os.Stat(path + ".1"); err != nil || fi.Size() != bwfdlog.RotateSize {
		t.Fatalf("PATH.1: %v %v", fi, err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Size() != 0 {
		t.Fatalf("new log: %v %v", fi, err)
	}
	if fi.Mode().Perm() != 0o640&^umask(t) {
		t.Errorf("new log mode %v", fi.Mode().Perm())
	}
}

// umask is the process's umask, read through a file made 0777.
func umask(t *testing.T) os.FileMode {
	p := filepath.Join(t.TempDir(), "u")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o777)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return 0o777 &^ fi.Mode().Perm()
}
