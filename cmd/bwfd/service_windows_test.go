//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestWindowsService installs bwfd as a throwaway service of its own
// (not "bwfd"), with a data directory of the test's, and checks contracts
// §35.2.1 on a real service manager: Running once the local API
// answers, the log file in DATA\logs with the data directory's protected
// DACL, the recovery actions, and a stop within 30 s with exit code 0.
// It needs an elevated administrator (CI runners are); skipped otherwise.
func TestWindowsService(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated administrator")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "bwfd.exe")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	data := filepath.Join(dir, "data")
	sock := filepath.Join(data, "bwfd.sock")
	m, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect()
	name := fmt.Sprintf("bwfd-test-%d", os.Getpid())
	s, err := m.CreateService(name, exe, mgr.Config{DisplayName: "bwf test service", StartType: mgr.StartManual},
		"--service", "--data", data, "--socket", sock, "--udp-port", "0", "--web", "off", "--rendezvous", "http://127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.Control(svc.Stop)
		waitState(t, s, svc.Stopped, 30*time.Second)
		s.Delete()
		s.Close()
	}()
	logPath := filepath.Join(data, "logs", "bwfd.log")
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	if !waitState(t, s, svc.Running, 60*time.Second) {
		b, _ := os.ReadFile(logPath)
		t.Fatalf("not running; log:\n%s", b)
	}
	// Running means the local API answers.
	if _, err := localapi.NewClient(sock).Status(context.Background()); err != nil {
		t.Errorf("status right after Running: %v", err)
	}
	st, err := s.Query()
	if err != nil {
		t.Fatal(err)
	}
	if st.Accepts&(svc.AcceptStop|svc.AcceptShutdown) != svc.AcceptStop|svc.AcceptShutdown {
		t.Errorf("accepts %#x", st.Accepts)
	}

	acts, err := s.RecoveryActions()
	if err != nil {
		t.Fatal(err)
	}
	var delays []time.Duration
	for _, a := range acts {
		if a.Type != mgr.ServiceRestart {
			t.Errorf("recovery action %+v", a)
		}
		delays = append(delays, a.Delay)
	}
	if fmt.Sprint(delays) != fmt.Sprint(serviceRecovery) {
		t.Errorf("recovery delays %v, want %v", delays, serviceRecovery)
	}
	if p, err := s.ResetPeriod(); err != nil || p != 86400 {
		t.Errorf("reset period %d %v", p, err)
	}
	if on, err := s.RecoveryActionsOnNonCrashFailures(); err != nil || !on {
		t.Errorf("non-crash failures %v %v", on, err)
	}

	// The log: bwfd's lines, and the data directory's DACL (no Users,
	// no Authenticated Users).
	b, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(b), "bwfd started") {
		t.Errorf("log %q: %v", b, err)
	}
	sd, err := windows.GetNamedSecurityInfo(logPath, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	sddl := sd.String()
	t.Logf("log DACL %s", sddl)
	for _, bad := range []string{";;;BU)", ";;;AU)", ";;;WD)", ";;;IU)"} {
		if strings.Contains(sddl, bad) {
			t.Errorf("the log's DACL has %s: %s", bad, sddl)
		}
	}

	// Stop: within 30 s, exit code 0.
	start := time.Now()
	if _, err := s.Control(svc.Stop); err != nil {
		t.Fatal(err)
	}
	if !waitState(t, s, svc.Stopped, 30*time.Second) {
		t.Fatal("not stopped within 30 s")
	}
	t.Logf("stopped in %v", time.Since(start))
	st, err = s.Query()
	if err != nil {
		t.Fatal(err)
	}
	if st.Win32ExitCode != 0 || st.ServiceSpecificExitCode != 0 {
		t.Errorf("exit codes %d, %d", st.Win32ExitCode, st.ServiceSpecificExitCode)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Error("the socket is still there")
	}
}

// waitState waits until the service is in state want.
func waitState(t *testing.T, s *mgr.Service, want svc.State, budget time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(budget)
	for {
		st, err := s.Query()
		if err == nil && st.State == want {
			return true
		}
		if time.Now().After(deadline) {
			t.Logf("state %v (want %v), err %v", st.State, want, err)
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}
