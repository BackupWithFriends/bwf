package main

import (
	"context"
	"log/slog"

	"github.com/godbus/dbus/v5"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// dbusNotifier shows a notification through the session bus's
// org.freedesktop.Notifications (godbus, already linked for the tray).
// Without a notification server the call fails.
type dbusNotifier struct{}

func newNotifier(*slog.Logger) tray.Notifier { return dbusNotifier{} }

func (dbusNotifier) Notify(title, body string) error {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return err
	}
	defer conn.Close()
	// Notify(app_name s, replaces_id u, app_icon s, summary s, body s,
	// actions as, hints a{sv}, expire_timeout i) → id u.
	call := conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications").CallWithContext(ctx,
		"org.freedesktop.Notifications.Notify", 0,
		"bwf", uint32(0), "", title, dbusBody(body), []string{}, map[string]dbus.Variant{}, int32(-1))
	return call.Err
}
