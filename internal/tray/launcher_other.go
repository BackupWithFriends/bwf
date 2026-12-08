//go:build !unix && !windows

package tray

import "syscall"

// detachAttr: nothing to set on this system.
func detachAttr() *syscall.SysProcAttr { return nil }
