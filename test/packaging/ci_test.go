package packaging

import (
	"regexp"
	"strings"
	"testing"
)

// TestCIWorkflow reads .github/workflows/ci.yml as text (contracts
// §28.8.4). The workflow has not run (no push); this keeps its shape.
func TestCIWorkflow(t *testing.T) {
	ci := read(t, ".github/workflows/ci.yml")
	for _, want := range []string{"ubuntu-latest", "windows-latest", "macos-latest",
		"workflow_dispatch", "pull_request", "cancel-in-progress: true", "fail-fast: false",
		"contents: read", "scripts/ci-restic.sh", "BWF_RESTIC",
		"go-version-file: go.mod", "actions/upload-artifact"} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml lacks %q", want)
		}
	}
	if strings.Contains(ci, "secrets.") {
		t.Error("ci.yml uses secrets")
	}
	if !strings.Contains(ci, "\npermissions:\n  contents: read\n\n") {
		t.Error("ci.yml: permissions must be contents: read only")
	}
	// Every action is pinned to a commit.
	for _, m := range regexp.MustCompile(`uses: (\S+)`).FindAllStringSubmatch(ci, -1) {
		if !regexp.MustCompile(`@[0-9a-f]{40}$`).MatchString(m[1]) {
			t.Errorf("action %s is not pinned to a commit", m[1])
		}
	}

	// No -race on the Windows test step.
	i := strings.Index(ci, "name: go test (Windows")
	if i < 0 {
		t.Fatal("no Windows test step")
	}
	step := ci[i:]
	if j := strings.Index(step[1:], "- name:"); j >= 0 {
		step = step[:j+1]
	}
	if strings.Contains(step, "-race") {
		t.Errorf("-race on the Windows step:\n%s", step)
	}
	// Every package on Windows, required (DECISIONS.md, "CI": the daemon
	// step is no longer informational).
	if !strings.Contains(step, "go test -count=1 ./internal/... ./cmd/...") {
		t.Errorf("the Windows step does not test every package:\n%s", step)
	}
	if strings.Contains(ci, "internal/daemon on Windows (informational") {
		t.Error("the informational internal/daemon step is back")
	}

	// The smoke job's steps, in order.
	smoke := ci[strings.Index(ci, "windows-smoke:"):]
	last := -1
	for _, s := range []string{"Build bwfd", "restic.exe next to them", "Start bwfd", "bwf status", "bwf doctor", "bwf web", "--stop-bwfd"} {
		k := strings.Index(smoke, s)
		if k < 0 || k < last {
			t.Errorf("smoke step %q missing or out of order", s)
			continue
		}
		last = k
	}
	for _, s := range []string{"-H=windowsgui", "CGO_ENABLED", "--mode", "doctor --json", "WaitForExit(40000)", "bwfd.log"} {
		if !strings.Contains(smoke, s) {
			t.Errorf("smoke job lacks %q", s)
		}
	}
}

// TestCIResticScript: the script reads the pin file and names no other
// version of restic.
func TestCIResticScript(t *testing.T) {
	sh := read(t, "scripts/ci-restic.sh")
	pins := read(t, "packaging/restic/restic-0.18.1.sha256")
	if !strings.Contains(sh, "restic-$version.sha256") || !strings.Contains(sh, "version=0.18.1") {
		t.Error("the script does not read the 0.18.1 pin file")
	}
	for _, m := range regexp.MustCompile(`\b0\.\d+\.\d+\b`).FindAllString(sh, -1) {
		if m != "0.18.1" {
			t.Errorf("the script names version %s", m)
		}
	}
	for _, want := range []string{"curl -fsSL", "sha256sum", "shasum -a 256", "exit 1", "chmod +x"} {
		if !strings.Contains(sh, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	for _, f := range []string{"restic_0.18.1_linux_amd64.bz2", "restic_0.18.1_darwin_arm64.bz2", "restic_0.18.1_windows_amd64.zip"} {
		if !strings.Contains(pins, f) {
			t.Errorf("pin file lacks %s (the runners need it)", f)
		}
	}
}

// TestWindowsSmokeScript: the nine checks, the secret filter, and no
// command that changes anything (contracts §28.8.3).
func TestWindowsSmokeScript(t *testing.T) {
	ps := read(t, "scripts/windows-smoke.ps1")
	for i, want := range []string{
		`Programs\bwf`, "restic 0\\.18\\.1", "Get-Command bwf", `CurrentVersion\Run`, "bwf-tray",
		"status", "doctor", `bwf\bwfd.log`, "Installed apps",
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("check %d: the script lacks %q", i+1, want)
		}
	}
	for _, want := range []string{"Open a new PowerShell window (the installer changed PATH)",
		"Start bwf from the Start menu, then run this script again", "-Tail 20", "exit 1"} {
		if !strings.Contains(ps, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	if !strings.Contains(ps, "-notmatch 'setup_token'") {
		t.Error("the log is not filtered for setup_token")
	}
	for _, m := range regexp.MustCompile(`\b(Set|Remove|New|Add|Clear|Stop|Start|Invoke|Out)-\w+`).FindAllString(ps, -1) {
		if m == "Start-Sleep" || m == "Out-" {
			continue
		}
		t.Errorf("command that may change something: %s", m)
	}
	for i, c := range ps {
		if c > 127 {
			t.Errorf("non-ASCII character at offset %d", i)
			break
		}
	}
}
