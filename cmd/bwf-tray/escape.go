package main

import "strings"

// escapeTitle escapes a menu title for the system's menu (contracts
// §26.5.2): on Windows "&" marks an access key, so it is doubled; in
// dbusmenu (Linux and the other systems that use D-Bus) "_" does, so it
// is doubled; macOS has none.
func escapeTitle(goos, s string) string {
	switch goos {
	case "windows":
		return strings.ReplaceAll(s, "&", "&&")
	case "darwin":
		return s
	}
	return strings.ReplaceAll(s, "_", "__")
}
