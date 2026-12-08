//go:build linux

package daemon

import (
	"net"

	"golang.org/x/sys/unix"
)

// socketPeerUID returns the user id of the process at the other end of a
// local API connection (SO_PEERCRED), or -1 when it cannot be read.
func socketPeerUID(c net.Conn) int {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return -1
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1
	}
	uid := -1
	raw.Control(func(fd uintptr) {
		if cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			uid = int(cred.Uid)
		}
	})
	return uid
}
