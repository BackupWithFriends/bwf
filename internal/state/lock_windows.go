//go:build windows

package state

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// errSharingViolation is ERROR_SHARING_VIOLATION.
const errSharingViolation syscall.Errno = 32

// lockFile opens path with a share mode of 0, so that no other handle can
// open it until this one is closed. Windows releases it when the process
// exits.
func lockFile(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("state: lock file name: %w", err)
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, // no sharing: this is the lock
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0)
	if err != nil {
		if errors.Is(err, errSharingViolation) {
			return nil, fmt.Errorf("%w (%s is locked)", ErrLocked, path)
		}
		return nil, fmt.Errorf("state: lock %s: %w", path, err)
	}
	return os.NewFile(uintptr(h), path), nil
}

// unlockFile is a no-op here: closing the file releases the lock, and
// child processes do not inherit it.
func unlockFile(f *os.File) error { return nil }
