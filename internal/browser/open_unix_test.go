//go:build !windows && !darwin

package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const secretURL = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRET"

// TestOpenNoDesktop: without DISPLAY and WAYLAND_DISPLAY nothing runs.
func TestOpenNoDesktop(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("PATH", t.TempDir()) // no real opener can run
	err := Open(secretURL)
	if err == nil || !strings.Contains(err.Error(), "no desktop session") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("Open without a desktop: %v", err)
	}
}

// TestOpenErrorsHideURL: a fake xdg-open that exits 3, a missing one,
// and one that works; no error names the address. The real xdg-open is
// never run: PATH holds only the fake.
func TestOpenErrorsHideURL(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep program:", err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DISPLAY", ":99")
	if err := Open(secretURL); err == nil || !strings.Contains(err.Error(), "xdg-open") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("missing xdg-open: %v", err)
	}
	got := filepath.Join(dir, "got")
	script := "#!/bin/sh\nprintf '%s' \"$1\" > " + got + "\nexit 3\n"
	if err := os.WriteFile(filepath.Join(dir, "xdg-open"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err = Open(secretURL)
	if err == nil || !strings.Contains(err.Error(), "exit status 3") || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "token") {
		t.Fatalf("xdg-open exiting 3: %v", err)
	}
	if b, _ := os.ReadFile(got); string(b) != secretURL {
		t.Fatalf("the opener got %q", b)
	}
	os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if err := Open(secretURL); err != nil {
		t.Fatalf("a working opener: %v", err)
	}
	// An opener that keeps running is not waited for beyond waitOpener.
	old := waitOpener
	waitOpener = 100 * time.Millisecond
	defer func() { waitOpener = old }()
	os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\nexec "+sleepBin+" 5\n"), 0o755)
	start := time.Now()
	if err := Open(secretURL); err != nil || time.Since(start) > 3*time.Second {
		t.Fatalf("a slow opener: %v after %s", err, time.Since(start))
	}
}
