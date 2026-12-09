package tray

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
)

// The launcher: bwf-tray --start-bwfd starts the laptop's bwfd when none
// answers (contracts §27.4.5). Used by the Windows MSI and the macOS app,
// which have no service manager entry for bwfd; the Linux packages use a
// systemd user unit instead.
//
// "Quit tray" leaves the bwfd it started running: the child is detached
// (its own session on Unix, no console on Windows), so it outlives the
// tray. "Stop bwf" stops it (stop.go; owner decision after M8, which
// replaced "the tray never stops bwfd") and holds the launcher until
// "Start bwf".

// LauncherArgs are the arguments bwfd gets, and the only ones: the data
// directory, socket, ports and restic come from the defaults, the state
// and the bundled-restic rule.
var LauncherArgs = []string{"--mode", "client"}

// launcherBackoff is the wait after the 1st, 2nd, … start before the next
// one; the last value repeats. It starts over once bwfd has answered for
// launcherReset.
var launcherBackoff = []time.Duration{10 * time.Second, 60 * time.Second, 5 * time.Minute}

const (
	launcherReset = 10 * time.Minute
	// logRotateSize: a log this large or larger is renamed to .1 before
	// a start.
	logRotateSize = 10 << 20
)

// Process is a started bwfd. Wait blocks until it exits and returns its
// exit status (-1 when it did not exit normally, for example killed by a
// signal). Kill ends it at once (SIGKILL, TerminateProcess on Windows);
// it may be called from any goroutine.
type Process interface {
	Wait() int
	Kill() error
}

// StartFunc starts program with args, standard input the null device and
// standard output and error appended to log; the real one is StartDetached.
type StartFunc func(program string, args []string, log *os.File) (Process, error)

// Launcher decides when to start bwfd and starts it. Its methods are
// called from the tray's loop goroutine only; Exits is read there too.
type Launcher struct {
	program string // bwfd next to the tray; "" when it is not there
	logPath string
	start   StartFunc
	log     *slog.Logger

	exits chan int // a started child's exit status

	running    bool      // a child we started has not exited
	proc       Process   // that child, while running
	starts     int       // starts since the last reset
	waitFrom   time.Time // the back-off counts from here: the last exit or failed start
	upSince    time.Time // bwfd has answered since then; zero: it does not answer
	missingLog bool      // the missing program was logged
	held       bool      // "Stop bwf" was chosen: start nothing until Release
	// What the last start failure was (contracts §28.1.2).
	offset  int64  // the log's size before the child started
	failure string // bwfd's last fatal line, cleaned; "" none
	fatal   bool   // exit status 3: start nothing until Release
}

// maxFailure is the longest failure text kept, in bytes.
const maxFailure = 400

// LaunchState is what the launcher knows of why bwfd is not running.
type LaunchState struct {
	Failure string // the last start failure, cleaned ("" none or after bwfd answered)
	Fatal   bool   // exit status 3: not started again until Start bwf
	Missing bool   // bwfd is not installed next to bwf-tray
	LogPath string
}

// State is the launcher's state for the menu.
func (l *Launcher) State() LaunchState {
	return LaunchState{Failure: l.failure, Fatal: l.fatal, Missing: l.program == "", LogPath: l.logPath}
}

// LauncherConfig is what NewLauncher needs.
type LauncherConfig struct {
	// Executable is the tray's own program file, links resolved; bwfd is
	// looked for in its directory.
	Executable string
	// DataDir is the default data directory; the log is DataDir/bwfd.log.
	DataDir string
	Start   StartFunc    // nil: StartDetached
	Logger  *slog.Logger // nil: discard
	GOOS    string       // "" : runtime.GOOS
}

// NewLauncher makes a Launcher. A missing bwfd is not an error here: the
// tray keeps running as a client and says so when it would start one.
func NewLauncher(cfg LauncherConfig) *Launcher {
	l := &Launcher{
		logPath: filepath.Join(cfg.DataDir, "bwfd.log"),
		start:   cfg.Start,
		log:     cfg.Logger,
		exits:   make(chan int, 1),
	}
	if l.start == nil {
		l.start = StartDetached
	}
	if l.log == nil {
		l.log = slog.New(slog.DiscardHandler)
	}
	goos := cfg.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	l.program = BwfdNextTo(cfg.Executable, goos)
	return l
}

// BwfdNextTo is bwfd (bwfd.exe on Windows) in the directory of exe, or ""
// when there is no regular file there.
func BwfdNextTo(exe, goos string) string {
	if exe == "" {
		return ""
	}
	name := "bwfd"
	if goos == "windows" {
		name = "bwfd.exe"
	}
	p := filepath.Join(filepath.Dir(exe), name)
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return p
}

// LogPath is the file bwfd's output goes to.
func (l *Launcher) LogPath() string { return l.logPath }

