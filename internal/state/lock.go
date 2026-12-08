package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LockFileName is the lock file in the data directory.
const LockFileName = "bwfd.lock"

// ErrLocked means another process holds the data directory's lock.
var ErrLocked = errors.New("another bwfd is already running with this data directory")

// DirLock is an exclusive lock on a data directory, held for as long as one
// bwfd uses it. Two daemons on one state.json would each keep their own
// copy in memory and overwrite each other's changes, so the second one
// must not start.
//
// The lock belongs to the open file: the operating system releases it when
// the process exits, however it exits, so a crash never leaves a stale
// lock. The file itself stays and holds nothing.
type DirLock struct {
	f *os.File
}

// LockDir takes the exclusive lock on dataDir (creating the directory and
// the lock file if needed). It fails at once with an error wrapping
// ErrLocked if another process, or another DirLock in this process, holds
// it.
func LockDir(dataDir string) (*DirLock, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("state: create data directory: %w", err)
	}
	f, err := lockFile(filepath.Join(dataDir, LockFileName))
	if err != nil {
		return nil, err
	}
	return &DirLock{f: f}, nil
}

// Unlock releases the lock. It is safe to call more than once.
func (l *DirLock) Unlock() error {
	if l == nil || l.f == nil {
		return nil
	}
	// Release explicitly, then close (see unlockFile).
	err := errors.Join(unlockFile(l.f), l.f.Close())
	l.f = nil
	return err
}
