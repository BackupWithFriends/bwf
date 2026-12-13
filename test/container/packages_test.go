//go:build container

package container

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The package test (contracts §27.15.4): the .deb on the pinned Debian
// image and the .rpm on the pinned Fedora image, each installed in a test
// image with systemd, then run with systemd as PID 1. The containers have
// no network (--network none); only the image builds download packages.

// pkgKind is one package format.
type pkgKind struct {
	name     string // "deb" or "rpm"
	baseVar  string // the variable in scripts/release.sh naming the pinned image
	glob     string // the package file in the dist directory
	install  string // the RUN line of the test image
	reinst   string // reinstall the same package (step 7)
	remove   string // remove the package (step 7)
	add      string // install the package again after the removal (step 8)
	purge    string // the removal that prints the note on the kept data (step 8)
	sysusers string // where the package puts the sysusers file
}

func pkgKinds() []pkgKind {
	debArch, rpmArch := runtime.GOARCH, map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	return []pkgKind{{
		name:    "deb",
		baseVar: "DEB_IMAGE",
		glob:    "bwf_*_" + debArch + ".deb",
		// The slim image drops /usr/share/doc on install (a dpkg
		// path-exclude); the test checks the package's documents, so
		// that rule goes first.
		install: "rm -f /etc/dpkg/dpkg.cfg.d/docker && apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends " +
			"systemd systemd-sysv dbus libpam-systemd curl acl ca-certificates /pkg/bwf.deb && rm -rf /var/lib/apt/lists/*",
		reinst: "dpkg -i /pkg/bwf.deb",
		remove: "dpkg --remove bwf",
		add:    "dpkg -i /pkg/bwf.deb",
		purge:  "dpkg --purge bwf",
	}, {
		name:    "rpm",
		baseVar: "RPM_IMAGE",
		glob:    "bwf-*." + rpmArch + ".rpm",
		// The container image installs no documents (tsflags=nodocs);
		// the test checks the package's.
		install: "dnf install -y --setopt=install_weak_deps=False --setopt=tsflags= systemd dbus-broker util-linux shadow-utils systemd-pam curl acl /pkg/bwf.rpm && dnf clean all",
		// dnf, not rpm -U: rpm 6 refuses an unsigned package unless told
		// not to check, and the release is unsigned (§27.18); no repository
		// is read (the container has no network).
		reinst: "dnf reinstall -y --disablerepo='*' --setopt=tsflags= /pkg/bwf.rpm",
		remove: "rpm -e bwf",
		add:    "dnf install -y --disablerepo='*' --setopt=tsflags= /pkg/bwf.rpm",
		purge:  "rpm -e bwf",
	}}
}

