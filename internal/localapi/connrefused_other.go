//go:build !windows

package localapi

// connRefusedOS: syscall.ECONNREFUSED already covers the other systems.
func connRefusedOS(err error) bool { return false }
