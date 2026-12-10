package tray

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// fakeBwfdEnv switches the test executable into a fake bwfd (TestMain):
// it writes its arguments, what it read from standard input and whether
// it leads its own session to standard output, then exits 3.
const fakeBwfdEnv = "BWF_TRAY_TEST_FAKE_BWFD"

func TestMain(m *testing.M) {
	if v := os.Getenv(sleeperEnv); v != "" {
		sleeper(v) // stop_test.go; never returns
	}
	if os.Getenv(fakeBwfdEnv) == "1" {
		in, _ := io.ReadAll(os.Stdin)
		leader := "unknown"
		if runtime.GOOS != "windows" {
			leader = fmt.Sprint(sessionLeader())
		}
		fmt.Printf("fake bwfd args=%q stdin=%q session-leader=%s\n", os.Args[1:], in, leader)
		fmt.Fprintln(os.Stderr, "fake bwfd on stderr")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

// fakeProc is a started fake bwfd: Wait returns when the test sends the
// status.
type fakeProc struct{ status chan int }

func (p *fakeProc) Wait() int { return <-p.status }

// Kill makes Wait return -1 (unless a status is already waiting).
func (p *fakeProc) Kill() error {
	select {
	case p.status <- -1:
	default:
	}
	return nil
}

// recorder is a StartFunc that records each start.
type recorder struct {
	mu     sync.Mutex
	starts []string // program + args
	logs   []string // the log file's name
	procs  []*fakeProc
	err    error
}

func (r *recorder) start(program string, args []string, log *os.File) (Process, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	r.starts = append(r.starts, strings.Join(append([]string{program}, args...), " "))
	r.logs = append(r.logs, log.Name())
	p := &fakeProc{status: make(chan int, 1)}
	r.procs = append(r.procs, p)
	return p, nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.starts)
}

// install makes dir/bwf-tray and dir/bwfd (empty files) and returns the
// tray's path.
func install(t *testing.T, withBwfd bool) (exe, bwfd string) {
	t.Helper()
	dir := t.TempDir()
	exe = filepath.Join(dir, "bwf-tray")
	bwfd = filepath.Join(dir, "bwfd")
	os.WriteFile(exe, nil, 0o755)
	if withBwfd {
		os.WriteFile(bwfd, nil, 0o755)
	}
	return exe, bwfd
}

// TestBwfdNextTo: bwfd (bwfd.exe on Windows) in the tray's directory,
// a regular file; nothing else.
func TestBwfdNextTo(t *testing.T) {
	exe, bwfd := install(t, true)
	if got := BwfdNextTo(exe, "linux"); got != bwfd {
		t.Errorf("linux: %q", got)
	}
	if got := BwfdNextTo(exe, "windows"); got != "" {
		t.Errorf("windows without bwfd.exe: %q", got)
	}
	os.WriteFile(bwfd+".exe", nil, 0o755)
	if got := BwfdNextTo(exe, "windows"); got != bwfd+".exe" {
		t.Errorf("windows: %q", got)
	}
	exe2, _ := install(t, false)
	os.Mkdir(filepath.Join(filepath.Dir(exe2), "bwfd"), 0o755) // a directory is not a program
	if got := BwfdNextTo(exe2, "linux"); got != "" {
		t.Errorf("directory: %q", got)
	}
	if got := BwfdNextTo("", "linux"); got != "" {
		t.Errorf("no executable: %q", got)
	}
}

// TestLauncherBackoff: the first start at the first failure, never a
// second while ours runs, then 10 s, 60 s, 5 min and 5 min after each
// exit; the exact program, arguments and log; the notices and log lines;
// the reset after 10 minutes of answers, and not before.
func TestLauncherBackoff(t *testing.T) {
	exe, bwfd := install(t, true)
	data := filepath.Join(t.TempDir(), "data")
	rec := &recorder{}
	var logs bytes.Buffer
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: data, Start: rec.start, GOOS: "linux",
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	logPath := filepath.Join(data, "bwfd.log")
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	want := func(n int) {
		t.Helper()
		if got := rec.count(); got != n {
			t.Fatalf("%d starts, want %d", got, n)
		}
	}
	exit := func(d time.Duration, status int) {
		t.Helper()
		p := rec.procs[len(rec.procs)-1]
		p.status <- status
		got := <-l.Exits()
		if got != status {
			t.Fatalf("exit status %d, want %d", got, status)
		}
		if n := l.Exited(at(d), got); n != fmt.Sprintf("bwfd stopped (status %d); see %s", status, logPath) {
			t.Fatalf("exit notice %q", n)
		}
	}

	if n := l.Unreachable(at(0)); n != "Starting bwfd." {
		t.Fatalf("first notice %q", n)
	}
	want(1)
	if rec.starts[0] != bwfd+" --mode client" || rec.logs[0] != logPath {
		t.Errorf("start %q, log %q", rec.starts[0], rec.logs[0])
	}
	// Ours is running: no second start, however long it takes.
	for _, d := range []time.Duration{time.Second, 10 * time.Minute} {
		if n := l.Unreachable(at(d)); n != "" {
			t.Errorf("while running: %q", n)
		}
	}
	want(1)

	// After each exit: 10 s, 60 s, 5 min, 5 min.
	end := 10 * time.Minute
	for i, wait := range []time.Duration{10 * time.Second, 60 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		exit(end, 1)
		if n := l.Unreachable(at(end + wait - time.Second)); n != "" {
			t.Fatalf("start %d came early: %q", i+2, n)
		}
		want(i + 1)
		if n := l.Unreachable(at(end + wait)); n != "Starting bwfd." {
			t.Fatalf("start %d: %q", i+2, n)
		}
		want(i + 2)
		end += wait + time.Second
	}

	// Answers for less than 10 minutes do not reset the back-off.
	l.Answered(at(end))
	l.Answered(at(end + 9*time.Minute))
	exit(end+9*time.Minute, 1)
	l.Unreachable(at(end + 9*time.Minute + time.Minute))
	want(5)
	// Answers for 10 minutes do: the next start is at once.
	l.Answered(at(end + 20*time.Minute))
	l.Answered(at(end + 30*time.Minute))
	if n := l.Unreachable(at(end + 30*time.Minute + time.Second)); n != "Starting bwfd." {
		t.Fatalf("after the reset: %q", n)
	}
	want(6)
	// A failure in between makes the answers count from the start again.
	l.Answered(at(end + 31*time.Minute))
	exit(end+31*time.Minute, 0)
	l.Unreachable(at(end + 31*time.Minute + 10*time.Second)) // starts (10 s after the exit)
	want(7)
	exit(end+32*time.Minute, 1)
	l.Answered(at(end + 33*time.Minute))
	l.Unreachable(at(end + 34*time.Minute)) // 60 s after the exit at 32 min: due
	want(8)

	out := logs.String()
	for _, s := range []string{"tray: starting bwfd", "program=" + bwfd, "bwfd exited with status 1; see " + logPath} {
		// The text handler quotes a message, doubling the backslashes of
		// a Windows path.
		if q := strconv.Quote(s); !strings.Contains(out, s) && !strings.Contains(out, q[1:len(q)-1]) {
			t.Errorf("log lacks %q:\n%s", s, out)
		}
	}
	if fi, err := os.Stat(data); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700) {
		t.Errorf("data directory: %v %v", fi, err)
	}
}

