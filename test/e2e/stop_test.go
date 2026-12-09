package e2e

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/testnet"
	"github.com/backupwithfriends/bwf/internal/tray"
)

// TestStopRealBwfd: the tray's stop (tray.StopBwfd: "Stop bwf" and
// bwf-tray --stop-bwfd, owner decision after M8) against the real bwfd
// binary in device mode: it asks over the socket, bwfd exits with status
// 0 within the grace time (no SIGKILL), and the socket is gone. A new
// device's data directory got its own ports (ports.go), stored.
func TestStopRealBwfd(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bwfd")
	build := exec.Command("go", "build", "-o", bin, "./cmd/bwfd")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/bwfd: %v\n%s", err, out)
	}
	sockDir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "s.sock")
	ip := testnet.Addr(t)
	web := net.JoinHostPort(ip, testnet.Port(t, ip))
	cmd := exec.Command(bin, "--mode", "client", "--data", filepath.Join(tmp, "data"), "--socket", socket,
		"--udp-port", "0", "--rendezvous", w.rvAddr, "--web", web)
	cmd.Env = append(os.Environ(), "BWF_DATA=", "BWF_SOCKET=", "BWF_WEB=", "BWF_MODE=", "BWF_UDP_PORT=")
	logs := &syncWriter{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	})
	api := localapi.NewClient(socket)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := api.Status(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("bwfd did not answer:\n%s", logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	set, err := api.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if set.UDPPort == nil || *set.UDPPort < 49152 {
		t.Errorf("a new client's stored UDP port: %v", set.UDPPort)
	}

	res, err := tray.StopBwfd(context.Background(), api, tray.StopGrace, nil)
	if err != nil || res != tray.StopClean {
		t.Fatalf("stop: %v %v\n%s", res, err, logs.String())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("bwfd exited with %v\n%s", err, logs.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StopBwfd returned, but bwfd still runs")
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket after the stop: %v", err)
	}
	// Stopping again: nothing runs.
	if res, err := tray.StopBwfd(context.Background(), api, tray.StopGrace, nil); err != nil || res != tray.StopNotRunning {
		t.Errorf("second stop: %v %v", res, err)
	}
}
