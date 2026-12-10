//go:build windows

package tray

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// NewWindowsService is the ServiceControl of the Windows service name,
// opened with the least rights each call needs (a tray is not elevated:
// mgr.Connect and mgr.OpenService ask for every right).
func NewWindowsService(name string) ServiceControl { return winService{name: name} }

type winService struct{ name string }

func (w winService) open(access uint32) (*mgr.Service, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, denied(err)
	}
	defer windows.CloseServiceHandle(m)
	n, err := windows.UTF16PtrFromString(w.name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenService(m, n, access)
	if err != nil {
		return nil, denied(err)
	}
	return &mgr.Service{Name: w.name, Handle: h}, nil
}

// denied wraps ERROR_ACCESS_DENIED as ErrAccessDenied.
func denied(err error) error {
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return errors.Join(ErrAccessDenied, err)
	}
	return err
}

func (w winService) Control(start bool) error {
	access := uint32(windows.SERVICE_STOP)
	if start {
		access = windows.SERVICE_START
	}
	s, err := w.open(access)
	if err != nil {
		return err
	}
	defer s.Close()
	if start {
		err = s.Start()
		if errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return nil
		}
		return denied(err)
	}
	_, err = s.Control(svc.Stop)
	if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return nil
	}
	return denied(err)
}

// Elevated runs "sc.exe stop NAME" (or start) through the UAC prompt
// (ShellExecute with the verb runas), without a window. It returns once
// sc.exe was started: change waits for the state.
func (w winService) Elevated(start bool) error {
	verb := "stop"
	if start {
		verb = "start"
	}
	sc := filepath.Join(os.Getenv("SystemRoot"), "System32", "sc.exe")
	runas, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(sc)
	if err != nil {
		return err
	}
	args, err := windows.UTF16PtrFromString(verb + " " + w.name)
	if err != nil {
		return err
	}
	err = windows.ShellExecute(0, runas, file, args, nil, windows.SW_HIDE)
	if errors.Is(err, windows.ERROR_CANCELLED) {
		return errors.New("an administrator's consent is needed")
	}
	return err
}

func (w winService) Query() (ServiceState, error) {
	s, err := w.open(windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return ServiceState{}, err
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return ServiceState{}, err
	}
	out := ServiceState{Running: st.State == svc.Running, Stopped: st.State == svc.Stopped}
	if out.Stopped {
		out.ExitCode = st.ServiceSpecificExitCode
	}
	return out, nil
}
