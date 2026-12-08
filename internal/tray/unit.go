package tray

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Unit is a service manager entry that runs bwfd: on Linux the packages'
// systemd user unit (contracts §27.6.1). The tray's "Stop bwf" and "Start
// bwf" use it there instead of stopping bwfd itself, so that systemd
// knows (owner decision after M8).
type Unit interface {
	Stop(ctx context.Context) error
	Start(ctx context.Context) error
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
}

// NewSystemdUserUnit is the user unit name, run through systemctl.
func NewSystemdUserUnit(name string) *SystemdUserUnit {
	return &SystemdUserUnit{Name: name, run: func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	}}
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
