//go:build windows

package tray

import "golang.org/x/sys/windows"

// winProc is a process handle: while it is open, the id cannot name
// another process.
type winProc struct{ h windows.Handle }

func openProc(pid int) (proc, error) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	return winProc{h}, nil
}

// alive: the process handle is not signalled yet.
func (w winProc) alive() bool {
	ev, err := windows.WaitForSingleObject(w.h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

func (w winProc) kill() error { return windows.TerminateProcess(w.h, 1) }

func (w winProc) release() { windows.CloseHandle(w.h) }
