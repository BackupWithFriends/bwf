//go:build !linux && !darwin && !windows

package tray

// NewAutostart: start at login is not supported on this system.
func NewAutostart(exe string, args []string) Autostart { return unsupportedAutostart{} }
