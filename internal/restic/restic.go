// Package restic runs the restic binary for the box's own backup sets
// (contracts §19.9). restic is an external program (BSD-2-Clause); bwf
// never imports it as a Go module.
//
// Secrets: a set's restic password is handed to restic on its standard
// input (the password and a newline, then standard input is closed).
// restic reads the password there when standard input is not a terminal.
// The password is never in argv, in the environment or in a file. The
// child's environment is built from scratch (PATH, HOME, TMPDIR and
// RESTIC_CACHE_DIR only), so no RESTIC_* variable of bwfd's own
// environment (RESTIC_PASSWORD, RESTIC_REPOSITORY, ...) reaches it. No
// restic command that reads anything else from standard input is used.
//
// Cancellation: when the context of an operation ends, restic gets
// SIGINT, on which it removes its lock and exits; if it is still running
// after StopGrace it is killed. A killed restic can leave a stale lock;
// Unlock (a plain "restic unlock", which removes only stale locks)
// clears it, and the runner calls it before each operation on a local
// repository.
//
// This package imports internal/state only for state.SecretString.
package restic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/state"
)

// MinVersion is the oldest restic bwf runs. Only 0.18.0 has been measured
// (password on standard input for every command over the local and rest:
// backends, --group-by ”, the exit codes and messages parsed here), so
// that is the minimum until an older version is measured (contracts
// §19.9; the contract's provisional 0.16.0 could not be checked).
var MinVersion = Version{0, 18, 0}

// StopGrace is how long restic may take to stop after SIGINT before it is
// killed. A variable so that tests can shorten it.
var StopGrace = 10 * time.Second

// versionTimeout bounds "restic version".
const versionTimeout = 15 * time.Second

// maxErrBytes bounds how much of restic's standard error is kept for an
// error message; maxJSONBytes bounds a JSON answer (snapshots).
const (
	maxErrBytes  = 64 << 10
	maxJSONBytes = 64 << 20
)

// Exit codes of restic 0.18 (restic(1), "EXIT STATUS").
const (
	ExitOK          = 0
	ExitFatal       = 1
	ExitPartial     = 3  // backup: some source files could not be read; the snapshot was written
	ExitNoRepo      = 10 // the repository does not exist
	ExitLocked      = 11 // the repository is already locked
	ExitBadPassword = 12 // wrong password (or no key)
)

// Version is a restic release number.
type Version struct{ Major, Minor, Patch int }

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// Less reports whether v is older than o.
func (v Version) Less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}

// versionRE matches the first line of "restic version":
// "restic 0.18.0 compiled with go1.24.1 on linux/amd64" (development
// builds add a suffix: "restic 0.18.0-dev (compiled manually) ...").
var versionRE = regexp.MustCompile(`^restic (\d+)\.(\d+)\.(\d+)`)

// ParseVersion reads the output of "restic version".
func ParseVersion(out string) (Version, error) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	m := versionRE.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return Version{}, fmt.Errorf("unexpected output of \"restic version\": %q", truncate(line, 80))
	}
	var v Version
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	v.Patch, _ = strconv.Atoi(m[3])
	return v, nil
}

// Locate finds the restic binary (contracts §19.9, §27.4.4): explicit
// (bwfd's --restic flag) if set, else the BWF_RESTIC environment
// variable, else the copy bundled with bwf next to the running program,
// else "restic" on PATH. It returns the path and where it came from
// ("flag", "env", "bundled" or "path").
func Locate(explicit string, getenv func(string) string) (path, source string, err error) {
	return locate(explicit, getenv, os.Executable, exec.LookPath)
}

// BundledNames are where the bundled restic is looked for, relative to
// the directory of the running program (links resolved), in this order
// (contracts §27.4.4): the Linux packages and the image install bwfd in
// /usr/bin and restic in /usr/libexec/bwf; the MSI and the macOS app put
// restic next to bwfd. ../libexec comes first so that /usr/bin/bwfd never
// picks a distribution's older /usr/bin/restic over the bundled copy.
func BundledNames(goos string) []string {
	exe := "restic"
	if goos == "windows" {
		exe = "restic.exe"
	}
	return []string{filepath.Join("..", "libexec", "bwf", "restic"), exe}
}

