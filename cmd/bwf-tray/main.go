// Command bwf-tray is Backup With Friends' manager in the system tray
// (contracts §26): an icon that shows whether backups work, a menu with
// "Back up now", "Pause backups", "Open bwf" (signed in with a one-time
// link) and "Start at login". It talks to the local bwfd over the local
// API socket and to nothing else; quitting it does not stop bwfd.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/tray"
	"github.com/bwf/bwf/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], system{
		getenv:     os.Getenv,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		cacheDir:   os.UserCacheDir,
		executable: executable,
		newBackend: newBackend,
		userUnit:   userUnit,
		signals:    true,
	}))
}

// userUnit is the packages' systemd user unit for bwfd, when the user
// manager has it (Linux only); nil otherwise.
func userUnit() tray.Unit {
	if runtime.GOOS != "linux" {
		return nil
	}
	u := tray.NewSystemdUserUnit(tray.UserUnitName)
	if !u.Loaded(context.Background()) {
		return nil
	}
	return u
}

// system is what run needs from the outside, so that tests replace it
// (no real tray, cache directory or start-at-login entry in tests).
type system struct {
	getenv     func(string) string
	stdout     io.Writer
	stderr     io.Writer
	cacheDir   func() (string, error)
	executable func() (string, error)
	newBackend func(*slog.Logger) (tray.Backend, error)
	startBwfd  tray.StartFunc // nil: tray.StartDetached
	// userUnit is the service manager entry that runs this user's bwfd
	// (Linux: the systemd user unit), for "Stop bwf"; nil, or nil
	// returned: none.
	userUnit func() tray.Unit
	signals  bool // SIGINT and SIGTERM end the tray
}

// executable is the absolute path of the running program, links
// resolved, for the start-at-login entry.
func executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

const usage = `usage: bwf-tray [--data DIR] [--socket PATH] [--log-file PATH] [--start-bwfd] [--version]
       bwf-tray --stop-bwfd [--data DIR] [--socket PATH] [--log-file PATH]

bwf-tray shows bwfd's backup status in the system tray. Quitting it does
not stop bwfd; "Stop bwf" in its menu does, where the tray starts bwfd
(--start-bwfd) or a systemd user unit runs it.

  --data DIR        bwfd's data directory (default BWF_DATA, else the
                    system's); the socket is DIR/bwfd.sock
  --socket PATH     bwfd's local API socket (default BWF_SOCKET)
  --log-file PATH   append the log to this file (default standard error)
  --start-bwfd      start this user's bwfd (the bwfd next to bwf-tray, with
                    --mode device) when none answers; its output goes to
                    bwfd.log in the default data directory (default
                    BWF_TRAY_START_BWFD=1). Needs the default socket.
  --stop-bwfd       stop this user's bwfd (a laptop's; a box refuses) and
                    exit, without a tray: asks it to stop and ends it if
                    it has not after 30 seconds. Exit status 0 when it is
                    stopped or was not running. The Windows installer runs
                    this.
  --version         print the version and exit
`

// options are the parsed flags.
type options struct {
	data, socket, logFile string
	version               bool
	stopBwfd              bool
	startBwfd             bool
	startBwfdSet          bool // --start-bwfd was given (it wins over the variable)
}

// parseFlags reads the flags; no argument is accepted.
func parseFlags(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("bwf-tray", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.data, "data", "", "")
	fs.StringVar(&o.socket, "socket", "", "")
	fs.StringVar(&o.logFile, "log-file", "", "")
	fs.BoolVar(&o.version, "version", false, "")
	fs.BoolVar(&o.startBwfd, "start-bwfd", false, "")
	fs.BoolVar(&o.stopBwfd, "stop-bwfd", false, "")
	err := fs.Parse(args)
	fs.Visit(func(f *flag.Flag) { o.startBwfdSet = o.startBwfdSet || f.Name == "start-bwfd" })
	if err == nil && fs.NArg() > 0 {
		err = fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, "bwf-tray:", err)
		}
		fmt.Fprint(stderr, usage)
		return o, err
	}
	return o, nil
}

