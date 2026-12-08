//go:build darwin

package tray

import "os"

// NewAutostart is the LaunchAgent (contracts §26.10).
func NewAutostart(exe string, args []string) Autostart {
	home, err := os.UserHomeDir()
	if err != nil {
		return brokenAutostart{err}
	}
	return newLaunchAgentAutostart(launchAgentPath(home), exe, args)
}