// TestLauncherMissing: no bwfd next to the tray: logged at Error once,
// the notice at each would-be start, never a start.
func TestLauncherMissing(t *testing.T) {
	exe, _ := install(t, false)
	rec := &recorder{}
	var logs bytes.Buffer
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), Start: rec.start, GOOS: "linux",
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	t0 := time.Now()
	for i, d := range []time.Duration{0, 10 * time.Second, 70 * time.Second} {
		if n := l.Unreachable(t0.Add(d)); n != "Cannot start bwfd: it is not installed next to bwf-tray" {
			t.Errorf("%d: %q", i, n)
		}
	}
	if rec.count() != 0 {
		t.Error("started something")
	}
	if c := strings.Count(logs.String(), "level=ERROR"); c != 1 {
		t.Errorf("%d error lines:\n%s", c, logs.String())
	}
}

// TestLauncherStartError: a start that fails is reported, and the
// back-off counts from it.
func TestLauncherStartError(t *testing.T) {
	exe, _ := install(t, true)
	rec := &recorder{err: fmt.Errorf("exec format error")}
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), Start: rec.start, GOOS: "linux"})
	t0 := time.Now()
	if n := l.Unreachable(t0); n != "Cannot start bwfd: exec format error" {
		t.Errorf("%q", n)
	}
	if n := l.Unreachable(t0.Add(5 * time.Second)); n != "" {
		t.Errorf("no back-off: %q", n)
	}
	if n := l.Unreachable(t0.Add(10 * time.Second)); n != "Cannot start bwfd: exec format error" {
		t.Errorf("%q", n)
	}
}

// TestLauncherLog: the directory 0700, the file 0600 and appended; a
// file of 10 MiB or more is renamed to bwfd.log.1 (replacing it) first.
func TestLauncherLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "bwf")
	path := filepath.Join(dir, "bwfd.log")
	write := func(s string) {
		t.Helper()
		f, err := openLauncherLog(path)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}
	write("one\n")
	write("two\n")
	if b, _ := os.ReadFile(path); string(b) != "one\ntwo\n" {
		t.Errorf("not appended: %q", b)
	}
	if runtime.GOOS != "windows" { // Windows has no file modes; the profile's ACL protects the log
		if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
			t.Errorf("directory %v", fi.Mode().Perm())
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("file %v", fi.Mode().Perm())
		}
	}
	// Just under the limit: kept.
	os.Truncate(path, logRotateSize-1)
	write("x")
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Error("rotated below 10 MiB")
	}
	// At the limit: renamed, replacing an older .1.
	os.WriteFile(path+".1", []byte("old"), 0o600)
	write("three\n")
	if fi, _ := os.Stat(path + ".1"); fi == nil || fi.Size() != logRotateSize {
		t.Errorf(".1 is %v", fi)
	}
	if b, _ := os.ReadFile(path); string(b) != "three\n" {
		t.Errorf("new log %q", b)
	}
}

