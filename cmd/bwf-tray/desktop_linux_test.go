package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckDesktopNoBus: without a reachable session bus (a start from
// SSH or a text console) the Linux tray refuses to start instead of
// running invisibly.
func TestCheckDesktopNoBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "no-bus"))
	err := checkDesktop()
	if err == nil || !strings.Contains(err.Error(), "needs a desktop session") {
		t.Fatalf("checkDesktop without a bus: %v", err)
	}
	if _, err := newBackend(nil); err == nil {
		t.Fatal("newBackend without a bus succeeded")
	}
}
