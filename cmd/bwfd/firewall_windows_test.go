//go:build windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// TestFirewallNetsh runs the real netsh with a rule of the test's own
// name: add twice leaves one rule for the program, remove twice
// succeeds and leaves none. It needs an elevated administrator (CI
// runners are); skipped otherwise.
func TestFirewallNetsh(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated administrator")
	}
	name := fmt.Sprintf("bwf test (bwfd %d)", os.Getpid())
	exe := `C:\Program Files\bwf test\bwfd.exe`
	defer runNetsh(netshDelete(name))
	var stderr bytes.Buffer
	for i := 0; i < 2; i++ {
		if code := firewallDo("add", name, exe, runNetsh, &stderr); code != 0 {
			t.Fatalf("add %d: exit %d: %s", i, code, stderr.String())
		}
	}
	out, err := runNetsh(append(netshShow(name), "verbose"))
	if err != nil {
		t.Fatalf("show: %v: %s", err, out)
	}
	text := string(out)
	t.Logf("netsh show:\n%s", text)
	if n := strings.Count(text, name); n != 1 {
		t.Errorf("%d rules named %q", n, name)
	}
	for _, want := range []string{exe, "UDP", "In", "Allow"} {
		if !strings.Contains(text, want) {
			t.Errorf("the rule lacks %q", want)
		}
	}
	for i := 0; i < 2; i++ {
		if code := firewallDo("remove", name, exe, runNetsh, &stderr); code != 0 {
			t.Fatalf("remove %d: exit %d: %s", i, code, stderr.String())
		}
	}
	if out, err := runNetsh(netshShow(name)); err == nil {
		t.Errorf("the rule is still there:\n%s", out)
	}
}
