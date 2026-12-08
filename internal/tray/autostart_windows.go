//go:build windows

package tray

import (
	"errors"

	"golang.org/x/sys/windows/registry"
)

// runKey is the per-user Run key; runName the value's name.
const (
	runKey  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runName = "bwf-tray"
)

// registryAutostart is the Run value (contracts §26.10, decided over a
// Startup-folder shortcut and a .cmd file). Task Manager's own
// "disable" (StartupApproved\Run) is not read.
type registryAutostart struct {
	exe  string
	args []string
}

// NewAutostart is the Run registry value.
func NewAutostart(exe string, args []string) Autostart {
	return registryAutostart{exe: exe, args: args}
}

func (r registryAutostart) Enabled() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runName)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (r registryAutostart) Enable() error {
	v, err := RunValue(r.exe, r.args)
	if err != nil {
		return err
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(runName, v)
}

func (r registryAutostart) Disable() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(runName); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}