// Exits delivers a started child's exit status; the loop passes it to
// Exited.
func (l *Launcher) Exits() <-chan int { return l.exits }

// Answered: a status poll succeeded at now. Never starts anything; after
// launcherReset of answers in a row the back-off starts over.
func (l *Launcher) Answered(now time.Time) {
	if l.upSince.IsZero() {
		l.upSince = now
	}
	l.failure, l.fatal = "", false
	if now.Sub(l.upSince) >= launcherReset {
		l.starts = 0
	}
}

// Unreachable: a status poll failed at now because nothing listens on
// the socket (a transport error, not an HTTP error answer). It starts
// bwfd when it is due and returns the notice to show, "" for none.
func (l *Launcher) Unreachable(now time.Time) string {
	l.upSince = time.Time{}
	if l.held || l.fatal {
		return "" // stopped with "Stop bwf", or the data directory is the other role's
	}
	if l.running {
		return "" // ours is still starting up (or stuck): no second one
	}
	if l.starts > 0 && now.Sub(l.waitFrom) < launcherBackoff[min(l.starts, len(launcherBackoff))-1] {
		return ""
	}
	l.starts++
	l.waitFrom = now
	if l.program == "" {
		if !l.missingLog {
			l.missingLog = true
			l.log.Error("tray: cannot start bwfd: it is not installed next to bwf-tray")
		}
		return "Cannot start bwfd: it is not installed next to bwf-tray"
	}
	f, err := openLauncherLog(l.logPath)
	if err != nil {
		l.log.Error("tray: cannot start bwfd: its log file", "path", l.logPath, "err", err)
		return "Cannot start bwfd: " + err.Error()
	}
	l.offset = 0
	if fi, err := f.Stat(); err == nil {
		l.offset = fi.Size()
	}
	p, err := l.start(l.program, LauncherArgs, f)
	f.Close() // the child has its own copy
	if err != nil {
		l.log.Error("tray: cannot start bwfd", "program", l.program, "err", err)
		return "Cannot start bwfd: " + err.Error()
	}
	l.running, l.proc = true, p
	l.log.Info("tray: starting bwfd", "program", l.program, "log", l.logPath)
	go func() { l.exits <- p.Wait() }()
	return "Starting bwfd."
}

// Exited: the child exited with status at now; returns the notice ("" when
// it was stopped with "Stop bwf", which has its own).
func (l *Launcher) Exited(now time.Time, status int) string {
	l.running, l.proc = false, nil
	l.waitFrom = now
	msg := fmt.Sprintf("bwfd exited with status %d; see %s", status, l.logPath)
	l.log.Info("tray: " + msg)
	// Why: bwfd's own last line, when it wrote one after we started it.
	l.failure = ""
	if first, _, err := bwfdlog.LastFatal(l.logPath, l.offset); err == nil && first != "" {
		l.failure = cleanBytes(first, maxFailure)
	}
	if status == bwfdlog.ExitRoleMismatch {
		l.fatal = true
		l.log.Info("tray: bwfd's data directory belongs to the other role; not starting it again until Start bwf")
	}
	if l.held {
		return ""
	}
	return fmt.Sprintf("bwfd stopped (status %d); see %s", status, l.logPath)
}

// Running reports whether a bwfd the launcher started has not exited.
func (l *Launcher) Running() bool { return l.running }

// Ender returns a func that ends the bwfd the launcher started, for "Stop
// bwf" when it does not answer; nil when no child of the launcher runs.
// The func may be called from any goroutine; the exit reaches Exits as
// usual.
func (l *Launcher) Ender() func() error {
	if !l.running || l.proc == nil {
		return nil
	}
	return l.proc.Kill
}

// Hold: "Stop bwf" was chosen; bwfd is not started again until Release.
func (l *Launcher) Hold() { l.held = true }

// Release: "Start bwf" was chosen; the next poll that finds no bwfd
// starts it at once (the back-off starts over).
func (l *Launcher) Release() {
	l.held = false
	l.fatal = false
	l.starts = 0
}

// openLauncherLog opens the log for appending: the directory is made
// 0700 if missing, the file 0600; a file of logRotateSize or more is
// first renamed to PATH.1 (replacing it).
func openLauncherLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() >= logRotateSize {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}

// StartDetached is the real StartFunc: the child gets the tray's
// environment, the null device as standard input, log as standard output
// and error, and runs detached (detachAttr, per system).
func StartDetached(program string, args []string, log *os.File) (Process, error) {
	cmd := exec.Command(program, args...)
	cmd.Stdin = nil // the null device
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return execProcess{cmd}, nil
}

type execProcess struct{ cmd *exec.Cmd }

func (p execProcess) Wait() int {
	p.cmd.Wait()
	return p.cmd.ProcessState.ExitCode()
}

func (p execProcess) Kill() error { return p.cmd.Process.Kill() }
