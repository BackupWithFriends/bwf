package daemon

import (
	"net"
	"runtime"
)

// systemPeerAdmin is this system's caller check (contracts §35.4). Until
// the Windows and macOS checks exist, a caller there is status only;
// elsewhere everyone who can connect may do everything, as before.
func (d *Daemon) systemPeerAdmin(net.Conn) bool {
	return runtime.GOOS != "windows" && runtime.GOOS != "darwin"
}