// pinnedImage reads NAME=REF from scripts/release.sh: the test uses the
// same pinned base images as the build.
func pinnedImage(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^` + name + `=(\S+@sha256:[0-9a-f]{64})$`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("no pinned %s in scripts/release.sh", name)
	}
	return string(m[1])
}

// sysbox is a running systemd container.
type sysbox struct {
	t    *testing.T
	name string
}

// sh runs a command as root in the container (through sh -c; the test's
// own fixed strings only) and returns the result.
func (s *sysbox) sh(cmd string) result {
	return run(5*time.Minute, "", "docker", "exec", s.name, "sh", "-c", cmd)
}

// must runs cmd and fails the test on an error.
func (s *sysbox) must(cmd string) string {
	s.t.Helper()
	r := s.sh(cmd)
	if r.err != nil {
		s.t.Fatalf("%s: %v\nstdout: %s\nstderr: %s\n%s", cmd, r.err, r.stdout, r.stderr, s.journal())
	}
	return strings.TrimSpace(r.stdout)
}

// as runs argv as a user (runuser sets HOME, USER and LOGNAME).
func (s *sysbox) as(user, stdin string, argv ...string) result {
	return run(5*time.Minute, stdin, append([]string{"docker", "exec", "-i", s.name, "runuser", "-u", user, "--"}, argv...)...)
}

func (s *sysbox) journal() string {
	r := s.sh("journalctl -u bwfd --no-pager | tail -n 60")
	return "----- journalctl -u bwfd\n" + r.stdout
}

// waitFor polls cond every 2 s until it returns "" or the time is up.
func (s *sysbox) waitFor(what string, limit time.Duration, cond func() string) {
	s.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		last := cond()
		if last == "" {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("waited %v for %s; last: %s\n%s", limit, what, last, s.journal())
		}
		time.Sleep(2 * time.Second)
	}
}

// statOf is "MODE OWNER:GROUP" of a path.
func (s *sysbox) statOf(p string) string {
	s.t.Helper()
	return s.must("stat -c '%a %U:%G' " + p)
}

func TestPackages(t *testing.T) {
	if dist == "" {
		t.Fatal("no dist directory (TestMain)")
	}
	for _, k := range pkgKinds() {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			testPackage(t, k)
		})
	}
}

func testPackage(t *testing.T, k pkgKind) {
	files, _ := filepath.Glob(filepath.Join(dist, k.glob))
	if len(files) != 1 {
		t.Fatalf("%d files match %s in %s", len(files), k.glob, dist)
	}

	// The test image: the pinned base, systemd, curl, acl and the package.
	ctx := t.TempDir()
	if err := copyFile(files[0], filepath.Join(ctx, "bwf."+k.name)); err != nil {
		t.Fatal(err)
	}
	cf := "FROM " + pinnedImage(t, k.baseVar) + "\nCOPY bwf." + k.name + " /pkg/bwf." + k.name + "\nRUN " + k.install + "\n"
	if err := os.WriteFile(filepath.Join(ctx, "Containerfile"), []byte(cf), 0o644); err != nil {
		t.Fatal(err)
	}
	img := "localhost/" + name("pkg-"+k.name)
	cleanupRm(t, "image", img)
	must(t, 20*time.Minute, "", "docker", "build", "-t", img, "-f", filepath.Join(ctx, "Containerfile"), ctx)

	c := name("pkg-" + k.name)
	cleanupRm(t, "container", c)
	must(t, 2*time.Minute, "", "docker", "run", "-d", "--name", c, "--systemd=always",
		"--cap-add", "SYS_ADMIN", "--cap-add", "DAC_READ_SEARCH", "--network", "none", img, "/usr/lib/systemd/systemd")
	s := &sysbox{t: t, name: c}
	s.waitFor("systemd to boot", 3*time.Minute, func() string {
		r := s.sh("systemctl is-system-running")
		if st := strings.TrimSpace(r.stdout); st == "running" || st == "degraded" {
			return ""
		}
		return r.stdout + r.stderr
	})
	if r := s.sh("systemctl --failed --no-legend"); strings.TrimSpace(r.stdout) != "" {
		t.Logf("failed units in the container (not bwf's): %s", r.stdout)
	}

	// 1. After install: the account, the files, restic, the unit off.
	pw := strings.Split(s.must("getent passwd bwf"), ":")
	gr := strings.Split(s.must("getent group bwf"), ":")
	if len(pw) < 7 || len(gr) < 3 {
		t.Fatalf("account %q group %q", pw, gr)
	}
	for _, id := range []string{pw[2], gr[2]} {
		var n int
		if _, err := fmt.Sscan(id, &n); err != nil || n <= 0 || n >= 1000 {
			t.Errorf("bwf's id %s is not a system id", id)
		}
	}
	for path, want := range map[string]string{
		"/usr/bin/bwfd":                                  "755 root:root",
		"/usr/bin/bwf":                                   "755 root:root",
		"/usr/bin/bwf-tray":                              "755 root:root",
		"/usr/libexec/bwf/restic":                        "755 root:root",
		"/usr/lib/systemd/system/bwfd.service":           "644 root:root",
		"/usr/lib/systemd/user/bwfd.service":             "644 root:root",
		"/usr/lib/sysusers.d/bwf.conf":                   "644 root:root",
		"/usr/share/applications/bwf-tray.desktop":       "644 root:root",
		"/usr/share/bash-completion/completions/bwf":     "644 root:root",
		"/usr/share/fish/vendor_completions.d/bwf.fish":  "644 root:root",
		"/usr/share/doc/bwf/README.md":                   "644 root:root",
		"/usr/share/doc/bwf/user-guide.md":               "644 root:root",
		"/usr/share/doc/bwf/clients.md":                  "644 root:root",
		"/usr/share/doc/bwf/examples/bwfd-read-all.conf": "644 root:root",
	} {
		if got := s.statOf(path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	s.must("ls /usr/share/icons/hicolor/*/apps/bwf-tray.png")
	if v := s.must("/usr/libexec/bwf/restic version"); !strings.HasPrefix(v, "restic 0.18.1 ") {
		t.Errorf("restic version %q", v)
	}
	if r := s.sh("systemctl is-enabled bwfd"); strings.TrimSpace(r.stdout) != "disabled" {
		t.Errorf("after install the unit is %q", r.stdout)
	}
	if r := s.sh("systemctl is-active bwfd"); strings.TrimSpace(r.stdout) != "inactive" {
		t.Errorf("after install bwfd is %q", r.stdout)
	}

	// 2. The box service.
	s.must("systemctl enable --now bwfd")
	s.waitFor("the socket", 2*time.Minute, func() string {
		if r := s.sh("test -S /run/bwf/bwfd.sock"); r.err != nil {
			return "no socket"
		}
		return ""
	})
	for path, want := range map[string]string{
		"/var/lib/bwf":            "700 bwf:bwf",
		"/var/lib/bwf/state.json": "600 bwf:bwf",
		"/run/bwf":                "750 bwf:bwf",
		"/run/bwf/bwfd.sock":      "660 bwf:bwf",
	} {
		if got := s.statOf(path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	if j := s.journal(); !strings.Contains(j, "local API socket /run/bwf/bwfd.sock (mode 0660, group bwf)") {
		t.Errorf("the socket's log line is missing:\n%s", j)
	}

	// 3. Members of bwf use it through the system socket; others are
	// told why they cannot.
	s.must("useradd -m alice && useradd -m bob && useradd -m mallory && usermod -aG bwf alice && usermod -aG bwf bob")
	if r := s.as("alice", "", "bwf", "status"); r.err != nil || !strings.Contains(r.stdout, "This server") {
		t.Errorf("alice: bwf status: %v %s %s", r.err, r.stdout, r.stderr)
	}
	r := s.as("mallory", "", "bwf", "status")
	if code := exitCode(r.err); code != 1 || !strings.Contains(r.stderr, (&localapi.PermissionError{SocketPath: localapi.SystemSocketPath}).Error()) {
		t.Errorf("mallory: exit %d, %s", code, r.stderr)
	}

	// 4. A sign-in link works only for the account that asked for it.
	if r := s.as("alice", "a web password for the test\n", "bwf", "web", "password"); r.err != nil {
		t.Fatalf("bwf web password: %v %s", r.err, r.stderr)
	}
	link := func() string {
		t.Helper()
		r := s.as("alice", "", "curl", "-s", "--unix-socket", "/run/bwf/bwfd.sock", "-X", "POST", "-d", "{}", "http://bwfd/v1/web/signin-link")
		var l localapi.WebSignInLink
		if err := json.Unmarshal([]byte(r.stdout), &l); r.err != nil || err != nil || l.URL == "" {
			t.Fatalf("signin-link: %v %v %q %s", r.err, err, r.stdout, r.stderr)
		}
		return l.URL
	}
	fetch := func(user, url string) (code, headers string) {
		t.Helper()
		r := s.as(user, "", "curl", "-sk", "-o", "/dev/null", "-D", "-", "-w", "\ncode=%{http_code}", url)
		i := strings.LastIndex(r.stdout, "code=")
		if i < 0 {
			t.Fatalf("curl as %s: %v %q %s", user, r.err, r.stdout, r.stderr)
		}
		return strings.TrimSpace(r.stdout[i+5:]), r.stdout[:i]
	}
	if code, h := fetch("alice", link()); code != "200" || !strings.Contains(strings.ToLower(h), "set-cookie:") {
		t.Errorf("alice's own link: %s\n%s", code, h)
	}
	if code, _ := fetch("bob", link()); code != "403" {
		t.Errorf("alice's link fetched by bob: %s", code)
	}
	if code, _ := fetch("root", link()); code != "403" {
		t.Errorf("alice's link fetched by root: %s", code)
	}

	// 5. Backups with the bundled restic; the read-all drop-in; restores.
	s.must("mkdir -p /srv/data/sub && head -c 3000000 /dev/urandom >/srv/data/sub/r.bin && echo hello >/srv/data/a.txt && chmod -R a+rX /srv/data")
	s.must("mkdir -p /srv/secret && echo secret >/srv/secret/s.txt && chmod 0600 /srv/secret/s.txt && chmod 0755 /srv/secret")
	bwf := func(args ...string) string {
		t.Helper()
		r := s.as("alice", "", append([]string{"bwf"}, args...)...)
		if r.err != nil {
			t.Fatalf("bwf %s: %v %s %s\n%s", strings.Join(args, " "), r.err, r.stdout, r.stderr, s.journal())
		}
		return r.stdout
	}
	runSet := func(label string) localapi.SetRun {
		t.Helper()
		bwf("set", "run", label)
		var run localapi.SetRun
		s.waitFor("the backup of "+label, 5*time.Minute, func() string {
			var set localapi.Set
			if err := json.Unmarshal([]byte(bwf("set", "show", label, "--json")), &set); err != nil {
				return err.Error()
			}
			run = set.Run
			if run.LastRunAt.IsZero() || run.State != localapi.RunIdle {
				return fmt.Sprintf("%+v", run)
			}
			return ""
		})
		return run
	}
	bwf("set", "create", "--label", "Home", "--source", "/srv/data")
	if run := runSet("Home"); run.LastSuccessAt.IsZero() || run.LastError != "" || run.Warning != "" {
		t.Errorf("Home: %+v", run)
	}
	var st localapi.Status
	if err := json.Unmarshal([]byte(bwf("status", "--json")), &st); err != nil || st.Restic.Source != "bundled" || st.Restic.Version != "0.18.1" {
		t.Errorf("restic in status: %+v %v", st.Restic, err)
	}
	bwf("set", "create", "--label", "Secret", "--source", "/srv/secret")
	if run := runSet("Secret"); !strings.Contains(strings.ToLower(run.Warning+run.LastError), "permission denied") {
		t.Errorf("Secret without the drop-in: %+v", run)
	}
	s.must("mkdir -p /etc/systemd/system/bwfd.service.d && cp /usr/share/doc/bwf/examples/bwfd-read-all.conf /etc/systemd/system/bwfd.service.d/read-all.conf && systemctl daemon-reload && systemctl restart bwfd")
	s.waitFor("bwfd after the restart", 2*time.Minute, func() string {
		if r := s.as("alice", "", "bwf", "status"); r.err != nil {
			return r.stderr
		}
		return ""
	})
	if run := runSet("Secret"); run.Warning != "" || run.LastError != "" {
		t.Errorf("Secret with the drop-in: %+v", run)
	}
	s.must("install -d -o bwf -g bwf /srv/restore")
	// --force: this container stands in for a real machine, where the
	// container check (contracts, target_not_mounted) does not apply; here
	// bwfd sees the container and would refuse an unmounted target.
	bwf("restore", "Home", "--target", "/srv/restore/data", "--force", "--wait")
	sums := "find . -type f -exec sha256sum {} + | sort"
	if a, b := s.must("cd /srv/data && "+sums), s.must("cd /srv/restore/data/data && "+sums); a != b {
		t.Errorf("restored files differ:\n%s\n---\n%s", a, b)
	}
	aliceHome := s.must("getent passwd alice | cut -d: -f6") // under /home (ProtectHome=read-only); --force as above
	if r := s.as("alice", "", "bwf", "restore", "Home", "--target", aliceHome+"/restored", "--force", "--wait"); r.err == nil ||
		!strings.Contains(strings.ToLower(r.stdout+r.stderr), "read-only file system") {
		t.Errorf("a restore under /home: %v %s %s", r.err, r.stdout, r.stderr)
	}

	// 6. systemd-analyze.
	s.must("systemd-analyze verify /usr/lib/systemd/system/bwfd.service")
	s.must("systemd-analyze --user verify /usr/lib/systemd/user/bwfd.service || systemd-analyze verify /usr/lib/systemd/user/bwfd.service")
	if r := s.sh("systemd-analyze security bwfd.service --no-pager | tail -n 1"); r.err == nil || r.stdout != "" {
		t.Logf("%s: systemd-analyze security: %s", k.name, strings.TrimSpace(r.stdout))
	}

	// 8. The user unit, for a laptop user (before the removal of step 7).
	// A laptop runs no box service: the two would want the same UDP port
	// and web address, so the box service stops meanwhile.
	s.must("systemctl stop bwfd")
	testUserUnit(t, s)
	s.must("systemctl start bwfd")
	s.waitFor("bwfd after the user unit test", 2*time.Minute, func() string {
		if r := s.sh("test -S /run/bwf/bwfd.sock && systemctl is-active bwfd"); r.err != nil {
			return r.stdout + r.stderr
		}
		return ""
	})

	// 7. Reinstalling keeps the service and the data; removing stops and
	// disables it and keeps the data, the account and the group.
	pid := s.must("systemctl show -p MainPID --value bwfd")
	s.must(k.reinst)
	s.waitFor("bwfd after the reinstall", 2*time.Minute, func() string {
		if r := s.sh("systemctl is-active bwfd"); strings.TrimSpace(r.stdout) != "active" {
			return r.stdout
		}
		return ""
	})
	if now := s.must("systemctl show -p MainPID --value bwfd"); now == pid {
		t.Errorf("the reinstall did not restart bwfd (pid %s)", pid)
	}
	s.must("test -f /var/lib/bwf/state.json")
	out := s.must(k.remove + " 2>&1")
	if r := s.sh("systemctl is-active bwfd"); strings.TrimSpace(r.stdout) == "active" {
		t.Error("bwfd still runs after the removal")
	}
	if r := s.sh("systemctl is-enabled bwfd"); strings.TrimSpace(r.stdout) == "enabled" {
		t.Error("bwfd is still enabled after the removal")
	}
	s.must("test -f /var/lib/bwf/state.json && getent passwd bwf && getent group bwf")

	// 8. The note on the kept data: printed by the removal (rpm) or the
	// purge (deb) while /var/lib/bwf exists, and not when it does not.
	const kept = "/var/lib/bwf was kept"
	if k.purge != k.remove {
		out = s.must(k.purge + " 2>&1")
	}
	if !strings.Contains(out, kept) {
		t.Errorf("%s with /var/lib/bwf: no note %q in:\n%s", k.purge, kept, out)
	}
	s.must("test -f /var/lib/bwf/state.json")
	s.must(k.add)
	s.must("rm -rf /var/lib/bwf")
	if out := s.must(k.purge + " 2>&1"); strings.Contains(out, kept) {
		t.Errorf("%s without /var/lib/bwf still says %q:\n%s", k.purge, kept, out)
	}
}

// testUserUnit: as alice with a user manager, the user unit starts a
// device-mode bwfd with alice's data directory and a 0600 socket. A
// container whose systemd cannot start a user manager skips it, with the
// reason in the log.
func testUserUnit(t *testing.T, s *sysbox) {
	t.Helper()
	if r := s.sh("loginctl enable-linger alice"); r.err != nil {
		t.Logf("user unit not tested: loginctl enable-linger: %v %s", r.err, r.stderr)
		return
	}
	ok := false
	for range 30 {
		if r := s.sh("systemctl is-active user@$(id -u alice).service"); strings.TrimSpace(r.stdout) == "active" {
			ok = true
			break
		}
		time.Sleep(time.Second)
	}
	if !ok {
		r := s.sh("systemctl status user@$(id -u alice).service --no-pager | tail -n 20")
		t.Logf("user unit not tested: the container's systemd did not start alice's user manager:\n%s", r.stdout)
		return
	}
	// alice's own systemctl, talking to her user manager directly (what
	// she runs in her session; "systemctl --user -M alice@" needs the
	// system bus, which these containers may lack).
	userctl := "runuser -u alice -- env XDG_RUNTIME_DIR=/run/user/$(id -u alice) systemctl --user "
	s.must(userctl + "enable --now bwfd")
	sock := s.must("getent passwd alice | cut -d: -f6") + "/.local/share/bwf/bwfd.sock"
	s.waitFor("alice's bwfd", 2*time.Minute, func() string {
		if r := s.sh("test -S " + sock); r.err != nil {
			st := s.sh(userctl + "status bwfd --no-pager; journalctl _UID=$(id -u alice) --no-pager | tail -n 30")
			return "no socket:\n" + st.stdout + st.stderr
		}
		return ""
	})
	if got := s.statOf(sock); got != "600 alice:alice" {
		t.Errorf("alice's socket: %s", got)
	}
	r := s.as("alice", "", "bwf", "--socket", sock, "status", "--json")
	var st localapi.Status
	if err := json.Unmarshal([]byte(r.stdout), &st); r.err != nil || err != nil || st.Role != "device" {
		t.Errorf("alice's bwfd: %v %v %q", r.err, err, st.Role)
	}
	s.must(userctl + "disable --now bwfd")
}

// exitCode is a command's exit status (0 for success, -1 if it did not
// run).
func exitCode(err error) int {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	return -1
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}
