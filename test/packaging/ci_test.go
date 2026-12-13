package packaging

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The three CI workflows (contracts §28.8, DECISIONS.md "Owner decision:
// CI only for the work being tested (2026-12-10)"): ci.yml on Linux for
// every change but documentation, windows.yml and macos.yml for changes
// to their own code, release tags and by hand.
var ciWorkflows = []string{".github/workflows/ci.yml", ".github/workflows/windows.yml", ".github/workflows/macos.yml"}

// onBlock is a workflow's on: block, to the next top-level key.
func onBlock(t *testing.T, wf string) string {
	t.Helper()
	i := strings.Index(wf, "\non:\n")
	if i < 0 {
		t.Fatal("no on: block")
	}
	on := wf[i+1:]
	if loc := regexp.MustCompile(`\n[a-z]`).FindStringIndex(on[1:]); loc != nil {
		on = on[:loc[0]+1]
	}
	return on
}

// pathList is the list under key (paths or paths-ignore) of the event's
// trigger (push or pull_request) in an on: block, without comments.
func pathList(t *testing.T, on, event, key string) []string {
	t.Helper()
	i := strings.Index(on, "\n  "+event+":\n")
	if i < 0 {
		t.Fatalf("no %s trigger", event)
	}
	ev := on[i+1:]
	if loc := regexp.MustCompile(`\n  [a-z]`).FindStringIndex(ev[1:]); loc != nil {
		ev = ev[:loc[0]+1]
	}
	j := strings.Index(ev, "\n    "+key+":\n")
	if j < 0 {
		return nil
	}
	var out []string
	for _, l := range strings.Split(ev[j+len(key)+7:], "\n") {
		s := strings.TrimSpace(l)
		switch {
		case s == "" || strings.HasPrefix(s, "#"):
		case strings.HasPrefix(l, "      - "):
			out = append(out, strings.Trim(strings.TrimPrefix(s, "- "), "'"))
		default:
			return out
		}
	}
	return out
}

// jobBlock is a job of a workflow, to the next job (a line indented by
// two spaces, a comment included).
func jobBlock(t *testing.T, wf, name string) string {
	t.Helper()
	i := strings.Index(wf, "\n  "+name+":\n")
	if i < 0 {
		t.Fatalf("no job %s", name)
	}
	job := wf[i+1:]
	if loc := regexp.MustCompile(`\n  [a-z#]`).FindStringIndex(job); loc != nil {
		job = job[:loc[0]]
	}
	return job
}

// inOrder checks that each string is in text, after the one before.
func inOrder(t *testing.T, what, text string, want ...string) {
	t.Helper()
	last := -1
	for _, s := range want {
		k := strings.Index(text, s)
		if k < 0 || k < last {
			t.Errorf("%s: %q missing or out of order", what, s)
			continue
		}
		last = k
	}
}

// TestCIWorkflows reads the three workflows as text (contracts §28.8.4):
// what they share, and the triggers of each.
func TestCIWorkflows(t *testing.T) {
	for _, f := range ciWorkflows {
		wf := read(t, f)
		for _, want := range []string{"workflow_dispatch", "pull_request", "cancel-in-progress: true",
			"scripts/ci-restic.sh", "BWF_RESTIC", "go-version-file: go.mod",
			"branches-ignore: ['wip/**']", "tags: ['v*']"} {
			if !strings.Contains(wf, want) {
				t.Errorf("%s lacks %q", f, want)
			}
		}
		if strings.Contains(wf, "secrets.") {
			t.Errorf("%s uses secrets", f)
		}
		if !strings.Contains(wf, "\npermissions:\n  contents: read\n\n") {
			t.Errorf("%s: permissions must be contents: read only", f)
		}
		// Every action is pinned to a commit.
		for _, m := range regexp.MustCompile(`uses: (\S+)`).FindAllStringSubmatch(wf, -1) {
			if !regexp.MustCompile(`@[0-9a-f]{40}$`).MatchString(m[1]) {
				t.Errorf("%s: action %s is not pinned to a commit", f, m[1])
			}
		}
		// One OS a workflow: no matrix.
		if strings.Contains(wf, "matrix") {
			t.Errorf("%s has a matrix", f)
		}
	}

	ci := read(t, ".github/workflows/ci.yml")
	on := onBlock(t, ci)
	if !strings.Contains(ci, "runs-on: ubuntu-latest") || strings.Contains(ci, "windows-latest") || strings.Contains(ci, "macos-latest") {
		t.Error("ci.yml runs on another system than ubuntu-latest")
	}
	for _, want := range []string{"gofmt -l .", "go mod tidy -diff", "go vet ./...", `RACE: "1"`, `PARALLEL: "4"`, "bash scripts/test.sh quick"} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml lacks %q", want)
		}
	}
	// Only documentation is ignored: no test in scripts/test.sh quick
	// reads docs/ or a Markdown file.
	for _, ev := range []string{"push", "pull_request"} {
		if got := pathList(t, on, ev, "paths-ignore"); !slices.Equal(got, []string{"docs/**", "**/*.md"}) {
			t.Errorf("ci.yml %s paths-ignore: %q", ev, got)
		}
		if pathList(t, on, ev, "paths") != nil {
			t.Errorf("ci.yml %s has paths", ev)
		}
	}

	for _, c := range []struct {
		file, runner string
		want         []string
	}{
		{".github/workflows/windows.yml", "windows-latest", []string{"**/*_windows.go", "**/*_windows_test.go",
			"internal/daemon/socketgid_other.go", "internal/web/peer_other.go", "internal/daemon/peercred_other.go", "internal/tray/**", "cmd/bwf-tray/**",
			"cmd/bwfd/service*.go", "cmd/bwfd/scm*.go", "cmd/bwfd/firewall*.go",
			"packaging/windows/**", "packaging/build/msi-*", "scripts/release.sh", "test/winsvc/**",
			"scripts/ci-restic.sh", "go.mod", "go.sum", ".github/workflows/windows.yml"}},
		{".github/workflows/macos.yml", "macos-latest", []string{"**/*_darwin.go", "**/*_darwin_test.go",
			"internal/state/lock_unix.go", "internal/daemon/socketgid_unix.go", "internal/diskfree/diskfree_unix.go",
			"internal/web/peer_pcb.go", "internal/web/peer_pcb_test.go", "internal/web/peer_real_test.go",
			"internal/tray/**", "cmd/bwf-tray/**", "cmd/bwfd/launchdlog*.go", "internal/launchd/**",
			"packaging/macos/**", "test/macsvc/**", "scripts/ci-loopback.sh", "scripts/ci-restic.sh",
			"go.mod", "go.sum", ".github/workflows/macos.yml"}},
	} {
		wf := read(t, c.file)
		on := onBlock(t, wf)
		push, pr := pathList(t, on, "push", "paths"), pathList(t, on, "pull_request", "paths")
		if !slices.Equal(push, pr) {
			t.Errorf("%s: the push and pull_request paths differ:\n%q\n%q", c.file, push, pr)
		}
		for _, p := range c.want {
			if !slices.Contains(push, p) {
				t.Errorf("%s: paths lack %q", c.file, p)
			}
		}
		if strings.Contains(on, "paths-ignore") {
			t.Errorf("%s has paths-ignore", c.file)
		}
		if !strings.Contains(wf, "runs-on: "+c.runner) || !strings.Contains(wf, "OS_PKGS: >-") || !strings.Contains(wf, "go vet $OS_PKGS") {
			t.Errorf("%s: no %s job with go vet $OS_PKGS", c.file, c.runner)
		}
		// bash, not pwsh, for the test job: $OS_PKGS is split by the
		// shell.
		if !strings.Contains(jobBlock(t, wf, "test"), "defaults:\n      run:\n        shell: bash") {
			t.Errorf("%s: the test job's steps are not bash", c.file)
		}
	}

	win := read(t, ".github/workflows/windows.yml")
	// No -race on the Windows test step.
	i := strings.Index(win, "name: go test (Windows")
	if i < 0 {
		t.Fatal("no Windows test step")
	}
	step := win[i:]
	if j := strings.Index(step[1:], "- name:"); j >= 0 {
		step = step[:j+1]
	}
	if j := strings.Index(step, "\n\n"); j >= 0 {
		step = step[:j]
	}
	if strings.Contains(step, "-race") || strings.Contains(win, "-race") {
		t.Errorf("-race on Windows:\n%s", step)
	}
	// Every package on Windows, required (DECISIONS.md, "CI": the daemon
	// step is no longer informational).
	if !strings.Contains(step, "go test -count=1 ./internal/... ./cmd/...") {
		t.Errorf("the Windows step does not test every package:\n%s", step)
	}
	if strings.Contains(win, "internal/daemon on Windows (informational") {
		t.Error("the informational internal/daemon step is back")
	}

	// The smoke job's steps, in order, after the test job.
	smoke := jobBlock(t, win, "windows-smoke")
	if !strings.Contains(smoke, "needs: test") {
		t.Error("windows-smoke does not need test")
	}
	last := -1
	for _, s := range []string{"Build bwfd", "restic.exe next to them", "Start bwfd", "bwf status", "bwf doctor", "bwf web", "--stop-bwfd"} {
		k := strings.Index(smoke, s)
		if k < 0 || k < last {
			t.Errorf("smoke step %q missing or out of order", s)
			continue
		}
		last = k
	}
	for _, s := range []string{"-H=windowsgui", "CGO_ENABLED", "--mode", "doctor --json", "WaitForExit(40000)", "bwfd.log", "actions/upload-artifact"} {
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

// TestWindowsServiceJob: both MSIs on a real Windows (contracts §35.10):
// built by the release script on ubuntu, installed, upgraded and removed
// on windows-latest, required on a v* tag and informational otherwise, whenever windows.yml runs but for a
// pull request; the steps and the script's checks in their order.
func TestWindowsServiceJob(t *testing.T) {
	win := read(t, ".github/workflows/windows.yml")
	i := strings.Index(win, "\n  windows-service-msi:")
	j := strings.Index(win, "\n  windows-service:")
	if i < 0 || j < i {
		t.Fatal("no windows-service-msi job before windows-service")
	}
	build, run := jobBlock(t, win, "windows-service-msi"), jobBlock(t, win, "windows-service")
	cond := "if: github.event_name != 'pull_request'\n"
	if strings.Count(win, "if: github.event_name") != 1 {
		t.Error("windows.yml: another condition on the event")
	}
	inOrder(t, "windows-service-msi", build, "actions/checkout@", "fetch-depth: 0", "name: Build both MSIs with scripts/release.sh",
		"name: Collect the MSIs and build their variants", "actions/upload-artifact@")
	inOrder(t, "windows-service", run, "actions/checkout@", "actions/setup-go@", "actions/download-artifact@",
		"name: Build the runas helper", "name: Install the MSIs and check the bwfd service", "name: Upload logs")
	for _, want := range []string{"runs-on: ubuntu-latest", cond, "continue-on-error: ${{ !startsWith(github.ref, 'refs/tags/v') }}", "fetch-depth: 0",
		"scripts/release.sh --only msi --arch amd64", `grep -Eq '^ok +[0-9]+s +msi$'`, "test/winsvc/msi-variants.sh", "name: windows-msis"} {
		if !strings.Contains(build, want) {
			t.Errorf("windows-service-msi lacks %q", want)
		}
	}
	for _, want := range []string{"needs: windows-service-msi", "runs-on: windows-latest", "continue-on-error: ${{ !startsWith(github.ref, 'refs/tags/v') }}",
		"actions/download-artifact", "./test/winsvc/runas", "test/winsvc/windows-service.ps1", "if: always()", "windows-service-logs"} {
		if !strings.Contains(run, want) {
			t.Errorf("windows-service lacks %q", want)
		}
	}
	// The variants: the release's MSIs, the same version again and 0.0.1,
	// each built by msi-build.sh.
	mv := read(t, "test/winsvc/msi-variants.sh")
	for _, want := range []string{"for kind in user system", `"again:$ver" "old:0.0.1"`, "bash /build/msi-build.sh", `"$out/$kind-$name.msi"`} {
		if !strings.Contains(mv, want) {
			t.Errorf("msi-variants.sh lacks %q", want)
		}
	}
	ps := read(t, "test/winsvc/windows-service.ps1")
	last := -1
	for _, s := range []string{"$userOld 'user-install-old'", "$userMsi 'user-install'", "'user-install' 'WIX_UPGRADE_DETECTED'",
		"'user-install-again' 'WIX_SAME_VERSION_UPGRADE_DETECTED'", "'user-downgrade'", "'system-next-to-user'", "'user-uninstall'",
		"ExpectNone $userAgain", "$msiOld 'msi-install-old'", "$Msi 'msi-install'", "'msi-install' 'WIX_UPGRADE_DETECTED'",
		"'msi-install-again' 'WIX_SAME_VERSION_UPGRADE_DETECTED'", "LocalSystem", "Win32_Service", "& $bwf status", "net user $user $pw /add",
		"$Runas -user $user -password $pw -dir $dir $bwf status", "Only an administrator of this computer can do this",
		"firewall show rule $rule", "sc.exe stop bwfd", "TotalSeconds -lt 30", "'msi-downgrade'", "'user-next-to-system'", "'msi-uninstall'", "the service is still there",
		"the firewall rule is still there", "state.json"} {
		k := strings.Index(ps, s)
		if k < 0 || k < last {
			t.Errorf("windows-service.ps1: %q missing or out of order", s)
			continue
		}
		last = k
	}
	if !strings.Contains(ps, `$rule = 'name="bwf (bwfd)"'`) {
		t.Error("windows-service.ps1 checks another rule name")
	}
}
