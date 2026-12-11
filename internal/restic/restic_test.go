package restic

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/restic/restictest"
	"github.com/backupwithfriends/bwf/internal/storage"
)

const testPassword = "z7L8FTPVohxtbMOWpqyp1kUJQ6NEh5fQGUubOjmsoZw"

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Version
		ok   bool
	}{
		{"restic 0.18.0 compiled with go1.24.1 on linux/amd64\n", Version{0, 18, 0}, true},
		{"restic 0.16.4 compiled with go1.21.6 on linux/amd64", Version{0, 16, 4}, true},
		{"restic 0.18.0-dev (compiled manually) compiled with go1.24.1 on linux/amd64", Version{0, 18, 0}, true},
		{"restic 1.2.3", Version{1, 2, 3}, true},
		{"rustic 0.18.0", Version{}, false},
		{"", Version{}, false},
	} {
		got, err := ParseVersion(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("ParseVersion(%q) = %v, %v; want %v, ok=%v", tc.in, got, err, tc.want, tc.ok)
		}
	}
	if !(Version{0, 17, 9}).Less(MinVersion) || (Version{0, 18, 0}).Less(MinVersion) || (Version{1, 0, 0}).Less(MinVersion) {
		t.Error("Version.Less disagrees with MinVersion")
	}
}

func TestLocate(t *testing.T) {
	fake := restictest.Fake(t, "exit 0\n")
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if p, src, err := Locate(fake, env(map[string]string{"BWF_RESTIC": "/nope"})); err != nil || p != fake || src != "flag" {
		t.Errorf("flag: %q %q %v", p, src, err)
	}
	if p, src, err := Locate("", env(map[string]string{"BWF_RESTIC": fake})); err != nil || p != fake || src != "env" {
		t.Errorf("env: %q %q %v", p, src, err)
	}
	if _, _, err := Locate("", env(map[string]string{"BWF_RESTIC": filepath.Join(t.TempDir(), "missing")})); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing env path: %v", err)
	}
	t.Setenv("PATH", filepath.Dir(fake))
	if p, src, err := Locate("", env(nil)); err != nil || p != fake || src != "path" {
		t.Errorf("PATH: %q %q %v", p, src, err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, _, err := Locate("", env(nil)); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("not on PATH: %v", err)
	}
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	good := restictest.Fake(t, "echo 'restic 0.18.0 compiled with go1.24.1 on linux/amd64'\n")
	r, err := Probe(ctx, good, Env{})
	if err != nil || r.Version != (Version{0, 18, 0}) {
		t.Fatalf("good: %v %v", r, err)
	}
	old := restictest.Fake(t, "echo 'restic 0.15.2 compiled with go1.20.1 on linux/amd64'\n")
	if _, err := Probe(ctx, old, Env{}); err == nil || !strings.Contains(err.Error(), "0.15.2") || !strings.Contains(err.Error(), "too old") {
		t.Errorf("old: %v", err)
	}
	junk := restictest.Fake(t, "echo hello\n")
	if _, err := Probe(ctx, junk, Env{}); err == nil || !strings.Contains(err.Error(), "does not look like restic") {
		t.Errorf("junk: %v", err)
	}
	fails := restictest.Fake(t, "echo broken >&2; exit 2\n")
	if _, err := Probe(ctx, fails, Env{}); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("failing: %v", err)
	}
	if _, err := Probe(ctx, filepath.Join(t.TempDir(), "none"), Env{}); err == nil {
		t.Error("missing binary accepted")
	}
}

