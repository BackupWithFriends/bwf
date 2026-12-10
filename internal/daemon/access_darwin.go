//go:build darwin

package daemon

import (
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// darwinAdmins keeps the admin group answers of this process.
var darwinAdmins = newAdminMembership()

// systemPeerAdmin decides a macOS caller (contracts §35.4): its user id
// from LOCAL_PEERCRED (getpeereid), then root, bwfd's own account (the
// service account) or a member of the admin group. Any failure is no.
func (d *Daemon) systemPeerAdmin(c net.Conn) bool {
	uid := darwinPeerUID(c)
	if uid < 0 {
		d.log.Debug("local API caller: cannot read its user id; status only")
	}
	return darwinAdmins.uidIsAdmin(uid, os.Geteuid())
}

// darwinPeerUID returns the user id of the process at the other end of
// a local API connection, or -1.
func darwinPeerUID(c net.Conn) int {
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
		if cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED); err == nil {
			uid = int(cred.Uid)
		}
	})
	return uid
}
