//go:build !windows

package tunnel

import "syscall"

// listenControl: nothing to set; Linux and macOS already refuse a second
// bind of the port on a specific address (see listen_windows.go).
func listenControl(_, _ string, _ syscall.RawConn) error { return nil }