// TestCommandHasNoSecret inspects the exec.Cmd: the password is in
// neither argv nor the environment, the environment is built from scratch
// (RESTIC_* variables of this process do not reach restic), and standard
// input is exactly the password and a newline.
func TestCommandHasNoSecret(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "from-the-parent")
	t.Setenv("RESTIC_REPOSITORY", "/elsewhere")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws")
	r := &Restic{Path: "/bin/true", Env: Env{CacheDir: "/data/cache/restic", TempDir: "/tmp/x", Home: "/home/x", Path: "/usr/bin"}}
	cmd := r.command(context.Background(), Repo{URL: "/data/sets/x/repo", Password: testPassword}, "snapshots", "--json")
	for _, a := range cmd.Args {
		if strings.Contains(a, testPassword) {
			t.Errorf("argv contains the password: %q", cmd.Args)
		}
	}
	want := []string{"PATH=/usr/bin", "HOME=/home/x", "TMPDIR=/tmp/x"}
	if runtime.GOOS == "windows" {
		// Passed on by design (Env.environ): Go programs need SystemRoot.
		for _, k := range []string{"SystemRoot", "USERPROFILE", "LOCALAPPDATA", "TEMP", "TMP"} {
			if v, ok := os.LookupEnv(k); ok {
				want = append(want, k+"="+v)
			}
		}
	}
	want = append(want, "RESTIC_CACHE_DIR=/data/cache/restic")
	if !slices.Equal(cmd.Env, want) {
		t.Errorf("env = %q, want %q", cmd.Env, want)
	}
	if want := []string{"/bin/true", "-r", "/data/sets/x/repo", "snapshots", "--json"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("argv = %q, want %q", cmd.Args, want)
	}
	in, err := io.ReadAll(cmd.Stdin)
	if err != nil || string(in) != testPassword+"\n" {
		t.Errorf("stdin = %q, %v", in, err)
	}
	if _, isFile := cmd.Stdin.(*os.File); isFile {
		t.Error("stdin is a file: restic could see a terminal")
	}
	nl := r.command(context.Background(), Repo{URL: "rest:http://x/", Password: testPassword, NoLock: true}, "snapshots")
	if want := []string{"/bin/true", "-r", "rest:http://x/", "--no-lock", "snapshots"}; !slices.Equal(nl.Args, want) {
		t.Errorf("no-lock argv = %q", nl.Args)
	}
	// Printing a Repo never shows the password.
	if s := strings.Join([]string{Repo{Password: testPassword}.Password.String()}, ""); strings.Contains(s, testPassword) {
		t.Error("SecretString printed the password")
	}
}

// recorder is a fake restic that records its argv, its environment and
// command line as the kernel sees them (/proc), and its standard input
// into dir, then prints out and exits with code.
func recorder(t *testing.T, dir, out string, code int) string {
	procs := ""
	if runtime.GOOS == "linux" {
		procs = "cat /proc/$$/cmdline > " + dir + "/proc_cmdline\ncat /proc/$$/environ > " + dir + "/proc_environ\n"
	}
	return restictest.Fake(t, "for a in \"$@\"; do printf '%s\\n' \"$a\"; done > "+dir+"/argv\n"+
		"env > "+dir+"/env\n"+procs+
		"cat > "+dir+"/stdin\n"+
		"cat <<'EOF'\n"+out+"\nEOF\n"+
		"exit "+strconv.Itoa(code)+"\n")
}

