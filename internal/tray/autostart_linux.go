//go:build linux

package tray

import (
	"os"
	"path/filepath"
)

// NewAutostart is the XDG autostart entry (contracts §26.10).
func NewAutostart(exe string, args []string) Autostart {
	home, err := os.UserHomeDir()
	if err != nil && !filepath.IsAbs(os.Getenv("XDG_CONFIG_HOME")) {
		return brokenAutostart{err}
	}
	return newDesktopAutostart(xdgAutostartPath(os.Getenv, home), exe, args)
}
