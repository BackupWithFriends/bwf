package daemon

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

func systemInstall(c *Config) {
	c.SystemInstall = true
	c.PeerAdmin = func(net.Conn) bool { return true }
}

// wantConflict checks a 409 answer whose message contains want.
func wantConflict(t *testing.T, what string, err error, want string) {
	t.Helper()
	var ae *localapi.APIError
	if !errors.As(err, &ae) || ae.Status != 409 || !strings.Contains(ae.Message, want) {
		t.Errorf("%s: %v, want 409 with %q", what, err, want)
	}
}

// TestRoleChoice: a system install's empty server offers the choice,
// becomes a client over the local API, stops with a *RestartError and
// starts again as a client, which keeps the role without --mode
// (contracts §35.7).
func TestRoleChoice(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	b := w.newBox("Laptop", systemInstall)
	ctx := context.Background()
	if s := b.status(); !s.RoleChoice || s.Role != state.RoleBox {
		t.Fatalf("a new system install: role %q, role_choice %v", s.Role, s.RoleChoice)
	}
	if r, err := b.api.SetRole(ctx, state.RoleBox); err != nil || r.Restarting || r.Role != state.RoleBox {
		t.Fatalf("server on a server: %+v %v", r, err)
	}
	if _, err := b.api.SetRole(ctx, "client"); err == nil {
		t.Error(`role "client" was accepted: the API says "device"`)
	}
	r, err := b.api.SetRole(ctx, state.RoleDevice)
	if err != nil || !r.Restarting || r.Role != state.RoleDevice {
		t.Fatalf("client: %+v %v", r, err)
	}
	err = <-b.done
	b.cancel()
	b.cancel = nil
	var re *RestartError
	if !errors.As(err, &re) || re.Mode != state.RoleDevice {
		t.Fatalf("Run after the choice: %v", err)
	}
	b.cfg.Mode, b.cfg.ModeSource = re.Mode, ModeChoice
	b.start()
	if s := b.status(); s.Role != state.RoleDevice || s.RoleChoice {
		t.Fatalf("after the restart: role %q, role_choice %v", s.Role, s.RoleChoice)
	}
	if r, err := b.api.SetRole(ctx, state.RoleDevice); err != nil || r.Restarting {
		t.Errorf("client on a client: %+v %v", r, err)
	}
	_, err = b.api.SetRole(ctx, state.RoleBox)
	wantConflict(t, "server on a client", err, "cannot become a server")

	// A later start without --mode (the service's) stays a client.
	b.stop()
	b.cfg.Mode, b.cfg.ModeSource = "", ""
	b.start()
	if s := b.status(); s.Role != state.RoleDevice || s.RoleChoice {
		t.Errorf("the next start: role %q, role_choice %v", s.Role, s.RoleChoice)
	}
}

// TestRoleChoiceRefused: no choice outside a system install, with
// --mode, or once the server holds something; a server that stopped
// being empty before the restart stays a server.
func TestRoleChoiceRefused(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	ctx := context.Background()

	plain := w.newBox("Plain", nil)
	if plain.status().RoleChoice {
		t.Error("role_choice outside a system install")
	}
	_, err := plain.api.SetRole(ctx, state.RoleDevice)
	wantConflict(t, "outside a system install", err, "Only an all-users install")

	fixed := w.newBox("Fixed", func(c *Config) { systemInstall(c); c.Mode = state.RoleBox })
	if fixed.status().RoleChoice {
		t.Error("role_choice with --mode server")
	}
	_, err = fixed.api.SetRole(ctx, state.RoleDevice)
	wantConflict(t, "with --mode server", err, "--mode server")

	full := w.newBox("Full", systemInstall)
	if _, err := full.api.CreateInvite(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if full.status().RoleChoice {
		t.Error("role_choice on a server with an invite")
	}
	_, err = full.api.SetRole(ctx, state.RoleDevice)
	wantConflict(t, "with an invite", err, "only an empty server")

	// The choice's restart finds the server no longer empty.
	full.stop()
	full.cfg.Mode, full.cfg.ModeSource = state.RoleDevice, ModeChoice
	full.start()
	if s := full.status(); s.Role != state.RoleBox {
		t.Errorf("a server that is no longer empty became %q", s.Role)
	}
}