func TestFakeBackupGetsPasswordOnStdin(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "from-the-parent")
	dir := t.TempDir()
	summary := `{"message_type":"status","percent_done":1}
{"message_type":"summary","files_new":3,"data_added":1234,"snapshot_id":"1eb4b4354eb1723682b669a36a142fdbfad7ef4d7c7673b4a73d40efed024f08"}`
	r := &Restic{Path: recorder(t, dir, summary, 0), Env: Env{CacheDir: filepath.Join(dir, "cache")}}
	res, err := r.Backup(context.Background(), Repo{URL: "/r", Password: testPassword}, BackupOptions{
		Host: "bwf", Tags: []string{"bwf-set", "bwf-label:UGhvdG9z"}, Excludes: []string{"/data", "*.tmp"}, Sources: []string{"/srv/a", "-odd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.SnapshotID != "1eb4b4354eb1723682b669a36a142fdbfad7ef4d7c7673b4a73d40efed024f08" || res.FilesNew != 3 || res.DataAdded != 1234 || res.Partial {
		t.Errorf("result = %+v", res)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	wantArgv := "-r\n/r\nbackup\n--json\n--host\nbwf\n--tag\nbwf-set\n--tag\nbwf-label:UGhvdG9z\n--exclude=/data\n--exclude=*.tmp\n--\n/srv/a\n-odd\n"
	if got := read("argv"); got != wantArgv {
		t.Errorf("argv:\n%s\nwant:\n%s", got, wantArgv)
	}
	if got := read("stdin"); got != testPassword+"\n" {
		t.Errorf("stdin = %q", got)
	}
	for _, f := range []string{"argv", "env", "proc_cmdline", "proc_environ"} {
		if runtime.GOOS != "linux" && strings.HasPrefix(f, "proc_") {
			continue
		}
		if s := read(f); strings.Contains(s, testPassword) || strings.Contains(s, "from-the-parent") {
			t.Errorf("%s contains a password: %q", f, s)
		}
	}
	if env := read("env"); strings.Contains(env, "RESTIC_PASSWORD") || !strings.Contains(env, "RESTIC_CACHE_DIR="+filepath.Join(dir, "cache")) {
		t.Errorf("env:\n%s", env)
	}
}

func TestExitCodes(t *testing.T) {
	ctx := context.Background()
	repo := Repo{URL: "/r", Password: testPassword}
	partial := restictest.Fake(t, `cat >/dev/null
echo '{"message_type":"error","error":{"message":"open /srv/x: permission denied"},"during":"archival","item":"/srv/x"}' >&2
echo '{"message_type":"summary","snapshot_id":"abcd"}'
exit 3
`)
	res, err := (&Restic{Path: partial}).Backup(ctx, repo, BackupOptions{Sources: []string{"/srv"}})
	if err != nil || !res.Partial || res.SnapshotID != "abcd" {
		t.Errorf("exit 3: %+v, %v", res, err)
	}
	badpw := restictest.Fake(t, `cat >/dev/null
echo '{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}' >&2
exit 12
`)
	_, err = (&Restic{Path: badpw}).Snapshots(ctx, repo)
	var re *Error
	if !errors.As(err, &re) || re.ExitCode != 12 || re.Message != "wrong password or no key found" || !IsBadPassword(err) {
		t.Errorf("exit 12: %#v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Error("error contains the password")
	}
	locked := restictest.Fake(t, `cat >/dev/null
echo 'unable to create lock in backend: repository is already locked exclusively by PID 1 on x' >&2
exit 11
`)
	if err := (&Restic{Path: locked}).Check(ctx, repo, ""); !IsLocked(err) {
		t.Errorf("exit 11: %v", err)
	}
	plain := restictest.Fake(t, "cat >/dev/null\necho 'Fatal: unable to open config file: stat /r/config: no such file or directory' >&2\nexit 10\n")
	if err := (&Restic{Path: plain}).Check(ctx, repo, ""); !IsNoRepo(err) || !strings.HasPrefix(err.Error(), "restic check: unable to open config") {
		t.Errorf("exit 10: %v", err)
	}
	snaps := restictest.Fake(t, `cat >/dev/null
echo '[{"id":"aa","short_id":"aa","time":"2026-12-04T19:50:40.249135642-06:00","paths":["/srv"],"tags":["bwf-set","bwf-label:UGhvdG9z"],"hostname":"bwf"}]'
`)
	l, err := (&Restic{Path: snaps}).Snapshots(ctx, repo)
	if err != nil || len(l) != 1 || l[0].Tags[1] != "bwf-label:UGhvdG9z" || l[0].Time.IsZero() {
		t.Errorf("snapshots: %+v %v", l, err)
	}
}

// TestCancel: a cancelled operation sends SIGINT; a restic that ignores
// it is killed after StopGrace.
func TestCancel(t *testing.T) {
	old := StopGrace
	StopGrace = 300 * time.Millisecond
	t.Cleanup(func() { StopGrace = old })
	dir := t.TempDir()
	polite := restictest.Fake(t, "trap 'echo interrupted > "+dir+"/int; exit 130' INT\ncat >/dev/null\nwhile :; do sleep 0.05; done\n")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	t0 := time.Now()
	_, err := (&Restic{Path: polite}).Backup(ctx, Repo{URL: "/r", Password: testPassword}, BackupOptions{Sources: []string{"/"}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "int")); !strings.Contains(string(b), "interrupted") {
		t.Error("restic did not get SIGINT")
	}
	if d := time.Since(t0); d > 3*time.Second {
		t.Errorf("stopping took %v", d)
	}
	stubborn := restictest.Fake(t, "trap '' INT\ncat >/dev/null\nwhile :; do sleep 0.05; done\n")
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel2() }()
	t0 = time.Now()
	if _, err := (&Restic{Path: stubborn}).Backup(ctx2, Repo{URL: "/r", Password: testPassword}, BackupOptions{}); err == nil {
		t.Error("no error from a killed restic")
	}
	if d := time.Since(t0); d > 3*time.Second {
		t.Errorf("killing took %v", d)
	}
}

// ---- With the real restic

func realRestic(t *testing.T) *Restic {
	t.Helper()
	bin := restictest.Find(t)
	dir := t.TempDir()
	r, err := Probe(context.Background(), bin, Env{CacheDir: filepath.Join(dir, "cache"), TempDir: dir, Home: dir})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// readRestored reads the one file named name under a restore target.
// restic restores a source under the target by its absolute path, and
// on Windows its drive letter becomes a folder (C: is target\C), so the
// file is looked for rather than its path built.
func readRestored(t *testing.T, target, name string) []byte {
	t.Helper()
	var found []string
	err := filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name {
			found = append(found, p)
		}
		return err
	})
	if err != nil || len(found) != 1 {
		t.Fatalf("restored %s: %q %v", name, found, err)
	}
	return mustRead(t, found[0])
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeRandom(t *testing.T, path string, n int) {
	t.Helper()
	b := make([]byte, n)
	rand.Read(b)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRealLocal(t *testing.T) {
	r := realRestic(t)
	ctx := context.Background()
	base := t.TempDir()
	src := filepath.Join(base, "src")
	writeRandom(t, filepath.Join(src, "a.bin"), 200_000)
	writeRandom(t, filepath.Join(src, "skip", "b.tmp"), 1000)
	writeRandom(t, filepath.Join(src, "c.bin"), 1000)
	repo := Repo{URL: filepath.Join(base, "repo"), Password: testPassword}
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := r.Init(ctx, repo); err == nil {
		t.Error("a second init succeeded")
	}
	res, err := r.Backup(ctx, repo, BackupOptions{Host: "bwf", Tags: []string{"bwf-set", "bwf-label:UGhvdG9z"},
		Excludes: []string{"*.tmp", EscapePattern(filepath.Join(src, "c.bin"))}, Sources: []string{src}})
	if err != nil || len(res.SnapshotID) != 64 {
		t.Fatalf("backup: %+v %v", res, err)
	}
	snaps, err := r.Snapshots(ctx, repo)
	if err != nil || len(snaps) != 1 || snaps[0].Hostname != "bwf" || !slices.Contains(snaps[0].Tags, "bwf-label:UGhvdG9z") || snaps[0].ID != res.SnapshotID {
		t.Fatalf("snapshots: %+v %v", snaps, err)
	}
	if _, err := r.Backup(ctx, repo, BackupOptions{Host: "bwf", Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	if err := r.ForgetPrune(ctx, repo, Retention{KeepDaily: 1}); err != nil {
		t.Fatal(err)
	}
	if snaps, _ := r.Snapshots(ctx, repo); len(snaps) != 1 {
		t.Errorf("after forget: %d snapshots, want 1 (--group-by '' groups both)", len(snaps))
	}
	if err := r.Check(ctx, repo, "5%"); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "restore")
	if err := r.Restore(ctx, repo, "latest", target, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := readRestored(t, target, "a.bin"), mustRead(t, filepath.Join(src, "a.bin")); !bytes.Equal(got, want) {
		t.Error("restored file differs")
	}
	bad := repo
	bad.Password = "wrong"
	if _, err := r.Snapshots(ctx, bad); !IsBadPassword(err) {
		t.Errorf("wrong password: %v", err)
	}
	if err := r.Check(ctx, Repo{URL: filepath.Join(base, "nothing"), Password: testPassword}, ""); !IsNoRepo(err) {
		t.Errorf("no repository: %v", err)
	}
	// A partial backup (an unreadable file) is a success with a warning.
	if os.Geteuid() != 0 && runtime.GOOS != "windows" { // Windows has no file modes
		un := filepath.Join(src, "unreadable")
		writeRandom(t, un, 10)
		os.Chmod(un, 0)
		res, err := r.Backup(ctx, repo, BackupOptions{Host: "bwf", Sources: []string{src}})
		if err != nil || !res.Partial || res.SnapshotID == "" {
			t.Errorf("partial backup: %+v %v", res, err)
		}
	}
}

// TestRealStaleLockAfterKill: a restic killed with SIGKILL during an
// operation leaves its lock; the next operation reports "locked" until a
// plain unlock (which the runner does before each operation) removes it.
func TestRealStaleLockAfterKill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGKILL")
	}
	r := realRestic(t)
	ctx := context.Background()
	base := t.TempDir()
	repo := Repo{URL: filepath.Join(base, "repo"), Password: testPassword}
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(base, "src")
	writeRandom(t, filepath.Join(src, "big"), 40_000_000)
	cmd := r.command(ctx, repo, "backup", "--json", "--", src)
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Wait for the lock to exist, then kill restic without a chance to
	// clean up.
	// Only a finished lock file counts: restic writes each file under a
	// temporary name first (slowly on macOS, which syncs to the disk), and
	// a kill before the rename leaves no lock that restic reads.
	locks := func() []string {
		ents, _ := os.ReadDir(filepath.Join(repo.URL, "locks"))
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		return names
	}
	isLock := func(names []string) bool {
		return slices.ContainsFunc(names, func(n string) bool {
			_, err := hex.DecodeString(n)
			return err == nil && len(n) == 64
		})
	}
	deadline := time.Now().Add(20 * time.Second)
	for !isLock(locks()) {
		if time.Now().After(deadline) {
			t.Fatalf("restic made no lock: %q", locks())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cmd.Process.Signal(syscall.SIGKILL)
	io.Copy(io.Discard, stdout)
	cmd.Wait()
	if !isLock(locks()) {
		t.Skipf("restic removed its lock before it was killed: %q", locks())
	}
	if err := r.ForgetPrune(ctx, repo, Retention{KeepDaily: 1}); !IsLocked(err) {
		t.Fatalf("prune after a kill: %v, want locked (locks %q)", err, locks())
	}
	if err := r.Unlock(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Backup(ctx, repo, BackupOptions{Sources: []string{src}}); err != nil {
		t.Errorf("backup after unlock: %v", err)
	}
}

// methodLog records the methods and paths of requests to a handler.
type methodLog struct {
	mu   sync.Mutex
	reqs []string
	h    http.Handler
}

func (m *methodLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.reqs = append(m.reqs, r.Method+" "+r.URL.Path)
	m.mu.Unlock()
	m.h.ServeHTTP(w, r)
}

func (m *methodLog) writes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, r := range m.reqs {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
			out = append(out, r)
		}
	}
	return out
}

func (m *methodLog) reset() {
	m.mu.Lock()
	m.reqs = nil
	m.mu.Unlock()
}

// TestRealRESTPasswordOnStdin: the password on standard input works over
// the rest: backend too (init, backup, snapshots, check, restore), served
// by bwf's own storage service as a friend's box would; and reading with
// NoLock writes nothing, so a restore works from a friend whose quota is
// full.
func TestRealRESTPasswordOnStdin(t *testing.T) {
	r := realRestic(t)
	ctx := context.Background()
	svc, err := storage.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	area, err := svc.Add(ctx, "0123456789abcdef0123456789abcdef", netip.MustParseAddr("fd00::1"), storage.Policy{QuotaBytes: 50_000_000}, storage.HoldRule{}, storage.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	log := &methodLog{h: area}
	srv := httptest.NewServer(log)
	defer srv.Close()
	setID := "fedcba98765432100123456789abcdef"
	repo := Repo{URL: "rest:" + srv.URL + "/sets/" + setID + "/", Password: testPassword}
	base := t.TempDir()
	src := filepath.Join(base, "src")
	writeRandom(t, filepath.Join(src, "a.bin"), 300_000)
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Backup(ctx, repo, BackupOptions{Host: "bwf", Tags: []string{"bwf-set"}, Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Check(ctx, repo, ""); err != nil {
		t.Fatal(err)
	}
	bad := repo
	bad.Password = "wrong"
	if _, err := r.Snapshots(ctx, bad); !IsBadPassword(err) {
		t.Errorf("wrong password over rest: %v", err)
	}

	ro := repo
	ro.NoLock = true
	log.reset()
	snaps, err := r.Snapshots(ctx, ro)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("no-lock snapshots: %v %v", snaps, err)
	}
	target := filepath.Join(base, "restored")
	if err := r.Restore(ctx, ro, "latest", target, nil); err != nil {
		t.Fatalf("no-lock restore: %v", err)
	}
	if w := log.writes(); len(w) > 0 {
		t.Errorf("reading with --no-lock wrote to the friend: %v", w)
	}
	if got, want := readRestored(t, target, "a.bin"), mustRead(t, filepath.Join(src, "a.bin")); !bytes.Equal(got, want) {
		t.Error("restored file differs")
	}
}

// TestRealRESTFullQuotaRead: a friend whose quota is full answers 507 to
// every upload, a restic lock file included; reading with NoLock still
// works there, reading with a lock does not.
func TestRealRESTFullQuotaRead(t *testing.T) {
	r := realRestic(t)
	ctx := context.Background()
	svc, err := storage.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const quota = 2_000_000
	area, err := svc.Add(ctx, "0123456789abcdef0123456789abcdef", netip.MustParseAddr("fd00::1"), storage.Policy{QuotaBytes: quota}, storage.HoldRule{}, storage.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(area)
	defer srv.Close()
	repo := Repo{URL: "rest:" + srv.URL + "/sets/fedcba98765432100123456789abcdef/", Password: testPassword}
	base := t.TempDir()
	src := filepath.Join(base, "src")
	writeRandom(t, filepath.Join(src, "a.bin"), 300_000)
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Backup(ctx, repo, BackupOptions{Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	// Fill the rest of the quota on disk (restic itself retries a 507
	// for many minutes), and let the area measure it.
	if err := os.WriteFile(filepath.Join(area.Dir(), "filler"), make([]byte, quota), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := area.Rescan(); err != nil {
		t.Fatal(err)
	}
	if area.UsedBytes() < quota {
		t.Fatalf("the area is not full: %d of %d", area.UsedBytes(), quota)
	}
	ro := repo
	ro.NoLock = true
	if err := r.Restore(ctx, ro, "latest", filepath.Join(base, "out"), nil); err != nil {
		t.Errorf("no-lock restore from a full area: %v", err)
	}
}

// TestLocateBundled: the bundled copy comes after --restic and
// BWF_RESTIC and before PATH; ../libexec/bwf/restic first, then a restic
// next to the program; the program's links are resolved first; a
// directory named restic is skipped (contracts §27.4.4).
func TestLocateBundled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fakes")
	}
	// The temporary folder's own links resolved (/var is /private/var on
	// macOS): the bundled copy is found next to the real program.
	root := evalTemp(t)
	bin := filepath.Join(root, "usr", "bin")
	libexec := filepath.Join(root, "usr", "libexec", "bwf")
	for _, d := range []string{bin, libexec} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bwfd := filepath.Join(bin, "bwfd")
	write := func(p string) {
		t.Helper()
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(bwfd)
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	exe := func() (string, error) { return bwfd, nil }
	onPath := filepath.Join(evalTemp(t), "restic")
	write(onPath)
	lookPath := func(string) (string, error) { return onPath, nil }
	check := func(name string, exe func() (string, error), e map[string]string, wantPath, wantSrc string) {
		t.Helper()
		p, src, err := locate("", env(e), exe, lookPath)
		if err != nil || p != wantPath || src != wantSrc {
			t.Errorf("%s: %q %q %v; want %q %q", name, p, src, err, wantPath, wantSrc)
		}
	}

	check("nothing bundled: PATH", exe, nil, onPath, "path")

	// A directory named restic next to bwfd is not a program.
	if err := os.Mkdir(filepath.Join(bin, "restic"), 0o755); err != nil {
		t.Fatal(err)
	}
	check("a directory is skipped", exe, nil, onPath, "path")
	os.Remove(filepath.Join(bin, "restic"))

	same := filepath.Join(bin, "restic")
	write(same)
	check("next to bwfd", exe, nil, same, "bundled")

	lib := filepath.Join(libexec, "restic")
	write(lib)
	check("libexec first", exe, nil, lib, "bundled")

	// BWF_RESTIC and --restic still win.
	check("env wins", exe, map[string]string{"BWF_RESTIC": onPath}, onPath, "env")
	if p, src, err := locate(onPath, env(nil), exe, lookPath); err != nil || p != onPath || src != "flag" {
		t.Errorf("flag wins: %q %q %v", p, src, err)
	}

	// A link to bwfd elsewhere (as /usr/local/bin/bwfd on a Mac) finds
	// the copy next to the real program.
	if runtime.GOOS != "windows" { // os.Symlink needs a privilege on Windows
		link := filepath.Join(evalTemp(t), "bwfd")
		if err := os.Symlink(bwfd, link); err != nil {
			t.Fatal(err)
		}
		check("links resolved", func() (string, error) { return link, nil }, nil, lib, "bundled")
	}

	// A program path that cannot be found falls through to PATH.
	check("no executable", func() (string, error) { return "", errors.New("unknown") }, nil, onPath, "path")
}

// evalTemp is a new temporary folder with its links resolved.
func evalTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestRealRestoreForms: the two forms the restore layout uses (contracts
// §19.12.1) with real restic: <id>:<parent> with --include /<name>/<sub>
// restores the folder under the target; <id>:<folder> with --include
// /<sub> (a destination that cannot be replaced) restores its contents.
func TestRealRestoreForms(t *testing.T) {
	r := realRestic(t)
	ctx := context.Background()
	base := t.TempDir()
	src := filepath.Join(base, "src", "photos")
	writeRandom(t, filepath.Join(src, "2025", "a.jpg"), 1000)
	writeRandom(t, filepath.Join(src, "2024", "b.jpg"), 1000)
	repo := Repo{URL: filepath.Join(base, "repo"), Password: testPassword}
	if err := r.Init(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Backup(ctx, repo, BackupOptions{Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	tree := filepath.ToSlash(src)
	if vol := filepath.VolumeName(src); vol != "" {
		tree = "/" + strings.TrimSuffix(vol, ":") + filepath.ToSlash(src[len(vol):])
	}
	parent, name := tree[:strings.LastIndex(tree, "/")], tree[strings.LastIndex(tree, "/")+1:]
	t1 := filepath.Join(base, "t1")
	if _, err := r.RestoreWithWarnings(ctx, repo, "latest:"+parent, t1, []string{"/" + name + "/2025"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(t1, name, "2025", "a.jpg")); err != nil {
		t.Error("parent form:", err)
	}
	if _, err := os.Stat(filepath.Join(t1, name, "2024")); err == nil {
		t.Error("parent form restored what was not included")
	}
	t2 := filepath.Join(base, "t2")
	os.Mkdir(t2, 0o700)
	if _, err := r.RestoreWithWarnings(ctx, repo, "latest:"+tree, t2, []string{"/2025"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(t2, "2025", "a.jpg")); err != nil {
		t.Error("folder form:", err)
	}
	if _, err := os.Stat(filepath.Join(t2, "2024")); err == nil {
		t.Error("folder form restored what was not included")
	}
}