// run is the program; it returns the exit status.
func run(args []string, sys system) int {
	o, err := parseFlags(args, sys.stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if o.version {
		fmt.Fprintln(sys.stdout, "bwf-tray "+version.Version+version.CommitSuffix())
		return 0
	}

	// The log: standard error, or the file (a Windows GUI program has no
	// standard error).
	logw := sys.stderr
	if o.logFile != "" {
		f, err := os.OpenFile(o.logFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintln(sys.stderr, "bwf-tray:", err)
			return 1
		}
		defer f.Close()
		logw = f
	}
	logger := slog.New(slog.NewTextHandler(logw, nil))
	// The library's own log.Printf lines (D-Bus or Win32 errors) go to
	// the tray's log.
	log.SetFlags(0)
	log.SetOutput(libraryLog{logger})

	if o.stopBwfd {
		return stopOnly(o, sys, logger)
	}

	start, err := startBwfd(o, sys.getenv)
	if err != nil {
		fmt.Fprintln(sys.stderr, "bwf-tray:", err)
		return 2
	}
	var socket string
	var dataDir string // the default data directory, with --start-bwfd
	if start {
		// The per-user bwfd's socket, with no system-socket fallback
		// (contracts §27.4.5).
		dataDir, socket, err = startSocket(o, sys.getenv)
		if errors.Is(err, errNotDefault) {
			fmt.Fprintln(sys.stderr, "bwf-tray:", err)
			return 2
		}
	} else {
		socket, err = localapi.ResolveSocket(o.socket, o.data, sys.getenv)
		if err == nil {
			socket, err = filepath.Abs(socket)
		}
	}
	if err != nil {
		logger.Error("bwf-tray: cannot find bwfd's socket", "err", err)
		return 1
	}
	logger.Info("bwf-tray starting", "version", version.Software(), "socket", socket)

	// The backend first: a tray that cannot show (no desktop session)
	// exits 1 without holding the lock, so that a later start in the
	// desktop session is not turned away as "already running".
	be, err := sys.newBackend(logger)
	if err != nil {
		logger.Error("bwf-tray: cannot show a tray", "err", err)
		if logw != sys.stderr {
			fmt.Fprintln(sys.stderr, "bwf-tray:", err)
		}
		return 1
	}

	// One tray per bwfd.
	cache, err := sys.cacheDir()
	if err != nil {
		logger.Error("bwf-tray: no cache directory for the lock", "err", err)
		return 1
	}
	release, err := tray.Lock(tray.LockPath(cache, socket))
	if errors.Is(err, tray.ErrAlreadyRunning) {
		logger.Info(err.Error())
		return 0
	}
	if err != nil {
		logger.Error("bwf-tray: cannot take the lock", "err", err)
		return 1
	}
	defer release()

	var launcher *tray.Launcher
	if start {
		exe, err := sys.executable()
		if err != nil {
			logger.Warn("bwf-tray: cannot find its own program file", "err", err)
			exe = ""
		}
		launcher = tray.NewLauncher(tray.LauncherConfig{Executable: exe, DataDir: dataDir, Start: sys.startBwfd, Logger: logger})
	}
	// Without --start-bwfd, "Stop bwf" works through the user unit that
	// runs this user's bwfd (Linux packages), and only for the per-user
	// default socket: never for a box's system service.
	var unit tray.Unit
	if !start && sys.userUnit != nil {
		if def, err := localapi.DefaultDataDir(); err == nil && socket == localapi.DefaultSocketPath(def) {
			unit = sys.userUnit()
		}
	}
	if unit != nil {
		logger.Info("bwf-tray: Stop bwf uses the systemd user unit", "unit", tray.UserUnitName)
	}
	app := tray.NewApp(tray.Config{
		API:       localapi.NewClient(socket),
		Backend:   be,
		Autostart: autostart(sys, socket, o.logFile, start, logger),
		Logger:    logger,
		Launcher:  launcher,
		Unit:      unit,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if sys.signals {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	done := make(chan struct{})
	be.Run(func() {
		go func() {
			defer close(done)
			app.Loop(ctx)
		}()
	})
	cancel()
	<-done
	logger.Info("bwf-tray stopped")
	return 0
}

// autostart is the "Start at login" entry for this program. A login
// session has none of the shell's BWF_* variables or flags, so the
// entry names what this tray resolved (contracts §26.10).
func autostart(sys system, socket, logFile string, start bool, logger *slog.Logger) tray.Autostart {
	exe, err := sys.executable()
	if err != nil {
		logger.Warn("bwf-tray: cannot find its own program file", "err", err)
		exe = ""
	}
	return tray.NewAutostart(exe, autostartArgs(socket, logFile, start))
}

// autostartArgs are the entry's arguments: --socket with the absolute
// socket this tray uses, unless it is the default one (whether it came
// from --socket, BWF_SOCKET, --data or BWF_DATA), --log-file made
// absolute when given, and --start-bwfd when on (contracts §27.4.5).
func autostartArgs(socket, logFile string, start bool) []string {
	var args []string
	if start {
		args = append(args, "--start-bwfd")
	}
	if def, err := localapi.DefaultDataDir(); err != nil || socket != localapi.DefaultSocketPath(def) {
		args = append(args, "--socket", socket)
	}
	if logFile != "" {
		v, err := filepath.Abs(logFile)
		if err != nil {
			v = logFile
		}
		args = append(args, "--log-file", v)
	}
	return args
}

// errNotDefault refuses --start-bwfd with another socket.
var errNotDefault = errors.New("--start-bwfd starts the per-user bwfd and needs the default socket: " +
	"do not combine it with --socket, --data, BWF_SOCKET or BWF_DATA")

// startBwfd is whether the launcher is on: --start-bwfd when given, else
// BWF_TRAY_START_BWFD ("1" on; "0" or empty off; anything else an error).
func startBwfd(o options, getenv func(string) string) (bool, error) {
	if o.startBwfdSet {
		return o.startBwfd, nil
	}
	switch v := getenv("BWF_TRAY_START_BWFD"); v {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("BWF_TRAY_START_BWFD=%q: give 1 or 0", v)
	}
}

// startSocket is the per-user default data directory and its socket, for
// --start-bwfd: given flags or variables must resolve to that same
// socket (errNotDefault otherwise); none given, it is the default socket
// even when only the system socket exists (§27.4.2 step 4 without the
// fallback).
func startSocket(o options, getenv func(string) string) (dataDir, socket string, err error) {
	def, err := localapi.DefaultDataDir()
	if err != nil {
		return "", "", err
	}
	want := localapi.DefaultSocketPath(def)
	if o.socket == "" && o.data == "" && getenv("BWF_SOCKET") == "" && getenv("BWF_DATA") == "" {
		return def, want, nil
	}
	got, err := localapi.ResolveSocket(o.socket, o.data, getenv)
	if err == nil {
		got, err = filepath.Abs(got)
	}
	if err != nil {
		return "", "", err
	}
	if got != want {
		return "", "", errNotDefault
	}
	return def, want, nil
}

// stopOnly is bwf-tray --stop-bwfd: it stops this user's bwfd (the socket
// that --socket, --data and their variables resolve to, as without the
// flag) and exits, without a tray or the single-instance lock. The Windows installer runs it before it upgrades
// or removes bwf (packaging/windows/bwf.wxs). Exit status: 0 stopped or
// not running, 1 not stopped, 2 a usage error.
func stopOnly(o options, sys system, logger *slog.Logger) int {
	if o.startBwfdSet && o.startBwfd {
		fmt.Fprintln(sys.stderr, "bwf-tray: --stop-bwfd and --start-bwfd cannot be combined")
		return 2
	}
	// Any socket: a box refuses to be stopped this way (409 wrong_role),
	// so only a device stops. The installer names the data directory
	// with --data, because its custom actions may not see the user's
	// environment.
	socket, err := localapi.ResolveSocket(o.socket, o.data, sys.getenv)
	if err == nil {
		socket, err = filepath.Abs(socket)
	}
	if err != nil {
		logger.Error("bwf-tray: cannot find bwfd's socket", "err", err)
		return 1
	}
	res, err := tray.StopBwfd(context.Background(), localapi.NewClient(socket), tray.StopGrace, logger)
	switch {
	case err != nil:
		logger.Error("bwf-tray: could not stop bwfd", "socket", socket, "err", err)
		if o.logFile != "" { // the log went to the file
			fmt.Fprintln(sys.stderr, "bwf-tray: could not stop bwfd:", err)
		}
		return 1
	case res == tray.StopNotRunning:
		logger.Info("bwf-tray: bwfd is not running", "socket", socket)
	case res == tray.StopKilled:
		logger.Warn("bwf-tray: bwfd did not stop in time and was ended", "socket", socket)
	default:
		logger.Info("bwf-tray: bwfd stopped", "socket", socket)
	}
	return 0
}

// libraryLog writes the tray library's log lines to the tray's log.
type libraryLog struct{ l *slog.Logger }

func (w libraryLog) Write(p []byte) (int, error) {
	w.l.Warn("tray library", "msg", string(trimNewline(p)))
	return len(p), nil
}

func trimNewline(p []byte) []byte {
	for len(p) > 0 && (p[len(p)-1] == '\n' || p[len(p)-1] == '\r') {
		p = p[:len(p)-1]
	}
	return p
}