// locate is Locate with the running program and the PATH lookup given,
// for tests.
func locate(explicit string, getenv func(string) string, executable func() (string, error),
	lookPath func(string) (string, error)) (path, source string, err error) {
	switch {
	case explicit != "":
		path, source = explicit, "flag"
	case getenv != nil && getenv("BWF_RESTIC") != "":
		path, source = getenv("BWF_RESTIC"), "env"
	default:
		if p := bundled(executable); p != "" {
			path, source = p, "bundled"
			break
		}
		p, err := lookPath("restic")
		if err != nil {
			return "", "path", errors.New("restic was not found on PATH; install restic " + MinVersion.String() + " or newer, or point bwfd at it with --restic or BWF_RESTIC")
		}
		return p, "path", nil
	}
	if !filepath.IsAbs(path) {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
	}
	fi, err := os.Stat(path)
	switch {
	case err != nil:
		return path, source, fmt.Errorf("restic was not found at %s (from %s): %v", path, sourceName(source), errors.Unwrap(err))
	case !isProgram(fi, path, runtime.GOOS):
		return path, source, fmt.Errorf("%s (from %s) is not an executable program", path, sourceName(source))
	}
	return path, source, nil
}

// isProgram reports whether fi (the file at path) can be run. Windows
// files have no execute bits (Go reports 0666 or 0444 for every file):
// there a program is a regular file named .exe.
func isProgram(fi fs.FileInfo, path, goos string) bool {
	if !fi.Mode().IsRegular() {
		return false
	}
	if goos == "windows" {
		return strings.EqualFold(filepath.Ext(path), ".exe")
	}
	return fi.Mode()&0o111 != 0
}

// bundled is the first bundled restic that exists as a regular file
// next to the running program, or "".
func bundled(executable func() (string, error)) string {
	exe, err := executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	dir := filepath.Dir(exe)
	for _, name := range BundledNames(runtime.GOOS) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

func sourceName(source string) string {
	switch source {
	case "flag":
		return "--restic"
	case "env":
		return "BWF_RESTIC"
	case "bundled":
		return "the copy bundled with bwfd"
	}
	return "PATH"
}

// Env is the environment restic runs in. It is built from scratch for
// every child: only these values (and PATH) are passed.
type Env struct {
	// CacheDir is RESTIC_CACHE_DIR (<data>/cache/restic).
	CacheDir string
	// TempDir is TMPDIR; "" means os.TempDir().
	TempDir string
	// Home is HOME; "" means the data directory's parent is not used and
	// os.UserHomeDir (or "/") is passed.
	Home string
	// Path is PATH; "" means bwfd's own PATH.
	Path string
}

// environ returns the child's environment.
func (e Env) environ() []string {
	path := e.Path
	if path == "" {
		path = os.Getenv("PATH")
	}
	home := e.Home
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		} else {
			home = "/"
		}
	}
	tmp := e.TempDir
	if tmp == "" {
		tmp = os.TempDir()
	}
	env := []string{"PATH=" + path, "HOME=" + home, "TMPDIR=" + tmp}
	if runtime.GOOS == "windows" {
		// Go programs need SystemRoot on Windows (contracts §24.9.1).
		for _, k := range []string{"SystemRoot", "USERPROFILE", "LOCALAPPDATA", "TEMP", "TMP"} {
			if v, ok := os.LookupEnv(k); ok {
				env = append(env, k+"="+v)
			}
		}
	}
	if e.CacheDir != "" {
		env = append(env, "RESTIC_CACHE_DIR="+e.CacheDir)
	}
	return env
}

// Restic runs one restic binary. It is safe for concurrent use; keeping
// operations on one repository apart is the caller's job (the runner's
// per-set lock).
type Restic struct {
	Path    string
	Version Version
	Env     Env
}

