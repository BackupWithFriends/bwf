package localapi

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestDialFailedWithoutSocket: a failed dial with no file at the socket
// path means "not running" whatever error code the system gave (on
// Windows the tray never started bwfd because the Winsock code was not
// recognised).
func TestDialFailedWithoutSocket(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "bwfd.sock")
	odd := &net.OpError{Op: "dial", Net: "unix", Err: errors.New("some system-specific failure")}
	if !dialFailedWithoutSocket(odd, missing) {
		t.Error("dial failure with no socket file: not treated as not running")
	}
	present := filepath.Join(dir, "present.sock")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if dialFailedWithoutSocket(odd, present) {
		t.Error("dial failure with a socket file present: treated as not running")
	}
	read := &net.OpError{Op: "read", Net: "unix", Err: errors.New("reset")}
	if dialFailedWithoutSocket(read, missing) {
		t.Error("a read error: treated as not running")
	}
	if dialFailedWithoutSocket(errors.New("plain"), missing) {
		t.Error("a non-network error: treated as not running")
	}
}

// TestClientNotRunningNoSocket: the client reports NotRunningError for a
// socket path where nothing exists.
func TestClientNotRunningNoSocket(t *testing.T) {
	c := NewClient(filepath.Join(t.TempDir(), "bwfd.sock"))
	_, err := c.Status(t.Context())
	var nr *NotRunningError
	if !errors.As(err, &nr) {
		t.Fatalf("Status with no socket: %v, want NotRunningError", err)
	}
}
