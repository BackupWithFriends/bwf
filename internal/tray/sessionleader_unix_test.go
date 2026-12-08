//go:build unix

package tray

import "syscall"

// sessionLeader: after Setsid the process leads its own process group.
func sessionLeader() bool { return syscall.Getpgrp() == syscall.Getpid() }
