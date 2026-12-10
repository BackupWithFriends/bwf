//go:build windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// TestRunas makes a standard local account and runs whoami as it through
// the helper. It changes the computer's accounts, so it runs only on a
// CI runner (GITHUB_ACTIONS=true), elevated.
func TestRunas(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" || !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("makes a local account: CI runners only, elevated")
	}
	exe := filepath.Join(t.TempDir(), "runas.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	b := make([]byte, 4)
	rand.Read(b)
	user, pw := "bwfrunas", "Bw1!"+hex.EncodeToString(b) // 12 characters: net user does not ask
	exec.Command("net", "user", user, "/delete").Run()
	if out, err := exec.Command("net", "user", user, pw, "/add").CombinedOutput(); err != nil {
		t.Fatalf("net user: %v %s", err, out)
	}
	defer exec.Command("net", "user", user, "/delete").Run()
	dir := `C:\Users\Public\bwfrunas`
	os.MkdirAll(dir, 0o777)
	defer os.RemoveAll(dir)
	// Everyone may write there.
	if out, err := exec.Command("icacls", dir, "/grant", "*S-1-5-11:(OI)(CI)M").CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v %s", err, out)
	}
	out, err := exec.Command(exe, "-user", user, "-password", pw, "-dir", dir, "whoami", "/groups").CombinedOutput()
	t.Logf("whoami as %s: %v\n%s", user, err, out)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ToLower(string(out))
	if !strings.Contains(text, "s-1-5-32-545") { // BUILTIN\Users
		t.Error("not a member of Users")
	}
	if strings.Contains(text, "s-1-5-32-544") { // BUILTIN\Administrators
		t.Error("an administrator")
	}
	// The exit status is the program's.
	err = exec.Command(exe, "-user", user, "-password", pw, "-dir", dir, "cmd.exe", "/c", "exit 7").Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 7 {
		t.Errorf("exit status: %v", err)
	}
}
