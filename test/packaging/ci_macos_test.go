package packaging

import (
	"regexp"
	"strings"
	"testing"
)

// TestMacOSServiceJob: the CI job macos-service (contracts §35.10) and
// the order of its script's checks.
func TestMacOSServiceJob(t *testing.T) {
	ci := read(t, ".github/workflows/ci.yml")
	i := strings.Index(ci, "\n  macos-service:")
	if i < 0 {
		t.Fatal("no macos-service job")
	}
	// To the next job (a line indented by two spaces).
	job := ci[i+1:]
	if loc := regexp.MustCompile(`\n  [a-z#]`).FindStringIndex(job); loc != nil {
		job = job[:loc[0]]
	}
	cond := "if: github.event_name != 'pull_request' && (github.ref == 'refs/heads/main' || github.event_name == 'workflow_dispatch')"
	for _, want := range []string{"runs-on: macos-latest", cond, "continue-on-error: true", "test/macsvc/inputs.sh",
		"packaging/macos/build-pkg.sh", "test/macsvc/macos-service.sh", "-macos-system.pkg", "-macos-user.pkg", "if: always()", "macos-service-logs"} {
		if !strings.Contains(job, want) {
			t.Errorf("macos-service lacks %q", want)
		}
	}
	sh := read(t, "test/macsvc/macos-service.sh")
	last := -1
	for _, s := range []string{`sudo installer -pkg "$SYSPKG" -target /`, `"755 root:wheel"`, "wait_state running running", `[ "$who" = root ]`,
		"status_ok admin", "sysadminctl -addUser", "status_ok standard sudo -H -u", `"$BWF" invite --quota 1G`,
		"Only an administrator of this computer can do this", "--listapps", `service account "$USER_NAME"`, "rm -rf /var/run/bwf",
		"an upgrade keeps the account", "service account root", `launchctl kill 15 "system/$LABEL"`, "last exit code = 0",
		`launchctl kickstart "system/$LABEL"`, "the log rotated at the start", `sudo installer -pkg "$USERPKG"`,
		"bwf is already installed for all users", `pass "bootout"`, `sudo sh "$HELPER/uninstall.sh"`, "state.json",
		"bwf is already installed for a user", "Resources/uninstall.sh"} {
		k := strings.Index(sh, s)
		if k < 0 || k < last {
			t.Errorf("macos-service.sh: %q missing or out of order", s)
			continue
		}
		last = k
	}
}

// TestMacOSTestStep: the macOS test step adds the loopback aliases the
// daemon tests use (internal/testnet) before it runs them.
func TestMacOSTestStep(t *testing.T) {
	ci := read(t, ".github/workflows/ci.yml")
	a := strings.Index(ci, "scripts/ci-loopback.sh")
	d := strings.Index(ci, "./internal/daemon/...")
	if a < 0 || d < a {
		t.Errorf("ci.yml: no loopback aliases before the macOS daemon tests (%d, %d)", a, d)
	}
	if !strings.Contains(read(t, ".github/workflows/os-debug.yml"), "scripts/ci-loopback.sh") {
		t.Error("os-debug.yml does not add the loopback aliases")
	}
}
