//go:build !windows && !darwin

package daemon

import "net"

// systemPeerAdmin: on Linux a system install does not exist (bwfd
// --service is refused; the box service's socket group decides who may
// connect, contracts §27.4.1), so everyone who can connect may do
// everything, as before.
func (d *Daemon) systemPeerAdmin(net.Conn) func() bool { return func() bool { return true } }
