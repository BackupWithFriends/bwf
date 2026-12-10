//go:build darwin

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestLaunchdForeground: bwfd --service on macOS runs in the foreground
// as launchd starts it (contracts §35.2.2), answers on its socket, and
// stops on SIGTERM with exit status 0, which KeepAlive {SuccessfulExit:
// false} does not restart. The data directory and socket are the
// test's (--data, --socket), so no root is needed.
func TestLaunchdForeground(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "bwfd")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	// A short socket path: $TMPDIR is long on macOS (104-byte limit).
	sockDir, err := os.MkdirTemp("/tmp", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "bwfd.sock")
	data := filepath.Join(dir, "data")
	cmd := exec.Command(exe, "--service", "--data", data, "--socket", sock, "--udp-port", "0", "--web", "off", "--rendezvous", "http://127.0.0.1:9")
	logf, err := os.Create(filepath.Join(dir, "bwfd.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			b, _ := os.ReadFile(logf.Name())
			t.Logf("bwfd's log:\n%s", b)
		}
	}()
	c := localapi.NewClient(sock)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := c.Status(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bwfd does not answer")
		}
		time.Sleep(100 * time.Millisecond)
	}
	fi, err := os.Stat(data)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("data directory: %v %v", fi, err)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o666 {
		t.Errorf("socket: %v %v", fi, err)
	}
	start := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bwfd ended with %v after SIGTERM", err)
		}
		t.Logf("stopped in %v, exit status 0", time.Since(start))
	case <-time.After(30 * time.Second):
		t.Fatal("bwfd did not stop within 30 s of SIGTERM")
	}
}
