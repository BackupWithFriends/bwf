//go:build !linux

package daemon

import "net"

// socketPeerUID is -1 (unknown) off Linux: the sign-in link's account
// check exists only on Linux (internal/web peer_linux.go).
func socketPeerUID(c net.Conn) int { return -1 }
