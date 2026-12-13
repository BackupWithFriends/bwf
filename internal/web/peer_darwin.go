//go:build darwin

package web

import (
	"fmt"
	"net/netip"
	"os"

	"golang.org/x/sys/unix"
)

// ownUID is the user id the peer must have when the link has no
// requesting account: this process's. A test replaces it to stand for
// another account.
var ownUID = os.Getuid

// samePeerAccount is the macOS peer check of the sign-in link (contracts
// §26.8.3 step 5), as on Linux: the client's socket (local address
// remote, peer address local, as the server sees the connection) must be
// owned by uid, the account that asked for the link, or by this process's
// user when uid is negative. The socket table is the sysctl
// net.inet.tcp.pcblist64, which every account may read (netstat uses
// it). Any failure refuses (fail closed).
func samePeerAccount(remote, local netip.AddrPort, uid int) error {
	me := uid
	if me < 0 {
		me = ownUID()
	}
	buf, err := unix.SysctlRaw("net.inet.tcp.pcblist64")
	if err != nil {
		return fmt.Errorf("reading the socket table: %w", err)
	}
	owner, found, err := pcbOwner(buf, remote, local)
	if err != nil {
		return err
	}
	if !found {
		return errPeerNotFound
	}
	if owner != me {
		return errOtherAccount
	}
	return nil
}
