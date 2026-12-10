//go:build !windows && !darwin

package main

import "github.com/backupwithfriends/bwf/internal/tray"

// systemService: no system install's service for the tray here (Linux:
// a box's system service is never stopped by the tray).
func systemService(string) (tray.Unit, bool, bool) { return nil, false, false }
