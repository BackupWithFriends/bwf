package tunnel

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// soExclusiveAddrUse is SO_EXCLUSIVEADDRUSE (~SO_REUSEADDR), which
// golang.org/x/sys/windows does not name.
const soExclusiveAddrUse = ^windows.SO_REUSEADDR

// listenControl gives the socket its port alone. Without it, Windows lets
// another program bind the same port on a specific address (127.0.0.1, or
// the LAN address) next to our wildcard socket and receive the datagrams
// sent there; Linux and macOS refuse that bind.
func listenControl(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		serr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, soExclusiveAddrUse, 1)
	})
	if err != nil {
		return err
	}
	return serr
}
