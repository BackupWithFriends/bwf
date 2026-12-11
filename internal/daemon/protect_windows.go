//go:build windows

package daemon

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// protectDataDir makes the data directory if needed and gives it its
// protected DACL (contracts §35.5). A failure stops the start.
func protectDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sid, err := serviceSID()
	if err != nil {
		return fmt.Errorf("cannot read bwfd's own account: %w", err)
	}
	return setDACL(dir, dataDirSDDL(sid))
}

// prepareSocketDir: on Windows the system socket is in the data
// directory, which protectDataDir made.
func prepareSocketDir(string) error { return nil }

// protectSocket gives the socket file its own DACL (contracts §35.5),
// which lets Authenticated Users connect. Until then the socket has the
// directory's inherited DACL: SYSTEM, Administrators and the service
// account only.
func protectSocket(path string) error {
	sid, err := serviceSID()
	if err != nil {
		return fmt.Errorf("cannot read bwfd's own account: %w", err)
	}
	return setDACL(path, socketSDDL(sid))
}

// systemSocketMode is unused on Windows (the DACL decides).
const systemSocketMode os.FileMode = 0o600

// setDACL sets path's DACL from SDDL, protected from inheritance.
func setDACL(path, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("security descriptor %s: %w", sddl, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("security descriptor %s: %w", sddl, err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("cannot set the permissions of %s: %w", path, err)
	}
	return nil
}

// dataDirProtection says what is wrong with the data directory's DACL
// (contracts §35.8), "" when it is as protectDataDir set it.
func dataDirProtection(dir string) (string, error) {
	sid, err := serviceSID()
	if err != nil {
		return "", err
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	return daclIssue(sd.String(), sid), nil
}
