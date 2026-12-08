//go:build darwin

package browser

// open runs macOS's open(1).
func open(rawURL string) error { return run("/usr/bin/open", rawURL) }