// Probe runs "restic version" at path and returns a Restic for it, or an
// error that says why it cannot be used (not found, not runnable, older
// than MinVersion). The error message is meant for the user.
func Probe(ctx context.Context, path string, env Env) (*Restic, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = env.environ()
	cmd.Stdin = nil // /dev/null
	var out, errb limitedBuffer
	out.limit, errb.limit = 4096, 4096
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("cannot run restic at %s: %s", path, truncate(msg, 200))
	}
	v, err := ParseVersion(out.String())
	if err != nil {
		return nil, fmt.Errorf("%s does not look like restic: %v", path, err)
	}
	if v.Less(MinVersion) {
		return nil, fmt.Errorf("restic %s at %s is too old: bwf needs restic %s or newer", v, path, MinVersion)
	}
	return &Restic{Path: path, Version: v, Env: env}, nil
}

// Error is a failed restic run. Message is restic's own message (its
// "Fatal: ..." line or its JSON exit_error message), never a password.
type Error struct {
	Op       string // "backup", "init", ...
	ExitCode int    // -1 if restic did not exit by itself (killed, not started)
	Message  string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("restic %s failed (exit code %d)", e.Op, e.ExitCode)
	}
	return fmt.Sprintf("restic %s: %s", e.Op, e.Message)
}

// IsLocked reports whether err says the repository is locked by another
// restic (exit code 11, or the message of older versions).
func IsLocked(err error) bool {
	var re *Error
	return errors.As(err, &re) && (re.ExitCode == ExitLocked || strings.Contains(re.Message, "already locked"))
}

// IsNoRepo reports whether err says there is no repository at the URL.
func IsNoRepo(err error) bool {
	var re *Error
	if !errors.As(err, &re) {
		return false
	}
	m := strings.ToLower(re.Message)
	return re.ExitCode == ExitNoRepo || strings.Contains(m, "repository does not exist") ||
		strings.Contains(m, "unable to open config file")
}

// IsBadPassword reports whether err says the password opens no key.
func IsBadPassword(err error) bool {
	var re *Error
	return errors.As(err, &re) && (re.ExitCode == ExitBadPassword || strings.Contains(re.Message, "wrong password"))
}

// Repo names one repository and the password that opens it.
type Repo struct {
	// URL is a local path or a restic URL ("rest:http://...").
	URL string
	// Password is the set's derived password (household.SetPassword). It
	// goes to restic's standard input only.
	Password state.SecretString
	// NoLock adds --no-lock: restic writes nothing to the repository
	// (used for reading a friend's mirror, which bwf only reads).
	NoLock bool
	// NoCache adds --no-cache: restic reads every file from the
	// repository itself. Used for a friend's mirror: the copy has the
	// local repository's id (its config is copied byte for byte), so with
	// the shared cache restic would answer from the local cache and a
	// damaged or altered copy would go unnoticed (contracts §19.12).
	NoCache bool
	// KeyHint, if set, adds --key-hint: the key file restic tries first
	// (it still tries the others if that one does not open). Used for a
	// friend's mirror with the id of the local repository's key, so that
	// restic does not spend its time on other key files there.
	KeyHint string
	// URLInEnv passes URL in the child's environment (RESTIC_REPOSITORY)
	// instead of argv: a device's session URL carries the forwarder token
	// (contracts §24.5.2), which another local user could read from the
	// process list.
	URLInEnv bool
}

// command builds the exec.Cmd for one restic operation on repo. args
// follow "-r URL" (and --no-lock). The password is the child's standard
// input; argv and the environment never contain it. Exported to tests in
// this package through buildCmd.
func (r *Restic) command(ctx context.Context, repo Repo, args ...string) *exec.Cmd {
	var argv []string
	if !repo.URLInEnv {
		argv = []string{"-r", repo.URL}
	}
	if repo.NoLock {
		argv = append(argv, "--no-lock")
	}
	if repo.NoCache {
		argv = append(argv, "--no-cache")
	}
	if repo.KeyHint != "" {
		argv = append(argv, "--key-hint", repo.KeyHint)
	}
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, r.Path, argv...)
	cmd.Env = r.Env.environ()
	if repo.URLInEnv {
		cmd.Env = append(cmd.Env, "RESTIC_REPOSITORY="+repo.URL)
	}
	// A strings.Reader is not an *os.File, so os/exec makes a pipe and
	// copies the password into it, then closes it: restic sees a pipe
	// (not a terminal), reads the password line, and later reads get EOF.
	cmd.Stdin = strings.NewReader(repo.Password.Reveal() + "\n")
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = StopGrace
	return cmd
}

