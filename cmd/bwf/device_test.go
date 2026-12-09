package main

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
)

// testRendezvous runs a rendezvous without echo ports.
func testRendezvous(t *testing.T) string {
	t.Helper()
	srv, err := rendezvous.NewServer(rendezvous.Config{EchoAddrs: []string{}, RatePerSecond: -1, EchoRatePerSecond: -1})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(srv)
	t.Cleanup(func() { hs.Close(); srv.Close() })
	return hs.URL
}

// TestDeviceCommandsOnABox: the box's device commands, and the device's
// commands answered with the daemon's wrong_role message.
func TestDeviceCommandsOnABox(t *testing.T) {
	rv := testRendezvous(t)
	socket, _ := startDaemonWith(t, func(c *daemon.Config) {
		c.Rendezvous = rv
	})
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "client", "list")
	if code != 0 || !strings.Contains(out, "No clients") {
		t.Fatalf("client list: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "", "client", "add", "laptop-a", "--no-wait")
	if code != 0 || !strings.Contains(out, "Connection code for laptop-a:") || !regexp.MustCompile(`bwf connect bwfdev1:[a-z2-7]{52}@`).MatchString(out) {
		t.Fatalf("client add: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "clients")
	if code != 0 || !strings.Contains(out, "laptop-a  waiting") {
		t.Fatalf("clients: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "Clients: 0") || !strings.Contains(out, "pending: laptop-a (waiting for the client)") {
		t.Fatalf("status: %d %q", code, out)
	}
	code, _, errs = runCLI(t, env, "", "client", "cancel", "laptop-a")
	if code != 0 {
		t.Fatalf("client cancel: %d %q", code, errs)
	}
	for _, args := range [][]string{{"connect", "status"}, {"backup"}, {"ls", "latest"}} {
		code, _, errs = runCLI(t, env, "", args...)
		if code != 1 || !strings.Contains(errs, "This is a server. Run this on the client.") {
			t.Errorf("%v on a server: %d %q", args, code, errs)
		}
	}
	code, _, errs = runCLI(t, env, "", "snapshots")
	if code != 2 {
		t.Errorf("snapshots without a set on a server: %d %q", code, errs)
	}
	code, out, errs = runCLI(t, env, "", "settings", "--local-endpoint", "192.168.1.5:41820", "--client-cap", "100G", "--alert-client-backup-old", "14")
	if code != 0 || !strings.Contains(out, "local endpoint   192.168.1.5:41820") || !strings.Contains(out, "client cap") {
		t.Fatalf("settings: %d %q %q", code, out, errs)
	}
}

// TestDeviceCommandsOnADevice: the device's own commands, and the box's
// answered with wrong_role.
func TestDeviceCommandsOnADevice(t *testing.T) {
	socket, _ := startDaemonWith(t, func(c *daemon.Config) { c.Mode = "device" })
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "This client:") || !strings.Contains(out, "not connected to a server yet") {
		t.Fatalf("status: %d %q %q", code, out, errs)
	}
	src := t.TempDir()
	code, out, errs = runCLI(t, env, "", "backup", "edit", "--source", src, "--every", "12h", "--at", "11:00")
	if code != 0 || !strings.Contains(out, src) {
		t.Fatalf("backup edit: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "connect", "status")
	if code != 1 && !strings.Contains(out, "none") {
		t.Fatalf("connect status: %d %q", code, out)
	}
	code, _, errs = runCLI(t, env, "", "connect", "not-a-code", "")
	if code == 0 {
		t.Fatalf("connect with garbage: %q", errs)
	}
	for _, args := range [][]string{{"client", "list"}, {"invite", "--quota", "1G"}, {"set", "list"}} {
		code, _, errs = runCLI(t, env, "", args...)
		if code != 1 || !strings.Contains(errs, "This is a client") {
			t.Errorf("%v on a client: %d %q", args, code, errs)
		}
	}
}
