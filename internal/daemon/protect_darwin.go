//go:build darwin

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// protectDataDir makes the data directory if needed, mode 0700, owned
// by the account bwfd runs as, the service account (contracts §35.5). A
// failure stops the start.
func protectDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		if err := os.Lchown(dir, os.Geteuid(), -1); err != nil {
			return fmt.Errorf("%s belongs to user id %d, not to bwfd's account: %w", dir, st.Uid, err)
		}
	}
	return os.Chmod(dir, 0o700)
}

// prepareSocketDir makes the socket's directory (contracts §35.5):
// /var/run/bwf is cleared at boot, so bwfd makes it at each start, mode
// 0755. Another directory given with --socket is made if missing but
// its mode is left alone.
func prepareSocketDir(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if dir == filepath.Dir(localapi.SystemSocket()) {
		return os.Chmod(dir, 0o755)
	}
	return nil
}

// protectSocket: the socket's mode (systemSocketMode) is set when it is
// made (listenSocket).
func protectSocket(string) error { return nil }

// systemSocketMode is a system install's socket mode on macOS: everyone
// may connect, and bwfd decides by the caller's account what it may do
// (contracts §35.4).
const systemSocketMode os.FileMode = 0o666

// dataDirProtection says what is wrong with the data directory (contracts
// §35.8): it must be 0700 and owned by bwfd's account. "" when right.
func dataDirProtection(dir string) (string, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Sprintf("it belongs to user id %d, not to bwfd's account", st.Uid), nil
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Sprintf("its mode is %04o: other accounts may read it", fi.Mode().Perm()), nil
	}
	return "", nil
}