// run runs one restic operation. Each line of standard output is passed
// to onLine (nil: ignored). On failure it returns an *Error with restic's
// message, or the context's error if the operation was cancelled.
func (r *Restic) run(ctx context.Context, op string, repo Repo, onLine func([]byte), args ...string) (exitCode int, err error) {
	return r.runWith(ctx, op, repo, onLine, &errCollector{}, args...)
}

// runWith is run with the caller's collector of standard error, for the
// operations that report restic's warnings (lines on standard error of a
// run that succeeded).
func (r *Restic) runWith(ctx context.Context, op string, repo Repo, onLine func([]byte), stderr *errCollector, args ...string) (exitCode int, err error) {
	return r.runEnv(ctx, op, repo, onLine, stderr, nil, args...)
}

// runEnv is runWith with extra variables (never a secret) appended to the
// child's environment.
func (r *Restic) runEnv(ctx context.Context, op string, repo Repo, onLine func([]byte), stderr *errCollector, extraEnv []string, args ...string) (exitCode int, err error) {
	cmd := r.command(ctx, repo, args...)
	cmd.Env = append(cmd.Env, extraEnv...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return -1, &Error{Op: op, ExitCode: -1, Message: err.Error()}
	}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return -1, &Error{Op: op, ExitCode: -1, Message: "cannot start restic: " + err.Error()}
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		if onLine != nil {
			onLine(sc.Bytes())
		}
	}
	io.Copy(io.Discard, stdout) // a line beyond the buffer: drain the rest
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return -1, fmt.Errorf("restic %s stopped: %w", op, context.Cause(ctx))
	}
	if werr == nil {
		return 0, nil
	}
	code := -1
	var ee *exec.ExitError
	if errors.As(werr, &ee) {
		code = ee.ExitCode()
	}
	msg := stderr.message()
	if msg == "" {
		msg = werr.Error()
	}
	return code, &Error{Op: op, ExitCode: code, Message: msg}
}

// Init creates a repository (format 2) at repo.URL.
func (r *Restic) Init(ctx context.Context, repo Repo) error {
	_, err := r.run(ctx, "init", repo, nil, "init", "--repository-version", "2")
	return err
}

// Unlock removes stale locks (those of restic processes that no longer
// run on this host, or older than 30 minutes). It never removes the lock
// of a running restic.
func (r *Restic) Unlock(ctx context.Context, repo Repo) error {
	_, err := r.run(ctx, "unlock", repo, nil, "unlock")
	return err
}

// BackupOptions are a backup's arguments (contracts §19.9).
type BackupOptions struct {
	Host     string   // --host (bwf: fixed "bwf")
	Tags     []string // --tag each
	Excludes []string // --exclude each (patterns, as restic takes them)
	// ExcludeIfPresent: --exclude-if-present each ("filename[:header]"):
	// a directory holding such a file is left out (but for the file).
	ExcludeIfPresent []string
	Sources          []string // after "--"
	// Progress, when not nil, is called for each status line, on the
	// goroutine that reads restic's output; it must not block. It also
	// adds RESTIC_PROGRESS_FPS=1 to restic's environment, so that restic
	// writes about one status line a second (contracts §28.5.1).
	Progress func(BackupProgress)
}

// BackupProgress is one status line of restic backup --json (contracts
// §28.5.2). restic leaves out a field that is zero. current_files is
// never read: no path of the user's files enters progress.
type BackupProgress struct {
	FilesDone, FilesTotal uint64
	BytesDone, BytesTotal uint64
	SecondsElapsed        int64
	SecondsRemaining      int64 // 0: unknown
	Errors                int64
}

// BackupResult is what a backup reported.
type BackupResult struct {
	SnapshotID string
	// Partial: restic exit code 3, some source files could not be read;
	// the snapshot was written without them.
	Partial bool
	// Warnings counts restic's per-file error messages (the JSON lines of
	// message_type "error" on standard error), and FirstWarning is the
	// first of them ("" if none): "<path>: <reason>".
	Warnings     int
	FirstWarning string
	// Missing are the sources restic skipped because they do not exist
	// ("<path> does not exist, skipping"). restic 0.18 exits 0 when at
	// least one source exists (measured), so this is the only sign.
	Missing []string
	// FilesNew, FilesChanged and DataAdded are the summary's files_new,
	// files_changed and data_added.
	FilesNew     int64
	FilesChanged int64
	DataAdded    int64
}