// TestStartDetached: the real start runs the program with exactly the
// arguments, the null device as standard input, output and errors
// appended to the log, in a session of its own (Unix); Wait returns the
// exit status. The program is this test executable as a fake bwfd.
func TestStartDetached(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake bwfd is a symlink to the test executable")
	}
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs a privilege on Windows")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := install(t, false)
	if err := os.Symlink(self, filepath.Join(filepath.Dir(exe), "bwfd")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeBwfdEnv, "1")
	data := filepath.Join(t.TempDir(), "data")
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: data})
	os.MkdirAll(data, 0o700)
	os.WriteFile(l.LogPath(), []byte("earlier\n"), 0o600)
	if n := l.Unreachable(time.Now()); n != "Starting bwfd." {
		t.Fatalf("%q", n)
	}
	select {
	case st := <-l.Exits():
		if st != 3 {
			t.Errorf("status %d", st)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the fake bwfd did not exit")
	}
	b, _ := os.ReadFile(l.LogPath())
	want := "earlier\nfake bwfd args=[\"--mode\" \"client\"] stdin=\"\" session-leader=true\nfake bwfd on stderr\n"
	if string(b) != want {
		t.Errorf("log:\n%q\nwant\n%q", b, want)
	}
}

// TestAppLauncher: the loop starts bwfd only after a poll found nothing
// listening, never while the socket answers or answers with an HTTP
// error; the notices reach the menu.
func TestAppLauncher(t *testing.T) {
	exe, _ := install(t, true)
	rec := &recorder{}
	l := NewLauncher(LauncherConfig{Executable: exe, DataDir: t.TempDir(), Start: rec.start, GOOS: "linux"})
	clk := newFakeClock()
	ctx := context.Background()

	// Answers, and an HTTP error answer: no start.
	api := localapitest.New(t)
	api.Set("GET /v1/status", 200, devStatus())
	a := NewApp(Config{API: api.Client(), Backend: newFakeBackend(), Clock: clk, Launcher: l})
	a.poll(ctx)
	api.Set("GET /v1/status", 500, map[string]string{"error": "boom"})
	a.poll(ctx)
	if rec.count() != 0 {
		t.Fatal("started while the socket answers")
	}

	// Nothing listens: the loop starts bwfd and shows it; the child's
	// exit is shown too.
	be := newFakeBackend()
	a = NewApp(Config{API: localapi.NewClient(filepath.Join(t.TempDir(), "none.sock")), Backend: be, Clock: clk, Launcher: l})
	cx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { a.Loop(cx); close(done) }()
	defer func() { cancel(); <-done }()
	waitNotice := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for be.last().Items[ItemNotice].Title != want {
			if time.Now().After(deadline) {
				t.Fatalf("notice %q, want %q", be.last().Items[ItemNotice].Title, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitNotice("Starting bwfd.")
	if rec.count() != 1 {
		t.Fatalf("%d starts", rec.count())
	}
	rec.procs[0].status <- 1
	waitNotice(fmt.Sprintf("bwfd stopped (status 1); see %s", l.LogPath()))
}

// TestLauncherCompiles: the per-system files vet for every system the
// tray is built for (contracts §27.15.1).
func TestLauncherCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go vet")
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		out, err := goCmd(goos, "vet", ".")
		if err != nil {
			t.Errorf("go vet for %s: %v\n%s", goos, err, out)
		}
	}
}

// goCmd runs the go command for goos in this package's directory.
func goCmd(goos string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
	return cmd.CombinedOutput()
}

// TestLauncherEnder: Ender ends the running child only; its exit comes
// through Exits as usual, and then there is nothing to end.
func TestLauncherEnder(t *testing.T) {
	l, _, _ := newWriterLauncher(t, "")
	if l.Ender() != nil || l.Running() {
		t.Fatal("an ender before any start")
	}
	now := time.Now()
	l.Unreachable(now)
	end := l.Ender()
	if end == nil || !l.Running() {
		t.Fatal("no ender for the running child")
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if st := <-l.Exits(); st != -1 {
		t.Fatalf("status %d", st)
	}
	l.Exited(now, -1)
	if l.Ender() != nil || l.Running() {
		t.Error("an ender after the exit")
	}
}
