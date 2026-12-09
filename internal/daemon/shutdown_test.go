package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// TestShutdownDevice: POST /v1/shutdown answers the daemon's process id,
// then Run returns without an error and the socket is gone, as after
// SIGTERM; a second request after that finds no daemon.
func TestShutdownDevice(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	dev := w.newBox("laptop", func(c *Config) {
		withWeb("127.0.0.1:0")(c)
		c.Mode = state.RoleDevice
	})
	resp, err := dev.api.Shutdown(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if resp.PID != os.Getpid() {
		t.Errorf("pid %d, want %d", resp.PID, os.Getpid())
	}
	select {
	case err := <-dev.done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon did not stop")
	}
	dev.cancel = nil // stopped already
	if _, err := os.Lstat(dev.cfg.SocketPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
	var nr *localapi.NotRunningError
	if _, err := dev.api.Status(context.Background()); !errors.As(err, &nr) {
		t.Errorf("status after the stop: %v", err)
	}
}

// TestShutdownBoxRefused: a box answers 409 wrong_role and keeps running.
func TestShutdownBoxRefused(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	box := w.newBox("Home", nil)
	_, err := box.api.Shutdown(context.Background())
	var ae *localapi.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || ae.Code != localapi.CodeWrongRole || ae.Message != msgStopBox {
		t.Fatalf("shutdown on a server: %v", err)
	}
	select {
	case err := <-box.done:
		t.Fatalf("the server stopped: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	box.status()
}
