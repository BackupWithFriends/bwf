package main

import (
	"fmt"

	"github.com/godbus/dbus/v5"
)

// checkDesktop reports whether a D-Bus session bus is reachable, which
// the Linux tray needs (StatusNotifierItem). fyne.io/systray does not
// stop without one: it logs the error, runs an invisible tray and
// panics when it quits (it closes a nil connection). The probe resolves
// the bus the way the library does (DBUS_SESSION_BUS_ADDRESS, else the
// user's runtime directory or autolaunch), then closes its connection.
func checkDesktop() error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("bwf-tray needs a desktop session (no D-Bus session bus): %w", err)
	}
	return conn.Close()
}
