//go:build darwin

package main

import (
	"os"
	"syscall"

	"github.com/backupwithfriends/bwf/internal/launchd"
)

// rotateServiceLog rotates launchd's log of bwfd at a start under
// --service (contracts §35.2.2): launchd opens it before bwfd runs and
// never rotates it.
func rotateServiceLog() error {
	return rotateLog(launchd.LogPath, os.Stderr, func(f *os.File) error {
		if err := syscall.Dup2(int(f.Fd()), 1); err != nil {
			return err
		}
		return syscall.Dup2(int(f.Fd()), 2)
	})
}
