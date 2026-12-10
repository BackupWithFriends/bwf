package main

import "errors"

// installerAutostart is "Start at login" in a system install (contracts
// §35.9): the system installer's entry (HKLM ...\Run, value bwf-tray)
// starts the tray at login for every account, so it is shown ticked and
// the tray does not change it.
type installerAutostart struct{}

var errInstallerAutostart = errors.New("the installer starts bwf-tray at login for every account; an administrator can change that")

func (installerAutostart) Enabled() (bool, error) { return true, nil }
func (installerAutostart) Enable() error          { return nil }
func (installerAutostart) Disable() error         { return errInstallerAutostart }
