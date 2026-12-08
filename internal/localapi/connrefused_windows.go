//go:build windows

package localapi

import (
	"errors"

	"golang.org/x/sys/windows"
)

// connRefusedOS: Winsock's "connection refused", which a unix socket
// nobody listens on gives on Windows.
func connRefusedOS(err error) bool {
	return errors.Is(err, windows.WSAECONNREFUSED)
}
