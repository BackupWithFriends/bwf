//go:build windows

package tray

import "syscall"

// createNoWindow is CREATE_NO_WINDOW (winbase.h), which package syscall
// does not name.
const createNoWindow = 0x08000000

// detachAttr starts bwfd without a console window and in a process group
// of its own, so that it outlives the tray (contracts §27.4.5).
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: createNoWindow | syscall.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
}
