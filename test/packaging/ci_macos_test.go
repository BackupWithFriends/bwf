package packaging

import (
	"strings"
	"testing"
)

// TestMacOSServiceJob: the job macos-service of macos.yml (contracts
// §35.10), its steps and the order of its script's checks.
func TestMacOSServiceJob(t *testing.T) {
	mac := read(t, ".github/workflows/macos.yml")
	job := jobBlock(t, mac, "macos-service")
	cond := "if: github.event_name != 'pull_request'\n"
	if strings.Count(mac, "if: github.event_name") != 1 {
		t.Error("macos.yml: another condition on the event")
	}
	inOrder(t, "macos-service", job, "actions/checkout@", "actions/setup-go@", "name: Build both macOS packages",
		"name: Install the system package and check the bwfd LaunchDaemon", "name: Upload logs")
	for _, want := range []string{"runs-on: macos-latest", cond, "continue-on-error: ${{ !startsWith(github.ref, 'refs/tags/v') }}", "test/macsvc/inputs.sh",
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
	mac := read(t, ".github/workflows/macos.yml")
	test := jobBlock(t, mac, "test")
	inOrder(t, "macos.yml test", test, "runs-on: macos-latest", "scripts/ci-restic.sh darwin arm64", "go vet $OS_PKGS",
		"go test -count=1 -race $OS_PKGS", "./internal/launchd/...", "sh scripts/ci-loopback.sh",
		"go test -count=1 ./internal/daemon/... ./internal/testnet/...")
	if !strings.Contains(read(t, ".github/workflows/os-debug.yml"), "scripts/ci-loopback.sh") {
		t.Error("os-debug.yml does not add the loopback aliases")
	}
}
