package main

import (
	"net"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// TestAdminOnly: in a system install, a caller who is not an
// administrator gets the status, and for anything else the daemon's 403
// message and exit status 1 (contracts §35.4).
func TestAdminOnly(t *testing.T) {
	socket, _ := startDaemonWith(t, func(c *daemon.Config) {
		c.SystemInstall = true
		c.PeerAdmin = func(net.Conn) bool { return false }
	})
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "This server:") || !strings.Contains(out, "No friends yet.") {
		t.Errorf("status: %d %q %q", code, out, errs)
	}
	for _, args := range [][]string{{"settings"}, {"set", "list"}, {"invite", "--quota", "1G"}, {"web", "token"}} {
		code, _, errs := runCLI(t, env, "", args...)
		if code != 1 || errs != "bwf: Only an administrator of this computer can do this.\n" {
			t.Errorf("%v: %d %q", args, code, errs)
		}
	}

	// A client installed for all users: the status too.
	socket, _ = startDaemonWith(t, func(c *daemon.Config) {
		c.Mode = "device"
		c.SystemInstall = true
		c.PeerAdmin = func(net.Conn) bool { return false }
	})
	env = map[string]string{"BWF_SOCKET": socket}
	code, out, errs = runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "This client:") {
		t.Errorf("client status: %d %q %q", code, out, errs)
	}
	code, _, errs = runCLI(t, env, "", "backup")
	if code != 1 || errs != "bwf: Only an administrator of this computer can do this.\n" {
		t.Errorf("client backup: %d %q", code, errs)
	}
}
