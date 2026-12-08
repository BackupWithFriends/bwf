//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package state

import (
	"syscall"
	"testing"
)

// TestUnlockWithDuplicateDescriptor: a child process forked by another
// goroutine holds a duplicate of the lock's descriptor until it execs.
// Unlock must release the lock even then, so that the next LockDir in
// this process (a restarted daemon) succeeds at once.
func TestUnlockWithDuplicateDescriptor(t *testing.T) {
	dir := t.TempDir()
	l, err := LockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := syscall.Dup(int(l.f.Fd())) // the forked child's copy
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dup)
	if err := l.Unlock(); err != nil {
		t.Fatal(err)
	}
	l2, err := LockDir(dir)
	if err != nil {
		t.Fatalf("LockDir after Unlock while a duplicate is open: %v", err)
	}
	l2.Unlock()
}
