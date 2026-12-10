// Package macsvc runs the CI job macos-service (contracts §35.10) as a
// test, so that it can also run by hand through the os-debug workflow:
// it builds both macOS packages from this checkout and runs
// macos-service.sh, which installs the system package on this Mac.
// Only on a GitHub Actions macOS runner; skipped everywhere else.
package macsvc

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMacOSService(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("installs bwf for all users: only on a GitHub Actions macOS runner")
	}
	work := t.TempDir()
	in := filepath.Join(work, "inputs")
	logs := filepath.Join(work, "logs")
	run := func(dir, name string, args ...string) bool {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		t.Logf("%s %q:\n%s", name, args, out)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return false
		}
		return true
	}
	if !run(".", "sh", "inputs.sh", in) || !run(in, "sh", "packaging/macos/build-pkg.sh") {
		return
	}
	pkgs, _ := filepath.Glob(filepath.Join(in, "out", "*.pkg"))
	t.Logf("packages: %q", pkgs)
	sys, _ := filepath.Glob(filepath.Join(in, "out", "*-macos-system.pkg"))
	usr, _ := filepath.Glob(filepath.Join(in, "out", "*-macos-user.pkg"))
	if len(sys) != 1 || len(usr) != 1 {
		t.Fatal("not one system and one user package")
	}
	run(".", "bash", "macos-service.sh", sys[0], usr[0], logs)
	entries, _ := os.ReadDir(logs)
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(logs, e.Name()))
		if len(b) > 20000 {
			b = b[len(b)-20000:]
		}
		t.Logf("---- %s\n%s", e.Name(), b)
	}
}