// Backup runs "restic backup --json". Exit code 3 (some files could not be
// read, the snapshot was written) is a success with Partial set; any other
// non-zero exit is an error.
func (r *Restic) Backup(ctx context.Context, repo Repo, o BackupOptions) (BackupResult, error) {
	args := []string{"backup", "--json"}
	if o.Host != "" {
		args = append(args, "--host", o.Host)
	}
	for _, t := range o.Tags {
		args = append(args, "--tag", t)
	}
	for _, x := range o.ExcludeIfPresent {
		args = append(args, "--exclude-if-present="+x)
	}
	for _, x := range o.Excludes {
		args = append(args, "--exclude="+x)
	}
	args = append(args, "--")
	args = append(args, o.Sources...)
	var res BackupResult
	onLine := func(line []byte) {
		var m struct {
			MessageType  string `json:"message_type"`
			SnapshotID   string `json:"snapshot_id"`
			FilesNew     int64  `json:"files_new"`
			FilesChanged int64  `json:"files_changed"`
			DataAdded    int64  `json:"data_added"`
			// status lines
			FilesDone        uint64 `json:"files_done"`
			TotalFiles       uint64 `json:"total_files"`
			BytesDone        uint64 `json:"bytes_done"`
			TotalBytes       uint64 `json:"total_bytes"`
			SecondsElapsed   int64  `json:"seconds_elapsed"`
			SecondsRemaining int64  `json:"seconds_remaining"`
			ErrorCount       int64  `json:"error_count"`
		}
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch m.MessageType {
		case "summary":
			res.SnapshotID, res.FilesNew, res.FilesChanged, res.DataAdded = m.SnapshotID, m.FilesNew, m.FilesChanged, m.DataAdded
		case "status":
			if o.Progress != nil {
				o.Progress(BackupProgress{
					FilesDone: m.FilesDone, FilesTotal: m.TotalFiles,
					BytesDone: m.BytesDone, BytesTotal: m.TotalBytes,
					SecondsElapsed: m.SecondsElapsed, SecondsRemaining: m.SecondsRemaining,
					Errors: m.ErrorCount,
				})
			}
		}
	}
	ec := &errCollector{}
	var extraEnv []string
	if o.Progress != nil {
		extraEnv = []string{"RESTIC_PROGRESS_FPS=1"}
	}
	code, err := r.runEnv(ctx, "backup", repo, onLine, ec, extraEnv, args...)
	var re *Error
	if errors.As(err, &re) && code == ExitPartial {
		res.Partial, err = true, nil
	}
	ec.warningLines() // reads a last line without a newline
	ec.mu.Lock()
	res.Warnings, res.FirstWarning, res.Missing = ec.items, ec.firstItem, ec.missing
	ec.mu.Unlock()
	return res, err
}

// Retention is the forget policy; zero counts are left out.
type Retention struct {
	KeepDaily, KeepWeekly, KeepMonthly, KeepYearly int
}

// ForgetPrune runs "restic forget --prune --group-by ”" with the
// retention (contracts §19.9). One repository holds one set, so all its
// snapshots form one group whatever their host, paths or tags.
func (r *Restic) ForgetPrune(ctx context.Context, repo Repo, k Retention) error {
	args := []string{"forget", "--prune", "--group-by", ""}
	for _, f := range []struct {
		flag string
		n    int
	}{{"--keep-daily", k.KeepDaily}, {"--keep-weekly", k.KeepWeekly}, {"--keep-monthly", k.KeepMonthly}, {"--keep-yearly", k.KeepYearly}} {
		if f.n > 0 {
			args = append(args, f.flag, strconv.Itoa(f.n))
		}
	}
	_, err := r.run(ctx, "forget", repo, nil, args...)
	return err
}

// Check runs "restic check", with --read-data-subset=readSubset unless
// readSubset is "".
func (r *Restic) Check(ctx context.Context, repo Repo, readSubset string) error {
	args := []string{"check"}
	if readSubset != "" {
		args = append(args, "--read-data-subset="+readSubset)
	}
	_, err := r.run(ctx, "check", repo, nil, args...)
	return err
}

