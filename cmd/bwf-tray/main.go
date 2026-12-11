// Command bwf-tray is Backup With Friends' manager in the system tray
// (contracts §26): an icon that shows whether backups work, a menu with
// "Back up now", "Pause backups", "Open bwf" (signed in with a one-time
// link) and "Start at login". It talks to the local bwfd over the local
// API socket and to nothing else; quitting it does not stop bwfd.
package main

//go:generate go run gen_winres.go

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
	"strconv"
	"syscall"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray"
	"github.com/backupwithfriends/bwf/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], system{
		getenv:     os.Getenv,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		cacheDir:   os.UserCacheDir,
		configDir:  os.UserConfigDir,
		executable: executable,
		newBackend: newBackend,
		userUnit:   userUnit,
		systemSvc:  systemService,
		notifier:   newNotifier,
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
	getenv   func(string) string
	stdout   io.Writer
	stderr   io.Writer
	cacheDir func() (string, error)
	// configDir holds the tray's settings file (contracts §28.6.4); nil:
	// none, the settings live in memory.
	configDir  func() (string, error)
	executable func() (string, error)
	newBackend func(*slog.Logger) (tray.Backend, error)
	startBwfd  tray.StartFunc // nil: tray.StartDetached
	// userUnit is the service manager entry that runs this user's bwfd
	// (Linux: the systemd user unit), for "Stop bwf"; nil, or nil
	// returned: none.
	userUnit func() tray.Unit
	// systemSvc, for socket, tells whether it is the socket of a
	// system install's service (Windows, contracts §35.9) and then the
	// service's unit for "Stop bwf" (nil: none) and whether this account
	// sees the status only (not an administrator); nil: never.
	systemSvc func(socket string) (unit tray.Unit, statusOnly, ok bool)
	// notifier makes the desktop notifier (contracts §28.6.2); nil, or
	// nil returned: no notifications.
	notifier func(*slog.Logger) tray.Notifier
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
       bwf-tray --notifications on|off [--data DIR] [--socket PATH]
       bwf-tray --notify-after-days N [--data DIR] [--socket PATH]

bwf-tray shows bwfd's backup status in the system tray. Quitting it does
not stop bwfd; "Stop bwf" in its menu does, where the tray starts bwfd
(--start-bwfd) or a systemd user unit runs it.

  --data DIR        bwfd's data directory (default BWF_DATA, else the
                    system's); the socket is DIR/bwfd.sock
  --socket PATH     bwfd's local API socket (default BWF_SOCKET)
  --log-file PATH   append the log to this file (default standard error)
  --start-bwfd      start this user's bwfd (the bwfd next to bwf-tray, with
                    --mode client) when none answers; its output goes to
                    bwfd.log in the default data directory (default
                    BWF_TRAY_START_BWFD=1). Needs the default socket.
  --stop-bwfd       stop this user's bwfd (a client's; a server refuses) and
                    exit, without a tray: asks it to stop and ends it if
                    it has not after 30 seconds. Exit status 0 when it is
                    stopped or was not running. The Windows installer runs
                    this.
  --open-setup      once bwfd answers, open bwf in the browser if its
                    first-run setup is not finished (the Windows
                    installers run this after an interactive install)
  --notifications on|off
                    turn the tray's notifications on or off and exit,
                    without a tray (a running tray picks it up)
  --notify-after-days N
                    notify when nothing was backed up for N days (1 to
                    365, default 3) and exit, without a tray
  --version         print the version and exit
