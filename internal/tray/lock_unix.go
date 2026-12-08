//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package tray

import (
	"errors"
	"os"
	"syscall"
)

// lockFile opens path and takes a non-blocking exclusive flock on it
// (internal/state's technique). flock locks belong to the open file
// description, so a second open conflicts even inside one process.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return f, nil
}