// Snapshot is one entry of "restic snapshots --json".
type Snapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Paths    []string  `json:"paths"`
	Tags     []string  `json:"tags"`
	Hostname string    `json:"hostname"`
}

// Snapshots lists the repository's snapshots, oldest first (restic's
// order).
func (r *Restic) Snapshots(ctx context.Context, repo Repo) ([]Snapshot, error) {
	snaps, _, err := r.SnapshotsWithWarnings(ctx, repo)
	return snaps, err
}

// SnapshotsWithWarnings is Snapshots that also returns restic's warnings.
// restic 0.18 skips a snapshot file it cannot load ("Ignoring
// \"<id>\": failed to load snapshot ...") and still exits 0 (measured): a
// damaged or altered copy on a friend then shows fewer snapshots, and
// only the warning says so.
func (r *Restic) SnapshotsWithWarnings(ctx context.Context, repo Repo) ([]Snapshot, []string, error) {
	var buf bytes.Buffer
	over := false
	onLine := func(line []byte) {
		if buf.Len()+len(line) > maxJSONBytes {
			over = true
			return
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	ec := &errCollector{}
	if _, err := r.runWith(ctx, "snapshots", repo, onLine, ec, "snapshots", "--json"); err != nil {
		return nil, nil, err
	}
	if over {
		return nil, nil, &Error{Op: "snapshots", Message: "the snapshot list is too large"}
	}
	var out []Snapshot
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &out); err != nil {
		return nil, nil, &Error{Op: "snapshots", Message: "unexpected output: " + err.Error()}
	}
	return out, ec.warningLines(), nil
}

// Restore restores snapshot (an id or "latest") into target, only the
// paths in includes if any.
func (r *Restic) Restore(ctx context.Context, repo Repo, snapshot, target string, includes []string) error {
	_, err := r.RestoreWithWarnings(ctx, repo, snapshot, target, includes)
	return err
}

// RestoreWithWarnings is Restore that also returns restic's warnings of a
// restore that succeeded (snapshot files it ignored, files it could not
// write).
func (r *Restic) RestoreWithWarnings(ctx context.Context, repo Repo, snapshot, target string, includes []string) ([]string, error) {
	args := []string{"restore", snapshot, "--target", target}
	for _, p := range includes {
		args = append(args, "--include", p)
	}
	ec := &errCollector{}
	code, err := r.runWith(ctx, "restore", repo, nil, ec, args...)
	if err != nil && !(code == 1 && ec.onlyToleratedErrors()) {
		return nil, err
	}
	w := ec.warningLines()
	if n := ec.linkCount(); n > 0 {
		w = append(w, fmt.Sprintf("%d link(s) were not restored: Windows lets only an administrator, or a computer in Developer Mode, create them. The files they pointed to are not affected (Documents' hidden \"My Music\", \"My Pictures\" and \"My Videos\" are such links).", n))
	}
	return w, nil
}

// timestampError is how restic (0.18 on Windows, measured) reports a
// directory whose modification time it could not set: after restoring the
// permissions of C:\Users, which let a normal user only read it, the
// restored C\Users cannot be written. The files are all restored.
const timestampError = ": failed to restore timestamp of "

// linkPrivilegeError is how restic (0.18.1 on Windows, measured) reports
// a symbolic link (or a junction, which it backs up as one) that a normal
// user may not create: "symlink TARGET LINK: A required privilege is not
// held by the client." Documents holds three such hidden junctions on
// every Windows computer.
const linkPrivilegeError = "A required privilege is not held by the client"

// onlyToleratedErrors reports whether restic reported per-item errors,
// each was a timestamp it could not set or a link it was not allowed to
// create, and its fatal line only counts them ("There were N errors"):
// the restore of the data succeeded, and the errors are kept as warnings.
func (c *errCollector) onlyToleratedErrors() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.items > 0 && c.items == c.timestampItems+c.linkItems && strings.HasPrefix(c.fatal, "There were ")
}

func (c *errCollector) linkCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.linkItems
}

