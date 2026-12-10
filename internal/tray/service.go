package tray

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
)

// ServiceUnit is the Windows service of a system install (contracts
// §35.9): "Stop bwf" and "Start bwf" ask the service manager, as "sc stop
// bwfd" and "sc start bwfd" do. The tray runs without elevation: when
// its own rights are not enough (an administrator under UAC), it asks for
// an administrator's consent (the UAC prompt) and runs sc.exe elevated.
type ServiceUnit struct {
	ctl     ServiceControl
	logPath string
	poll    time.Duration
	wait    time.Duration
}

// ServiceControl is the service manager's side of a ServiceUnit; the
// real one is NewWindowsService's, tests use a fake.
type ServiceControl interface {
	// Control starts (start true) or stops the service with the tray's
	// own rights. ErrAccessDenied (errors.Is) when they are not enough.
	// Starting a running service or stopping a stopped one is no error.
	Control(start bool) error
	// Elevated does the same with an administrator's consent (the UAC
	// prompt); it may return before the request has reached the
	// service. An error when the consent was not given.
	Elevated(start bool) error
	// Query reads the service's state.
	Query() (ServiceState, error)
}

// ServiceState is what Query reads.
type ServiceState struct {
	Running, Stopped bool
	// ExitCode is a stopped service's exit status (its service-specific
	// exit code: bwfd's own exit status, 0 none).
	ExitCode uint32
}

// ErrAccessDenied: the tray's rights are not enough for the service
// manager.
var ErrAccessDenied = errors.New("access denied")

// SystemServiceName is the system install's service (contracts §35.2.1).
const SystemServiceName = "bwfd"

// serviceWait bounds how long Stop and Start wait for the service to
// reach the state (its stop wait hint is 30 s; a UAC prompt waits for a
// person).
const serviceWait = 2 * time.Minute

// NewServiceUnit is a ServiceUnit on ctl; logPath is bwfd's log, read for
// its last start failure (administrators may read it).
func NewServiceUnit(ctl ServiceControl, logPath string) *ServiceUnit {
	return &ServiceUnit{ctl: ctl, logPath: logPath, poll: 250 * time.Millisecond, wait: serviceWait}
}

// Stop stops the service and waits until it has stopped.
func (u *ServiceUnit) Stop(ctx context.Context) error { return u.change(ctx, false) }

// Start starts the service and waits until it runs.
func (u *ServiceUnit) Start(ctx context.Context) error { return u.change(ctx, true) }

func (u *ServiceUnit) change(ctx context.Context, start bool) error {
	err := u.ctl.Control(start)
	elevated := false
	if errors.Is(err, ErrAccessDenied) {
		elevated = true
		err = u.ctl.Elevated(start)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, u.wait)
	defer cancel()
	// A start through the service manager is pending when Control
	// returns; an elevated one may not have reached it yet, so a stopped
	// service counts as failed only once it was seen pending.
	pending := !elevated
	for {
		st, err := u.ctl.Query()
		switch {
		case err != nil:
			return err
		case start && st.Running, !start && st.Stopped:
			return nil
		case start && !st.Stopped:
			pending = true
		case start && pending:
			if st.ExitCode != 0 {
				return fmt.Errorf("bwfd stopped at once with status %d", st.ExitCode)
			}
			return errors.New("bwfd stopped at once")
		}
		select {
		case <-ctx.Done():
			if start {
				return errors.New("the service did not start in time")
			}
			return errors.New("the service did not stop in time")
		case <-time.After(u.poll):
		}
	}
}

// Failure reads why the service is not running: its exit status (3: the
// data directory belongs to the other role) and bwfd's last fatal line
// in its log, when the tray may read the log.
func (u *ServiceUnit) Failure(context.Context) (UnitFailure, error) {
	st, err := u.ctl.Query()
	if err != nil {
		return UnitFailure{}, err
	}
	var f UnitFailure
	if !st.Stopped {
		return f, nil
	}
	f.Fatal = st.ExitCode == bwfdlog.ExitRoleMismatch
	if u.logPath != "" {
		if first, _, err := bwfdlog.LastFatal(u.logPath, 0); err == nil {
			f.Text = first
		}
	}
	return f, nil
}

// LogHint is the menu's line about where the log is.
func (u *ServiceUnit) LogHint() string { return "Log: " + u.logPath }

// NotByUnit is the notice when bwfd still answers after the service
// stopped: another bwfd answers on the socket.
func (u *ServiceUnit) NotByUnit() string {
	return "bwfd still runs: it is not the bwfd service; stop it where it was started."
}
