//go:build unix

package tray

import (
	"errors"
	"os"
	"syscall"
)

// unixProc is a process found by its id. On Linux os.FindProcess holds a
// pidfd, so the id cannot be reused under it; elsewhere the id is used
// within seconds of the process giving it.
type unixProc struct{ p *os.Process }

func openProc(pid int) (proc, error) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil, err
	}
	return unixProc{p}, nil
}

// alive: signal 0 reaches it (EPERM: it exists but is not ours).
func (u unixProc) alive() bool {
	err := u.p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

func (u unixProc) kill() error {
	if err := u.p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func (u unixProc) release() { u.p.Release() }
