package web

import (
	"os/exec"
	"strings"
	"testing"
)

// TestDepsOfBwfd: bwfd links neither webtest nor its HTML parser.
func TestDepsOfBwfd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	out, err := exec.Command("go", "list", "-deps", "../../cmd/bwfd").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, out)
	}
	deps := string(out)
	if !strings.Contains(deps, "github.com/backupwithfriends/bwf/internal/web\n") {
		t.Error("bwfd does not link the web UI")
	}
	for _, bad := range []string{"internal/web/webtest", "golang.org/x/net/html"} {
		if strings.Contains(deps, bad) {
			t.Errorf("bwfd links %s", bad)
		}
	}
}
