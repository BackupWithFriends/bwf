//go:build darwin && !cgo

package main

import (
	"errors"
	"log/slog"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// newBackend: the macOS tray needs cgo (Cocoa), so this build has none.
func newBackend(*slog.Logger) (tray.Backend, error) {
	return nil, errors.New("bwf-tray for macOS needs cgo: build it on a Mac with CGO_ENABLED=1 (see docs/clients.md)")
}
