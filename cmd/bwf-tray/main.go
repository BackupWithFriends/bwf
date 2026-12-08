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
		signals:    true,
	}))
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
	signals    bool // SIGINT and SIGTERM end the tray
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

const usage = `usage: bwf-tray [--data DIR] [--socket PATH] [--log-file PATH] [--version]

bwf-tray shows bwfd's backup status in the system tray. Quitting it does
not stop bwfd.

  --data DIR        bwfd's data directory (default BWF_DATA, else the
                    system's); the socket is DIR/bwfd.sock
  --socket PATH     bwfd's local API socket (default BWF_SOCKET)
  --log-file PATH   append the log to this file (default standard error)
  --version         print the version and exit
`

// options are the parsed flags.
type options struct {
	data, socket, logFile string
	version               bool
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
	err := fs.Parse(args)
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
		fmt.Fprintln(sys.stdout, "bwf-tray", version.Version)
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

	socket, err := localapi.ResolveSocket(o.socket, o.data, sys.getenv)
	if err == nil {
		socket, err = filepath.Abs(socket)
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

	app := tray.NewApp(tray.Config{
		API:       localapi.NewClient(socket),
		Backend:   be,
		Autostart: autostart(sys, socket, o.logFile, logger),
		Logger:    logger,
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
func autostart(sys system, socket, logFile string, logger *slog.Logger) tray.Autostart {
	exe, err := sys.executable()
	if err != nil {
		logger.Warn("bwf-tray: cannot find its own program file", "err", err)
		exe = ""
	}
	return tray.NewAutostart(exe, autostartArgs(socket, logFile))
}

// autostartArgs are the entry's arguments: --socket with the absolute
// socket this tray uses, unless it is the default one (whether it came
// from --socket, BWF_SOCKET, --data or BWF_DATA), and --log-file made
// absolute when given.
func autostartArgs(socket, logFile string) []string {
	var args []string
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