`

// options are the parsed flags.
type options struct {
	data, socket, logFile string
	version               bool
	stopBwfd              bool
	startBwfd             bool
	startBwfdSet          bool   // --start-bwfd was given (it wins over the variable)
	openSetup             bool   // --open-setup
	notifications         string // --notifications: "on", "off", or "" when not given
	notifyAfterDays       int    // --notify-after-days; 0 when not given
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
	fs.BoolVar(&o.openSetup, "open-setup", false, "")
	fs.StringVar(&o.notifications, "notifications", "", "")
	fs.IntVar(&o.notifyAfterDays, "notify-after-days", 0, "")
	err := fs.Parse(args)
	var notifySet, daysSet bool
	fs.Visit(func(f *flag.Flag) {
		o.startBwfdSet = o.startBwfdSet || f.Name == "start-bwfd"
		notifySet = notifySet || f.Name == "notifications"
		daysSet = daysSet || f.Name == "notify-after-days"
	})
	switch {
	case err != nil:
	case fs.NArg() > 0:
		err = fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case notifySet && o.notifications != "on" && o.notifications != "off":
		err = fmt.Errorf("--notifications %q: give on or off", o.notifications)
	case daysSet && (o.notifyAfterDays < tray.MinNotifyAfterDays || o.notifyAfterDays > tray.MaxNotifyAfterDays):
		err = fmt.Errorf("--notify-after-days %d: give a number of days from %d to %d",
			o.notifyAfterDays, tray.MinNotifyAfterDays, tray.MaxNotifyAfterDays)
	case (notifySet || daysSet) && (o.stopBwfd || (o.startBwfdSet && o.startBwfd)):
		err = errors.New("--notifications and --notify-after-days cannot be combined with --start-bwfd or --stop-bwfd")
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
	if o.notifications != "" || o.notifyAfterDays != 0 {
		return settingsOnly(o, sys)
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
	// The system install's service (contracts §35.9): "Stop bwf" through
	// the service manager for an administrator; the status only for
	// another account. The installer's entry starts the tray at login
	// for every account.
	auto := autostart(sys, socket, o.logFile, start, logger)
	statusOnly := false
	if !start && sys.systemSvc != nil {
		if u, so, ok := sys.systemSvc(socket); ok {
			unit, statusOnly, auto = u, so, installerAutostart{}
			logger.Info("bwf-tray: the system install's bwfd service", "stop_by_service", u != nil, "status_only", so)
		}
	}
	var notifier tray.Notifier
	if sys.notifier != nil {
		notifier = sys.notifier(logger)
	}
	app := tray.NewApp(tray.Config{
		API:          localapi.NewClient(socket),
		Backend:      be,
		Autostart:    auto,
		Logger:       logger,
		Launcher:     launcher,
		Unit:         unit,
		Notifier:     notifier,
		SettingsPath: settingsPath(sys, socket, logger),
		StatusOnly:   statusOnly,
		OpenSetup:    o.openSetup,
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
// or removes bwf (packaging/windows/bwf-user.wxs). Exit status: 0 stopped or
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

// settingsPath is the tray's settings file for socket; "" (the settings
// in memory only) without a configuration directory.
func settingsPath(sys system, socket string, logger *slog.Logger) string {
	if sys.configDir == nil {
		return ""
	}
	dir, err := sys.configDir()
	if err != nil {
		logger.Warn("bwf-tray: no configuration directory; notification settings are not kept", "err", err)
		return ""
	}
	return tray.SettingsPath(dir, socket)
}

// settingsOnly is bwf-tray --notifications and --notify-after-days: it
// changes the tray's settings file (contracts §28.6.4) and exits,
// without a tray or the lock. The socket, which names the file, is
// resolved as the tray resolves it. Exit status 0 when written, 1 when
// the file cannot be written (one of a newer bwf-tray is left as it is).
func settingsOnly(o options, sys system) int {
	start, err := startBwfd(o, sys.getenv)
	var socket string
	switch {
	case err != nil:
	case start: // BWF_TRAY_START_BWFD=1: the tray uses the default socket
		_, socket, err = startSocket(o, sys.getenv)
	default:
		socket, err = localapi.ResolveSocket(o.socket, o.data, sys.getenv)
		if err == nil {
			socket, err = filepath.Abs(socket)
		}
	}
	if err != nil {
		fmt.Fprintln(sys.stderr, "bwf-tray:", err)
		return 1
	}
	if sys.configDir == nil {
		fmt.Fprintln(sys.stderr, "bwf-tray: no configuration directory for the settings")
		return 1
	}
	dir, err := sys.configDir()
	if err != nil {
		fmt.Fprintln(sys.stderr, "bwf-tray: no configuration directory for the settings:", err)
		return 1
	}
	var said []string
	err = tray.UpdateSettings(tray.SettingsPath(dir, socket), func(n *tray.NotifySettings) {
		if o.notifications != "" {
			n.On = o.notifications == "on"
			said = append(said, "Notifications "+o.notifications+".")
		}
		if o.notifyAfterDays != 0 {
			n.AfterDays = o.notifyAfterDays
			said = append(said, "bwf-tray notifies when nothing was backed up for "+plural(o.notifyAfterDays, "day")+".")
		}
	})
	if err != nil {
		fmt.Fprintln(sys.stderr, "bwf-tray: could not change the settings:", err)
		return 1
	}
	for _, s := range said {
		fmt.Fprintln(sys.stdout, s)
	}
	return 0
}

// plural is "1 day" or "3 days".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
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
