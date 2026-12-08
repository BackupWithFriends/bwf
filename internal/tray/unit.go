package tray

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/bwfdlog"
)

// Unit is a service manager entry that runs bwfd: on Linux the packages'
// systemd user unit (contracts §27.6.1). The tray's "Stop bwf" and "Start
// bwf" use it there instead of stopping bwfd itself, so that systemd
// knows (owner decision after M8).
type Unit interface {
	Stop(ctx context.Context) error
	Start(ctx context.Context) error
	// Failure says why the unit is not running (contracts §28.1.2); it
	// runs only while bwfd does not answer.
	Failure(ctx context.Context) (UnitFailure, error)
}

// UnitFailure is a unit's last start failure.
type UnitFailure struct {
	Text  string // bwfd's own fatal line from the journal ("" none)
	Fatal bool   // exit status 3: the data directory belongs to the other role
}

// UserUnitName is the packages' user unit (packaging/linux/bwfd.user.service).
const UserUnitName = "bwfd.service"

// unitTimeout bounds one systemctl call; the unit's own stop timeout is
// systemd's default (90 s).
const unitTimeout = 2 * time.Minute

// SystemdUserUnit runs "systemctl --user" for one unit.
type SystemdUserUnit struct {
	Name string
	// run runs systemctl with args and returns its combined output;
	// tests replace it.
	run func(ctx context.Context, args ...string) ([]byte, error)
	// journal runs journalctl --user with args; tests replace it.
	journal func(ctx context.Context, args ...string) ([]byte, error)
}

// NewSystemdUserUnit is the user unit name, run through systemctl.
func NewSystemdUserUnit(name string) *SystemdUserUnit {
	return &SystemdUserUnit{Name: name, run: func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	}, journal: func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "journalctl", append([]string{"--user"}, args...)...).Output()
	}}
}

// failureTimeout bounds each command of Failure.
const failureTimeout = 2 * time.Second

// Failure asks systemd why the unit is not running. A unit in state
// "failed" has its journal read for bwfd's last fatal line.
func (u *SystemdUserUnit) Failure(ctx context.Context) (UnitFailure, error) {
	cx, cancel := context.WithTimeout(ctx, failureTimeout)
	out, err := u.run(cx, "show", u.Name, "--property=ActiveState,ExecMainStatus")
	cancel()
	if err != nil {
		return UnitFailure{}, err
	}
	var f UnitFailure
	failed := false
	for _, l := range strings.Split(string(out), "\n") {
		switch k, v, _ := strings.Cut(strings.TrimSpace(l), "="); k {
		case "ActiveState":
			failed = v == "failed"
		case "ExecMainStatus":
			f.Fatal = v == strconv.Itoa(bwfdlog.ExitRoleMismatch)
		}
	}
	if !failed {
		return UnitFailure{}, nil
	}
	cx, cancel = context.WithTimeout(ctx, failureTimeout)
	defer cancel()
	if u.journal == nil {
		return f, nil
	}
	j, err := u.journal(cx, "-u", u.Name, "-n", "50", "-o", "cat", "--no-pager")
	if err != nil {
		return f, nil // the status is still known
	}
	first, _ := bwfdlog.Parse(string(bytes.ToValidUTF8(j, nil)))
	f.Text = cleanBytes(first, maxFailure)
	return f, nil
}

// Loaded reports whether the user manager knows the unit (it is
// installed); false also when systemctl or a user manager is missing.
func (u *SystemdUserUnit) Loaded(ctx context.Context) bool {
	cx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := u.run(cx, "show", "--property=LoadState", "--value", u.Name)
	return err == nil && strings.TrimSpace(string(out)) == "loaded"
}

func (u *SystemdUserUnit) Stop(ctx context.Context) error  { return u.call(ctx, "stop") }
func (u *SystemdUserUnit) Start(ctx context.Context) error { return u.call(ctx, "start") }

func (u *SystemdUserUnit) call(ctx context.Context, verb string) error {
	cx, cancel := context.WithTimeout(ctx, unitTimeout)
	defer cancel()
	out, err := u.run(cx, verb, u.Name)
	if err != nil {
		msg := strings.TrimSpace(string(bytes.ToValidUTF8(out, nil)))
		if msg == "" {
			return fmt.Errorf("systemctl --user %s %s: %w", verb, u.Name, err)
		}
		return errors.New("systemctl --user " + verb + " " + u.Name + ": " + msg)
	}
	return nil
}
