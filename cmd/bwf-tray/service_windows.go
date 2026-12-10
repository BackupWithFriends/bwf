//go:build windows

package main

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/tray"
)

// systemService: socket is the system install's (%ProgramData%\bwf\
// bwfd.sock, contracts §35.9). An administrator of the computer gets
// "Stop bwf" and "Start bwf" through the bwfd service; another account
// the status only. Administrator means bwfd's own rule (§35.4): the
// Administrators group in the tray's token, also deny-only under UAC.
func systemService(socket string) (tray.Unit, bool, bool) {
	sys := localapi.SystemSocket()
	if sys == "" || !strings.EqualFold(filepath.Clean(socket), filepath.Clean(sys)) {
		return nil, false, false
	}
	if !tokenIsAdmin() {
		return nil, true, true
	}
	dir, err := localapi.SystemDataDir()
	if err != nil {
		return nil, false, true
	}
	return tray.NewServiceUnit(tray.NewWindowsService(tray.SystemServiceName), filepath.Join(dir, "logs", "bwfd.log")), false, true
}

// tokenIsAdmin reports whether this process's token has the
// Administrators group, with any attributes. When the token cannot be
// read the tray assumes an administrator: bwfd decides anyway, and its
// 403 admin_only turns the tray to the status only.
func tokenIsAdmin() bool {
	gs, err := windows.GetCurrentProcessToken().GetTokenGroups()
	if err != nil {
		return true
	}
	for _, g := range gs.AllGroups() {
		if g.Sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			return true
		}
	}
	return false
}
