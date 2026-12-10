package tray

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// launchctl print's output for a LaunchDaemon (the job's own lines one
// tab in; nested blocks have their own "state" lines).
const (
	printRunning  = "system/com.backupwithfriends.bwfd = {\n\tactive count = 1\n\tpath = /Library/LaunchDaemons/com.backupwithfriends.bwfd.plist\n\ttype = LaunchDaemon\n\tstate = running\n\n\tprogram = /Library/PrivilegedHelperTools/com.backupwithfriends.bwf/bwfd\n\tendpoints = {\n\t\tstate = active\n\t}\n\tpid = 412\n\tlast exit code = (never exited)\n}\n"
	printStopped  = "system/com.backupwithfriends.bwfd = {\n\tactive count = 0\n\tstate = not running\n\tlast exit code = 0\n}\n"
	printFailing  = "system/com.backupwithfriends.bwfd = {\n\tactive count = 0\n\tstate = spawn scheduled\n\tlast exit code = 3\n}\n"
	printFailing2 = "system/com.backupwithfriends.bwfd = {\n\tstate = waiting\n\tlast exit code = 78: EX_CONFIG\n}\n"
	printStarting = "system/com.backupwithfriends.bwfd = {\n\tstate = spawn scheduled\n\tlast exit code = 0\n}\n"
)

func TestParseLaunchctlPrint(t *testing.T) {
	for _, c := range []struct {
		out  string
		want ServiceState
	}{
		{printRunning, ServiceState{Running: true}},
		{printStopped, ServiceState{Stopped: true}},
		{printFailing, ServiceState{Stopped: true, ExitCode: 3}},
		{printFailing2, ServiceState{Stopped: true, ExitCode: 78}},
		{printStarting, ServiceState{}},
		{"", ServiceState{}},
	} {
		if got := parseLaunchctlPrint([]byte(c.out)); got != c.want {
			t.Errorf("%q: %+v, want %+v", c.out, got, c.want)
		}
	}
}

// fakeLaunchctl answers launchctl and osascript as launchd would.
type fakeLaunchctl struct {
	calls    []string
	state    string // the print output
	onStart  string // the print output after a start
	canceled bool   // the administrator prompt is cancelled
}

func (f *fakeLaunchctl) run(name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch {
	case name == osascriptPath && f.canceled:
		return []byte("0:-1: execution error: User canceled. (-128)"), errors.New("exit status 1")
	case name == osascriptPath && strings.Contains(args[1], "kickstart"):
		f.state = f.onStart
	case name == osascriptPath && strings.Contains(args[1], "kill"):
		f.state = printStopped
	case name == launchctlPath && args[0] == "print":
		if f.state == "" {
			return []byte("Could not find service \"com.backupwithfriends.bwfd\" in domain for system"), errors.New("exit status 113")
		}
		return []byte(f.state), nil
	}
	return nil, nil
}

func launchdUnit(f *fakeLaunchctl, euid int) *ServiceUnit {
	u := NewServiceUnit(launchdService{label: SystemDaemonLabel, euid: func() int { return euid }, run: f.run}, "")
	u.poll, u.wait = time.Millisecond, time.Second
	return u
}

// TestLaunchdServiceUnit: Stop and Start through the administrator
// prompt (osascript), the command lines, a cancelled prompt, and a start
// that fails at once (contracts §35.9).
func TestLaunchdServiceUnit(t *testing.T) {
	f := &fakeLaunchctl{state: printRunning, onStart: printRunning}
	u := launchdUnit(f, 501)
	if err := u.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := u.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`/usr/bin/osascript -e do shell script "/bin/launchctl kill 15 system/com.backupwithfriends.bwfd" with administrator privileges`,
		"/bin/launchctl print system/com.backupwithfriends.bwfd",
		`/usr/bin/osascript -e do shell script "/bin/launchctl kickstart system/com.backupwithfriends.bwfd" with administrator privileges`,
		"/bin/launchctl print system/com.backupwithfriends.bwfd",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}

	// A start that fails at once (exit 3: the other role's data).
	f = &fakeLaunchctl{state: printStopped, onStart: printFailing}
	err := launchdUnit(f, 501).Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "status 3") {
		t.Errorf("failing start: %v", err)
	}
	fl, err := launchdUnit(f, 501).Failure(context.Background())
	if err != nil || !fl.Fatal {
		t.Errorf("failure: %+v %v", fl, err)
	}

	// The prompt cancelled.
	f = &fakeLaunchctl{state: printRunning, canceled: true}
	if err := launchdUnit(f, 501).Stop(context.Background()); err == nil || !strings.Contains(err.Error(), "administrator's password") {
		t.Errorf("cancelled: %v", err)
	}

	// As root: launchctl directly.
	f = &fakeLaunchctl{state: printStopped}
	if err := launchdUnit(f, 0).Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.calls[0] != "/bin/launchctl kill 15 system/com.backupwithfriends.bwfd" {
		t.Errorf("as root: %q", f.calls)
	}

	// Not loaded.
	f = &fakeLaunchctl{}
	if _, err := (launchdService{label: SystemDaemonLabel, euid: func() int { return 501 }, run: f.run}).Query(); err == nil || !strings.Contains(err.Error(), "not loaded") {
		t.Errorf("not loaded: %v", err)
	}
}
