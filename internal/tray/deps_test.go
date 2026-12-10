package tray

import (
	"os/exec"
	"strings"
	"testing"
)

// TestDeps: bwfd and bwf link neither the tray library, godbus, the
// tray packages nor the test fake; internal/tray does not link the tray
// library (contracts §26.3, §26.14.2). Checked for every system the
// programs are built for, since systray's files differ per system.
func TestDeps(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	deps := func(goos, pkg string) string {
		cmd := exec.Command("go", "list", "-deps", pkg)
		cmd.Env = append(cmd.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list %s for %s: %v: %s", pkg, goos, err, out)
		}
		return string(out)
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, pkg := range []string{"../../cmd/bwfd", "../../cmd/bwf"} {
			d := deps(goos, pkg)
			for _, bad := range []string{"fyne.io/systray", "github.com/godbus/dbus", "github.com/backupwithfriends/bwf/internal/tray",
				"github.com/backupwithfriends/bwf/internal/localapi/localapitest"} {
				if strings.Contains(d, bad) {
					t.Errorf("%s on %s links %s", pkg, goos, bad)
				}
			}
		}
		d := deps(goos, ".")
		for _, bad := range []string{"fyne.io/systray", "github.com/godbus/dbus", "internal/tray/icongen", "localapitest"} {
			if strings.Contains(d, bad) {
				t.Errorf("internal/tray on %s links %s", goos, bad)
			}
		}
		if !strings.Contains(deps(goos, "../../cmd/bwf"), "github.com/backupwithfriends/bwf/internal/browser\n") {
			t.Errorf("bwf on %s does not link internal/browser (the test would prove nothing)", goos)
		}
	}
	// The tray program does link the library, so the test above can fail.
	if !strings.Contains(deps("linux", "../../cmd/bwf-tray"), "fyne.io/systray\n") {
		t.Error("bwf-tray does not link fyne.io/systray")
	}
}

// TestImportRules: the import table of contracts §26.3 (internal
// packages and modules; the standard library is free).
func TestImportRules(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	const m = "github.com/backupwithfriends/bwf/"
	allowed := map[string][]string{
		"internal/browser": {"golang.org/x/sys/windows"},
		"internal/tray": {m + "internal/localapi", m + "internal/browser", m + "internal/tray/icons", m + "internal/bwfdlog", "golang.org/x/sys/windows/registry", "golang.org/x/sys/windows",
			"golang.org/x/sys/windows/svc", "golang.org/x/sys/windows/svc/mgr"}, // the bwfd service (contracts §35.9)
		"internal/bwfdlog":               nil,
		"internal/tray/icons":            nil,
		"internal/tray/icongen":          nil,
		"internal/localapi/localapitest": {m + "internal/localapi"},
		"cmd/bwf-tray": {m + "internal/tray", m + "internal/tray/icons", m + "internal/localapi", m + "internal/version", "fyne.io/systray", "github.com/godbus/dbus/v5",
			"golang.org/x/sys/windows"}, // the balloon notifier (contracts §28.6.2)
	}
	for pkg, ok := range allowed {
		for _, goos := range []string{"linux", "windows", "darwin"} {
			cmd := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, "../../"+pkg)
			cmd.Env = append(cmd.Environ(), "GOOS="+goos, "CGO_ENABLED=1")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go list %s: %v: %s", pkg, err, out)
			}
			for _, imp := range strings.Fields(string(out)) {
				first, _, _ := strings.Cut(imp, "/")
				if !strings.Contains(first, ".") {
					continue // the standard library
				}
				found := false
				for _, a := range ok {
					found = found || imp == a
				}
				if !found {
					t.Errorf("%s (%s) imports %s", pkg, goos, imp)
				}
			}
		}
	}
}