// errCollector keeps the end of restic's standard error and the messages
// worth showing: the JSON exit_error message, or a "Fatal: " line.
type errCollector struct {
	mu      sync.Mutex
	partial []byte // an unfinished line
	tail    []string
	size    int
	fatal   string
	// items counts the JSON per-item errors ({"message_type":"error",...}),
	// firstItem is the first ("<item>: <message>").
	items     int
	firstItem string
	// timestampItems counts the items whose only error was their
	// timestamp (timestampError).
	timestampItems int
	// linkItems counts the links restic was not allowed to create
	// (linkPrivilegeError).
	linkItems int
	// missing are the sources a backup skipped as not existing.
	missing []string
	// warnings are the lines that say something was skipped although
	// restic succeeded ("Ignoring ...", per-item errors); at most
	// maxWarnings are kept.
	warnings []string
}

// maxWarnings bounds the warnings kept from one restic run.
const maxWarnings = 20

func (c *errCollector) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data := append(c.partial, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		c.line(string(data[:i]))
		data = data[i+1:]
	}
	if len(data) > maxErrBytes {
		data = data[len(data)-maxErrBytes:]
	}
	c.partial = append([]byte(nil), data...)
	return len(p), nil
}

// line records one line of standard error.
// cleanPaths shows the paths in a line of restic's as a person knows
// them: without Windows' long-path prefix ("symlink \\\\host\\share
// \\\\?\\C:\\Users\\..."; measured), and with Go-quoted paths ("failed to
// restore timestamp of \"C:\\\\t\\\\Users\""; measured) unquoted.
func cleanPaths(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, `\\?\UNC\`, `\\`), `\\?\`, "")
	return goQuoted.ReplaceAllStringFunc(s, func(q string) string {
		if u, err := strconv.Unquote(q); err == nil && !strings.ContainsAny(u, "\"\n\r") {
			return `"` + u + `"`
		}
		return q
	})
}

// goQuoted is a Go-quoted string with an escaped backslash in it.
var goQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*\\\\(?:[^"\\]|\\.)*"`)

func (c *errCollector) line(s string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return
	}
	if !strings.HasPrefix(s, "{") {
		s = cleanPaths(s)
	}
	if strings.HasPrefix(s, "{") {
		var m struct {
			MessageType string `json:"message_type"`
			Message     string `json:"message"`
			Error       struct {
				Message string `json:"message"`
			} `json:"error"`
			Item string `json:"item"`
		}
		if json.Unmarshal([]byte(s), &m) == nil {
			m.Message, m.Error.Message, m.Item = cleanPaths(m.Message), cleanPaths(m.Error.Message), cleanPaths(m.Item)
			switch m.MessageType {
			case "exit_error":
				c.fatal = strings.TrimPrefix(m.Message, "Fatal: ")
				return
			case "error":
				s = m.Error.Message
				if m.Item != "" && !strings.Contains(s, m.Item) {
					s = m.Item + ": " + s
				}
				c.items++
				if c.firstItem == "" {
					c.firstItem = truncate(s, 500)
				}
				c.warn(s)
			}
		}
	} else if p, ok := strings.CutSuffix(s, " does not exist, skipping"); ok {
		// A backup's missing source: plain text, also with --json (restic
		// 0.18, measured).
		if len(c.missing) < maxWarnings {
			c.missing = append(c.missing, p)
		}
		c.warn(s)
	} else if item, ok := strings.CutPrefix(s, "ignoring error for "); ok {
		// A per-item error of restore without --json (restic 0.18,
		// measured on Windows): "ignoring error for ITEM: MESSAGE".
		c.items++
		if c.firstItem == "" {
			c.firstItem = truncate(item, 500)
		}
		switch {
		case strings.Contains(item, timestampError):
			c.timestampItems++
		case strings.Contains(item, ": symlink ") && strings.Contains(item, linkPrivilegeError):
			c.linkItems++
		}
		c.warn(s)
	} else if strings.HasPrefix(s, "Ignoring ") || strings.HasPrefix(s, "error: ") {
		// A file restic could not load and skipped (snapshots), or a
		// per-item error of a command without --json (restore).
		c.warn(s)
	}
	if f, ok := strings.CutPrefix(s, "Fatal: "); ok && c.fatal == "" {
		c.fatal = f
	}
	c.tail = append(c.tail, s)
	c.size += len(s)
	for c.size > maxErrBytes && len(c.tail) > 1 {
		c.size -= len(c.tail[0])
		c.tail = c.tail[1:]
	}
}

