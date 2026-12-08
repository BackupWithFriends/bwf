//go:build windows

package browser

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// open asks the Windows shell to open the address (the default browser).
func open(rawURL string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(rawURL)
	if err != nil {
		return fmt.Errorf("the address cannot be passed to Windows")
	}
	if err := windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		// The error is Windows' own text; it does not repeat the address.
		return fmt.Errorf("Windows could not open the browser: %v", err)
	}
	return nil
}
