package daemon

// Choosing the role at start (contracts §24.2.1, §24.18).

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

func roleConfig(t *testing.T, dir, mode string) Config {
	return Config{DataDir: dir, SocketPath: filepath.Join(shortSocketDir(t), "bwfd.sock"), Mode: mode, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// newRoleDaemon makes a daemon (New only) and releases its lock.
func newRoleDaemon(t *testing.T, cfg Config) (*Daemon, error) {
	t.Helper()
	d, err := New(cfg)
	if err == nil {
		d.lock.Unlock()
	}
	return d, err
}

func TestRoleAtStart(t *testing.T) {
	t.Parallel()
	// A new data directory takes the mode; none means box.
	dir := t.TempDir()
	d, err := newRoleDaemon(t, roleConfig(t, dir, ""))
	if err != nil || d.isDevice() {
		t.Fatalf("default: %v, client %v", err, d != nil && d.isDevice())
	}
	b, _ := os.ReadFile(filepath.Join(dir, state.FileName))
	if !strings.Contains(string(b), `"role": "box"`) {
		t.Fatalf("state.json has no server role: %s", b)
	}
	// An empty box converts to a device.
	d, err = newRoleDaemon(t, roleConfig(t, dir, state.RoleDevice))
	if err != nil || !d.isDevice() || !d.convertedToDevice {
		t.Fatalf("convert: %v", err)
	}
	// A device never goes back.
	if _, err := newRoleDaemon(t, roleConfig(t, dir, state.RoleBox)); err == nil || !strings.Contains(err.Error(), "belongs to a client") {
		t.Fatalf("server on a client: %v", err)
	}
	// No mode: the state decides.
	if d, err := newRoleDaemon(t, roleConfig(t, dir, "")); err != nil || !d.isDevice() {
		t.Fatalf("client without a mode: %v", err)
	}
	// Box-only overrides on a device.
	cfg := roleConfig(t, dir, "")
	p := uint16(9000)
	cfg.ForwarderFirstPort = &p
	if _, err := newRoleDaemon(t, cfg); err == nil || !strings.Contains(err.Error(), "not used on a client") {
		t.Fatalf("--forwarder-port on a client: %v", err)
	}
	cfg = roleConfig(t, dir, "")
	age := time.Hour
	cfg.AlertOverrides.SnapshotMaxAge = &age
	if _, err := newRoleDaemon(t, cfg); err == nil {
		t.Fatal("--alert-snapshot-age on a client was accepted")
	}
	if _, err := newRoleDaemon(t, roleConfig(t, dir, "laptop")); err == nil {
		t.Fatal("mode client accepted")
	}
}

// TestNonEmptyBoxRefusesDevice: a box with a set is never converted.
func TestNonEmptyBoxRefusesDevice(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	if _, err := box.api.CreateSet(context.Background(), localapi.SetRequest{Label: ptr("docs"), Sources: &[]string{t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	box.stop()
	if _, err := newRoleDaemon(t, roleConfig(t, box.cfg.DataDir, state.RoleDevice)); err == nil || !strings.Contains(err.Error(), "belongs to a server") {
		t.Fatalf("client on a server with a set: %v", err)
	}
}

// TestDeviceServesItsOwnWebUI: a device serves its own pages (contracts
// §24.13): on loopback by default (the stored setting of a new device),
// behind the first-run setup token like a box, so that another account on
// the laptop cannot choose the admin password without the token from the
// log or the socket.
func TestDeviceServesItsOwnWebUI(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	dev := w.newBox("laptop-a", func(c *Config) {
		withWeb("127.0.0.1:0")(c)
		c.Mode = state.RoleDevice
	})
	// The first free port from 8420 on (owner decision after M8,
	// ports.go; TestNewDevicePortsStored checks the choice).
	if l, err := netip.ParseAddrPort(dev.d.store.Get().Settings.Web.Listen); err != nil ||
		l.Addr() != netip.MustParseAddr("127.0.0.1") || l.Port() < state.DefaultWebPort || l.Port() >= state.DefaultWebPort+deviceWebPorts {
		t.Errorf("a new client stores web listen %v (%v), want 127.0.0.1:8420 or the first free port after it", l, err)
	}
	srv := dev.d.webServer()
	if srv == nil {
		t.Fatal("a client serves no web UI")
	}
	if _, ok := srv.SetupToken(); !ok {
		t.Error("a client's web UI has no setup token before a password is set")
	}
	var ws localapi.WebStatus
	waitFor(t, 10*time.Second, "the client's web UI to listen", func() bool {
		var err error
		ws, err = dev.api.Web(context.Background())
		return err == nil && len(ws.Addresses) > 0
	})
	if ws.Error != "" || !strings.HasPrefix(ws.Addresses[0], "127.0.0.1:") || ws.PasswordSet || ws.SetupComplete {
		t.Fatalf("client web status: %+v", ws)
	}
	// With the stored setting cleared ("" means the default), a device
	// still listens on loopback only, not on every address as a box does.
	// (A daemon without --web or BWF_WEB: only its config is read.)
	noFlag := &Daemon{}
	st := dev.d.store.Get().Clone()
	st.Settings.Web.Listen = ""
	if addr, src := noFlag.webListen(st); addr != state.DefaultDeviceWebListen || src != "default" {
		t.Errorf("a client without a stored listen address resolves %q (%s), want %s", addr, src, state.DefaultDeviceWebListen)
	}
	boxSt := &state.State{}
	if addr, _ := noFlag.webListen(boxSt); addr != ":8420" {
		t.Errorf("a server without a stored listen address resolves %q, want :8420", addr)
	}
}

// TestRoleMismatchMessage: a data directory of the other role says what
// it holds and how to start over, in both directions, without a name
// (contracts §28.1.2).
func TestRoleMismatchMessage(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	box := w.newBox("Bob", nil)
	if _, err := box.api.CreateSet(context.Background(), localapi.SetRequest{Label: ptr("Photos"), Sources: &[]string{t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	box.stop()
	dir := box.cfg.DataDir
	cfg := roleConfig(t, dir, state.RoleDevice)
	cfg.ModeSource = "flag"
	_, err := newRoleDaemon(t, cfg)
	var rm *RoleMismatchError
	if !errors.As(err, &rm) {
		t.Fatalf("client on a server: %v", err)
	}
	for _, want := range []string{"belongs to a server, not a client: " + rm.Dir + " holds 1 backup set", "(--mode client)",
		"start bwfd without --mode client", "sudo systemctl start bwfd", "rename the folder " + rm.Dir, rm.Dir + "-server-old", "old folder stays"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("server message lacks %q:\n%s", want, err)
		}
	}
	for _, name := range []string{"Bob", "Photos"} {
		if strings.Contains(err.Error(), name) {
			t.Errorf("server message names %q:\n%s", name, err)
		}
	}
	if !filepath.IsAbs(rm.Dir) {
		t.Errorf("Dir %q is not absolute", rm.Dir)
	}

	ddir := t.TempDir()
	if _, err := newRoleDaemon(t, roleConfig(t, ddir, state.RoleDevice)); err != nil {
		t.Fatal(err)
	}
	cfg = roleConfig(t, ddir, state.RoleBox)
	cfg.ModeSource = "env"
	_, err = newRoleDaemon(t, cfg)
	if !errors.As(err, &rm) {
		t.Fatalf("server on a client: %v", err)
	}
	for _, want := range []string{"belongs to a client, not a server", "a client not connected to a server yet", "(BWF_MODE=server)",
		"start bwfd with --mode client", "rename the folder " + rm.Dir, rm.Dir + "-client-old"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("client message lacks %q:\n%s", want, err)
		}
	}
}
