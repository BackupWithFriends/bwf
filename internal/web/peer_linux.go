//go:build linux

package web

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
)

// procTables are the kernel's TCP socket tables of this process's network
// namespace (/proc/net links to /proc/self/net).
var procTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// ownUID is the user id the peer must have: this process's. A test
// replaces it to stand for another account.
var ownUID = os.Getuid

// samePeerAccount is the Linux peer check of the sign-in link (contracts
// §26.8.3 step 5): the client's socket (local address remote, peer
// address local, as the server sees the connection) must be owned by this
// process's user. Any failure refuses (fail closed).
func samePeerAccount(remote, local netip.AddrPort) error {
	me := ownUID()
	for _, p := range procTables {
		b, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue // no IPv6 in this kernel
			}
			return fmt.Errorf("reading the socket table: %w", err)
		}
		uid, found, err := socketOwner(string(b), remote, local, binary.NativeEndian)
		if err != nil {
			return err
		}
		if found {
			if uid != me {
				return errOtherAccount
			}
			return nil
		}
	}
	return errPeerNotFound
}
