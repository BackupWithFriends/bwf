//go:build !windows

package main

import "github.com/backupwithfriends/bwf/internal/tray"

// systemService: no system install's service for the tray here yet
// (macOS: contracts §35.9, a later slice; Linux: a box's system service
// is never stopped by the tray).
func systemService(string) (tray.Unit, bool, bool) { return nil, false, false }
