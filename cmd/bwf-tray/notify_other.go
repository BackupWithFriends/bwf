//go:build !linux && !darwin && !windows

package main

import (
	"log/slog"

	"github.com/bwf/bwf/internal/tray"
)

// newNotifier: no notifier on this system.
func newNotifier(*slog.Logger) tray.Notifier { return nil }
