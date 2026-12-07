package main

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/rendezvous"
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
		c.EnrolKDF = &pairing.EnrolKDFParams{Time: 1, MemoryKiB: 64, Threads: 1}
	})
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "device", "list")
	if code != 0 || !strings.Contains(out, "No devices") {
		t.Fatalf("device list: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "", "device", "add", "laptop-a", "--no-wait")
	if code != 0 || !strings.Contains(out, "Device code for laptop-a:") || !regexp.MustCompile(`bwf enrol [0-9a-z]{5}-[0-9a-z]{5}@`).MatchString(out) {
		t.Fatalf("device add: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "devices")
	if code != 0 || !strings.Contains(out, "laptop-a  waiting") {
		t.Fatalf("devices: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "Devices: 0") || !strings.Contains(out, "pending: laptop-a (waiting)") {
		t.Fatalf("status: %d %q", code, out)
	}
	code, _, errs = runCLI(t, env, "", "device", "cancel", "laptop-a")
	if code != 0 {
		t.Fatalf("device cancel: %d %q", code, errs)
	}
	for _, args := range [][]string{{"enrol", "status"}, {"backup"}, {"ls", "latest"}} {
		code, _, errs = runCLI(t, env, "", args...)
		if code != 1 || !strings.Contains(errs, "This is a box. Run this on the device.") {
			t.Errorf("%v on a box: %d %q", args, code, errs)
		}
	}
	code, _, errs = runCLI(t, env, "", "snapshots")
	if code != 2 {
		t.Errorf("snapshots without a set on a box: %d %q", code, errs)
	}
	code, out, errs = runCLI(t, env, "", "settings", "--local-endpoint", "192.168.1.5:41820", "--device-cap", "100G", "--alert-device-backup-old", "14")
	if code != 0 || !strings.Contains(out, "local endpoint   192.168.1.5:41820") || !strings.Contains(out, "device cap") {
		t.Fatalf("settings: %d %q %q", code, out, errs)
	}
}

// TestDeviceCommandsOnADevice: the device's own commands, and the box's
// answered with wrong_role.
func TestDeviceCommandsOnADevice(t *testing.T) {
	socket, _ := startDaemonWith(t, func(c *daemon.Config) { c.Mode = "device" })
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "This device:") || !strings.Contains(out, "not connected to a box yet") {
		t.Fatalf("status: %d %q %q", code, out, errs)
	}
	src := t.TempDir()
	code, out, errs = runCLI(t, env, "", "backup", "edit", "--source", src, "--every", "12h", "--at", "11:00")
	if code != 0 || !strings.Contains(out, src) {
		t.Fatalf("backup edit: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "enrol", "status")
	if code != 1 && !strings.Contains(out, "none") {
		t.Fatalf("enrol status: %d %q", code, out)
	}
	code, _, errs = runCLI(t, env, "", "enrol", "not-a-code", "")
	if code == 0 {
		t.Fatalf("enrol with garbage: %q", errs)
	}
	for _, args := range [][]string{{"device", "list"}, {"invite", "--quota", "1G"}, {"set", "list"}} {
		code, _, errs = runCLI(t, env, "", args...)
		if code != 1 || !strings.Contains(errs, "This is a device") {
			t.Errorf("%v on a device: %d %q", args, code, errs)
		}
	}
}
