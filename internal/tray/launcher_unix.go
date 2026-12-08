//go:build unix

package tray

import "syscall"

// detachAttr puts bwfd in a session of its own, so that it outlives the
// tray and its terminal (contracts §27.4.5).
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
