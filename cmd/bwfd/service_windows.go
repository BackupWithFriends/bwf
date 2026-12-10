//go:build windows

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
	"github.com/backupwithfriends/bwf/internal/daemon"
)

// isWindowsService reports whether the service control manager started
// this process (contracts §35.2.1).
func isWindowsService() (bool, error) { return svc.IsWindowsService() }

// serviceLogPath is the log of bwfd as a service: DATA\logs\bwfd.log,
// %ProgramData%\bwf\logs\bwfd.log by default (contracts §35.2.1).
func serviceLogPath(dataDir string) string { return filepath.Join(dataDir, "logs", "bwfd.log") }

// runService runs bwfd under the service control manager (contracts
// §35.2.1). The data directory is protected first (§35.5), so that the
// log inside it inherits its DACL; then everything bwfd writes goes to
// the log file, which is opened (and rotated, as the tray's launcher
// does) at each start. stderr is used only when the log cannot be
// opened: a service has none, so that is lost.
func runService(cfg daemon.Config, level slog.Level, stderr io.Writer) int {
	w := stderr
	perr := daemon.ProtectDataDir(cfg.DataDir)
	if f, err := bwfdlog.OpenAppend(serviceLogPath(cfg.DataDir)); err == nil {
		defer f.Close()
		w = f
	} else {
		fmt.Fprintln(stderr, "bwfd: cannot open the log:", err)
	}
	log := slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
	if perr != nil {
		// daemon.New tries again and stops the start with this error.
		log.Warn("cannot protect the data directory", "dir", cfg.DataDir, "err", perr)
	}
	h := &scmHandler{log: log, run: func(ctx context.Context, ready func()) int {
		cfg.Ready = ready
		return runDaemon(ctx, cfg, level, w)
	}}
	if err := svc.Run("bwfd", h); err != nil {
		fmt.Fprintln(w, "bwfd: the service manager:", err)
		return 1
	}
	return h.code
}

// scmHandler is the svc.Handler: it turns the svc types into serveSCM's
// and back.
type scmHandler struct {
	log  *slog.Logger
	run  func(ctx context.Context, ready func()) int
	code int // run's exit status, for the process
}

// Execute runs bwfd. args[0] is the service's name, whose recovery
// actions are set once StartPending is reported. The exit status is
// returned as a service-specific code (0: none), so that "sc query"
// shows bwfd's own status.
func (h *scmHandler) Execute(args []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	name := "bwfd"
	if len(args) > 0 && args[0] != "" {
		name = args[0]
	}
	done := make(chan struct{})
	defer close(done)
	reqs := make(chan scmRequest)
	go func() {
		for {
			var c svc.ChangeRequest
			select {
			case c = <-r:
			case <-done:
				return
			}
			var q scmRequest
			switch c.Cmd {
			case svc.Interrogate:
				q = scmInterrogate
			case svc.Stop:
				q = scmStop
			case svc.Shutdown:
				q = scmShutdown
			default:
				h.log.Warn("the service manager sent an unexpected request", "cmd", uint32(c.Cmd))
				continue
			}
			select {
			case reqs <- q:
			case <-done:
				return
			}
		}
	}()
	report := func(st scmStatus) {
		var out svc.Status
		switch st.State {
		case scmStartPending:
			out.State = svc.StartPending
		case scmRunning:
			out.State = svc.Running
		case scmStopPending:
			out.State = svc.StopPending
		}
		if st.Accepts {
			out.Accepts = svc.AcceptStop | svc.AcceptShutdown
		}
		out.WaitHint = uint32(st.WaitHint / time.Millisecond)
		s <- out
	}
	h.code = serveSCM(reqs, report, func(ctx context.Context, ready func()) int {
		if err := setRecovery(name); err != nil {
			h.log.Warn("cannot set the service's recovery actions", "service", name, "err", err)
		}
		return h.run(ctx, ready)
	})
	if h.code == 0 {
		return false, 0
	}
	return true, uint32(h.code)
}

// setRecovery sets the service's recovery actions (contracts §35.2.1):
// restart after serviceRecovery's delays, the count reset after
// serviceRecoveryReset; also when bwfd stops itself with an error
// (a non-crash failure: exit status 1 or 3 reported as Stopped), not
// only when its process dies. Done by bwfd because wixl cannot.
func setRecovery(name string) error {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(m)
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	// SERVICE_START: a restart action needs it.
	h, err := windows.OpenService(m, n, windows.SERVICE_CHANGE_CONFIG|windows.SERVICE_START|windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return err
	}
	s := &mgr.Service{Name: name, Handle: h}
	defer s.Close()
	actions := make([]mgr.RecoveryAction, len(serviceRecovery))
	for i, d := range serviceRecovery {
		actions[i] = mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: d}
	}
	if err := s.SetRecoveryActions(actions, uint32(serviceRecoveryReset/time.Second)); err != nil {
		return err
	}
	return s.SetRecoveryActionsOnNonCrashFailures(true)
}
