package main

import (
	"strings"
	"time"
	"unicode/utf16"
)

// The desktop notifiers (contracts §28.6.2): one file per OS. The parts
// here have no build tags, so that their tests run on every OS.

// notifyTimeout bounds one notification (tray.Notifier: within 5 s).
const notifyTimeout = 5 * time.Second

// osascriptArgs are osascript's arguments for a notification on macOS.
// The title and the body are arguments of the script, never part of it,
// so no quote or backslash in them can change the script.
func osascriptArgs(title, body string) []string {
	return []string{
		"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run",
		title, body,
	}
}

// dbusBody escapes a body for notification servers that read markup.
func dbusBody(body string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(body)
}

// utf16Cut is s in UTF-16 with at most max units, the last being "…"
// when cut; a surrogate pair is never split. No terminating zero.
func utf16Cut(s string, max int) []uint16 {
	u := utf16.Encode([]rune(s))
	if len(u) <= max {
		return u
	}
	u = u[:max-1]
	if n := len(u); n > 0 && utf16.IsSurrogate(rune(u[n-1])) && u[n-1] < 0xdc00 {
		u = u[:n-1] // a high surrogate without its pair
	}
	return append(u, '…')
}
