//go:build !linux && !darwin

package daemon

import "net"

// socketPeerUID is -1 (unknown) on Windows: the sign-in link's account
// check exists only on Linux and macOS (internal/web peer_linux.go,
// peer_darwin.go).
func socketPeerUID(c net.Conn) int { return -1 }
