//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package state

import (
	"fmt"
	"os"
)

// lockFile only opens the file on platforms without a lock this package
// knows how to take. bwf is built for Linux, macOS and Windows; on others
// the socket check in the daemon is the only protection.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("state: open lock file: %w", err)
	}
	return f, nil
}