// warn records a warning line (bounded).
func (c *errCollector) warn(s string) {
	if len(c.warnings) < maxWarnings {
		c.warnings = append(c.warnings, truncate(s, 500))
	}
}

// warningLines returns the warnings, after the last unfinished line.
func (c *errCollector) warningLines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.partial) > 0 {
		c.line(string(c.partial))
		c.partial = nil
	}
	return append([]string(nil), c.warnings...)
}

// message is the error message to show: the fatal message, else the last
// line of standard error.
func (c *errCollector) message() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.partial) > 0 {
		c.line(string(c.partial))
		c.partial = nil
	}
	if c.fatal != "" {
		if strings.HasPrefix(c.fatal, "There were ") && c.firstItem != "" {
			// "There were 2 errors" names none of them: add the first.
			return truncate(c.fatal+"; the first: "+c.firstItem, 500)
		}
		return truncate(c.fatal, 500)
	}
	if len(c.tail) > 0 {
		return truncate(c.tail[len(c.tail)-1], 500)
	}
	return ""
}

// limitedBuffer is a bytes.Buffer that keeps at most limit bytes.
type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

// truncate shortens s to at most n bytes (on a rune boundary), adding
// "..." when it cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// EscapePattern escapes the characters that restic's exclude patterns
// treat specially (filepath.Match syntax), so that a literal path (the
// data directory) is excluded as itself.
func EscapePattern(p string) string {
	var b strings.Builder
	for _, r := range p {
		switch r {
		case '*', '?', '[', ']', '\\':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// UnlockAll runs "restic unlock --remove-all": every lock, also those of
// running processes. The box uses it on a device set before an exclusive
// operation, with no session active (contracts §24.7.3).
func (r *Restic) UnlockAll(ctx context.Context, repo Repo) error {
	_, err := r.run(ctx, "unlock", repo, nil, "unlock", "--remove-all")
	return err
}

// Forget runs "restic forget ID..." (no policy, no prune): the box's
// planned retention of a device set (contracts §24.10 step 6), at most
// 100 ids per call.
func (r *Restic) Forget(ctx context.Context, repo Repo, ids []string) error {
	for len(ids) > 0 {
		n := min(len(ids), 100)
		args := append([]string{"forget"}, ids[:n]...)
		if _, err := r.run(ctx, "forget", repo, nil, args...); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}

// Prune runs "restic prune" with the default options.
func (r *Restic) Prune(ctx context.Context, repo Repo) error {
	_, err := r.run(ctx, "prune", repo, nil, "prune")
	return err
}

// LsEntry is one entry of "restic ls --json".
type LsEntry struct {
	Name  string    `json:"name"`
	Type  string    `json:"type"`
	Path  string    `json:"path"`
	Size  uint64    `json:"size"`
	MTime time.Time `json:"mtime"`
}

// Ls lists the direct entries of dir in snapshot (contracts §24.9.6):
// "restic ls --json <snapshot> <dir>". restic 0.18 lists dir itself and
// its direct children for a directory argument; entries deeper than one
// level, if any, are dropped here too. At most max entries are returned;
// truncated says there were more.
func (r *Restic) Ls(ctx context.Context, repo Repo, snapshot, dir string, max int) (entries []LsEntry, truncated bool, err error) {
	dir = path.Clean("/" + filepath.ToSlash(dir))
	onLine := func(line []byte) {
		var e struct {
			LsEntry
			StructType string `json:"struct_type"`
		}
		if json.Unmarshal(line, &e) != nil || e.StructType != "node" {
			return
		}
		if path.Dir(e.Path) != dir || e.Path == dir {
			return
		}
		if len(entries) >= max {
			truncated = true
			return
		}
		entries = append(entries, e.LsEntry)
	}
	_, err = r.run(ctx, "ls", repo, onLine, "ls", "--json", snapshot, dir)
	return entries, truncated, err
}
