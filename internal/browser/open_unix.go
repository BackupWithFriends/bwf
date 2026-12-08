//go:build !windows && !darwin

package browser

import (
	"errors"
	"os"
)

// open runs xdg-open in a desktop session.
func open(rawURL string) error {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("no desktop session (DISPLAY and WAYLAND_DISPLAY are not set)")
	}
	return run("xdg-open", rawURL)
}
