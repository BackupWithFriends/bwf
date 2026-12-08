//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package tray

import "os"

// lockFile only opens the file on systems without a lock this package
// knows how to take: a second tray is then not prevented.
func lockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}
