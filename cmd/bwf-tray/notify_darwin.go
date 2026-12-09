package main

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// osascriptNotifier shows a notification with osascript's "display
// notification" (macOS shows it as Script Editor's).
type osascriptNotifier struct{}

func newNotifier(*slog.Logger) tray.Notifier { return osascriptNotifier{} }

func (osascriptNotifier) Notify(title, body string) error {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	// The output is not kept: it could repeat the text.
	if err := exec.CommandContext(ctx, "/usr/bin/osascript", osascriptArgs(title, body)...).Run(); err != nil {
		return fmt.Errorf("osascript: %w", err)
	}
	return nil
}
