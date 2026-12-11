//go:build windows

package main

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// serviceName is the system install's service (packaging/windows/
// bwf-system.wxs).
const serviceName = "bwfd"

// newWinOps is the Windows service manager for bwf service account and
// bwf doctor (contracts §35.3, §35.8).
func newWinOps() *winOps {
	return &winOps{
		installed: func() bool {
			s, err := openService(windows.SERVICE_QUERY_CONFIG)
			if err != nil {
				return false
			}
			s.Close()
			return true
		},
		elevated: func() bool { return windows.GetCurrentProcessToken().IsElevated() },
		account: func() (string, error) {
			s, err := openService(windows.SERVICE_QUERY_CONFIG)
			if err != nil {
				return "", err
			}
			defer s.Close()
			cfg, err := s.Config()
			if err != nil {
				return "", fmt.Errorf("reading the bwfd service: %w", err)
			}
			return cfg.ServiceStartName, nil
		},
		sid: func(name string) (string, error) {
			if winAccountName(name) == winLocalSystem {
				return "S-1-5-18", nil
			}
			sid, _, _, err := windows.LookupSID("", name)
			if err != nil {
				return "", err
			}
			return sid.String(), nil
		},
		state: func() (string, error) {
			s, err := openService(windows.SERVICE_QUERY_STATUS)
			if err != nil {
				return "", err
			}
			defer s.Close()
			st, err := s.Query()
			if err != nil {
				return "", err
			}
			switch st.State {
			case svc.Running:
				return "running", nil
			case svc.Stopped:
				return "stopped", nil
			case svc.StartPending:
				return "starting", nil
			case svc.StopPending:
				return "stopping", nil
			}
			return "paused", nil
		},
		stop: func() error {
			s, err := openService(windows.SERVICE_STOP | windows.SERVICE_QUERY_STATUS)
			if err != nil {
				return err
			}
			defer s.Close()
			st, err := s.Query()
			if err != nil {
				return err
			}
			if st.State != svc.Stopped && st.State != svc.StopPending {
				if _, err := s.Control(svc.Stop); err != nil {
					return err
				}
			}
			return waitState(s, svc.Stopped, 60*time.Second)
		},
		start: func() error {
			s, err := openService(windows.SERVICE_START | windows.SERVICE_QUERY_STATUS)
			if err != nil {
				return err
			}
			defer s.Close()
			if err := s.Start(); err != nil {
				return err
			}
			// Running, or stopped again: bwfd stops when it cannot set up
			// its data folder (its log says why).
			end := time.Now().Add(60 * time.Second)
			for {
				st, err := s.Query()
				if err != nil {
					return err
				}
				switch st.State {
				case svc.Running:
					return nil
				case svc.Stopped:
					return fmt.Errorf("bwfd stopped right after it started (exit code %d); its log is in %%ProgramData%%\\bwf\\logs", st.ServiceSpecificExitCode)
				}
				if time.Now().After(end) {
					return errors.New("bwfd did not start within a minute")
				}
				time.Sleep(250 * time.Millisecond)
			}
		},
		setAccount: func(name string) error {
			s, err := openService(windows.SERVICE_CHANGE_CONFIG | windows.SERVICE_QUERY_CONFIG)
			if err != nil {
				return err
			}
			defer s.Close()
			cfg, err := s.Config()
			if err != nil {
				return err
			}
			cfg.ServiceStartName, cfg.Password = name, ""
			return s.UpdateConfig(cfg)
		},
		setDACL: func(path, sddl string) error {
			sd, err := windows.SecurityDescriptorFromString(sddl)
			if err != nil {
				return err
			}
			dacl, _, err := sd.DACL()
			if err != nil {
				return err
			}
			return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
		},
	}
}

// openService opens the bwfd service with the given access only, so that
// a standard account may query it.
func openService(access uint32) (*mgr.Service, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, fmt.Errorf("the service manager: %w", err)
	}
	defer windows.CloseServiceHandle(scm)
	name, _ := windows.UTF16PtrFromString(serviceName)
	h, err := windows.OpenService(scm, name, access)
	if err != nil {
		return nil, fmt.Errorf("the bwfd service: %w", err)
	}
	return &mgr.Service{Name: serviceName, Handle: h}, nil
}

func waitState(s *mgr.Service, want svc.State, d time.Duration) error {
	for end := time.Now().Add(d); ; time.Sleep(250 * time.Millisecond) {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("bwfd did not stop within %v", d)
		}
	}
}
