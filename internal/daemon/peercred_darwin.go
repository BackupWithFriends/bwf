//go:build darwin

package daemon

import "net"

// socketPeerUID returns the user id of the process at the other end of a
// local API connection (LOCAL_PEERCRED), or -1 when it cannot be read:
// the account a sign-in link is for.
func socketPeerUID(c net.Conn) int { return darwinPeerUID(c) }
