//go:build !windows

package main

import (
	"io"
	"log/slog"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// isWindowsService is false off Windows: there is no service control
// manager.
func isWindowsService() (bool, error) { return false, nil }

// runService is Windows only; run never calls it elsewhere.
func runService(daemon.Config, slog.Level, io.Writer) int { return 1 }
