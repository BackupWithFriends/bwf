package tray

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
)

// Single instance (contracts §26.12.3): one tray per daemon socket.

// ErrAlreadyRunning: another bwf-tray holds the lock for this socket.
var ErrAlreadyRunning = errors.New("bwf-tray is already running for this bwfd")

// LockPath is <cacheDir>/bwf/tray-<first 16 hex of SHA-256 of the
// socket path>.lock.
func LockPath(cacheDir, socket string) string {
	sum := sha256.Sum256([]byte(socket))
	return filepath.Join(cacheDir, "bwf", "tray-"+hex.EncodeToString(sum[:])[:16]+".lock")
}

// Lock takes the lock at path without waiting (directory 0700, file
// 0600). It returns ErrAlreadyRunning while another holder has it. The
// lock lasts until release is called or the process ends.
func Lock(path string) (release func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := lockFile(path)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}
