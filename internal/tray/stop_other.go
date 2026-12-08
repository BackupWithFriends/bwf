//go:build !unix && !windows

package tray

import "errors"

// openProc: no way to watch a process on this system.
func openProc(int) (proc, error) { return nil, errors.New("not supported on this system") }
