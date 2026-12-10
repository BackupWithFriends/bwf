//go:build darwin

package main

import (
	"os"
	"path/filepath"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray"
)

// systemService: socket is the system install's (/var/run/bwf/bwfd.sock,
// contracts §35.9). An administrator of the Mac (a member of the admin
// group, gid 80: bwfd's rule, §35.4) gets "Stop bwf" and "Start bwf"
// through launchd with an administrator's password; another account the
// status only.
func systemService(socket string) (tray.Unit, bool, bool) {
	if sys := localapi.SystemSocket(); sys == "" || filepath.Clean(socket) != sys {
		return nil, false, false
	}
	if !inAdminGroup() {
		return nil, true, true
	}
	return tray.NewServiceUnit(tray.NewLaunchdService(tray.SystemDaemonLabel), tray.SystemDaemonLog), false, true
}

// adminGID is the macOS admin group.
const adminGID = 80

// inAdminGroup reports whether this process's groups have admin. When
// they cannot be read the tray assumes an administrator: bwfd decides
// anyway, and its 403 admin_only turns the tray to the status only.
func inAdminGroup() bool {
	gs, err := os.Getgroups()
	if err != nil {
		return true
	}
	for _, g := range gs {
		if g == adminGID {
			return true
		}
	}
	return os.Getegid() == adminGID
}
