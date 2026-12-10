package tray

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// SystemDaemonLabel is the macOS system install's LaunchDaemon
// (contracts §35.2.2).
const SystemDaemonLabel = "com.backupwithfriends.bwfd"

// SystemDaemonLog is where launchd writes its output (§35.2.2).
const SystemDaemonLog = "/Library/Logs/bwf/bwfd.log"

// NewLaunchdService is the ServiceControl of the LaunchDaemon label in
// launchd's system domain (contracts §35.9): "launchctl kill 15" to
// stop (bwfd ends with status 0, which KeepAlive does not restart) and
// "launchctl kickstart" to start. Both need root; the tray is not, so
// Control answers ErrAccessDenied and Elevated runs launchctl through
// osascript's administrator prompt.
func NewLaunchdService(label string) ServiceControl {
	return launchdService{label: label, euid: os.Geteuid, run: func(name string, args ...string) ([]byte, error) {
		return exec.Command(name, args...).CombinedOutput()
	}}
}

type launchdService struct {
	label string
	euid  func() int
	// run runs a program and returns its output (tests: a fake).
	run func(name string, args ...string) ([]byte, error)
}

const (
	launchctlPath = "/bin/launchctl"
	osascriptPath = "/usr/bin/osascript"
)

// args is launchctl's command line for a start or a stop.
func (l launchdService) args(start bool) []string {
	if start {
		return []string{"kickstart", "system/" + l.label}
	}
	return []string{"kill", "15", "system/" + l.label}
}

func (l launchdService) Control(start bool) error {
	if l.euid() != 0 {
		return ErrAccessDenied
	}
	if out, err := l.run(launchctlPath, l.args(start)...); err != nil {
		return fmt.Errorf("launchctl: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Elevated asks for an administrator's password (osascript's "with
// administrator privileges") and runs launchctl as root. It returns
// once launchctl has: the request has reached launchd.
func (l launchdService) Elevated(start bool) error {
	// The label is ours (letters, dots, '-'): no quoting is needed in
	// the shell command or the AppleScript string.
	script := `do shell script "` + launchctlPath + " " + strings.Join(l.args(start), " ") + `" with administrator privileges`
	out, err := l.run(osascriptPath, "-e", script)
	if err == nil {
		return nil
	}
	if bytes.Contains(out, []byte("-128")) { // "User canceled. (-128)"
		return errors.New("an administrator's password is needed")
	}
	return fmt.Errorf("launchctl: %v: %s", err, bytes.TrimSpace(out))
}

// ElevatedSync: Elevated returns after launchd has the request.
func (launchdService) ElevatedSync() bool { return true }

func (l launchdService) Query() (ServiceState, error) {
	out, err := l.run(launchctlPath, "print", "system/"+l.label)
	if err != nil {
		if bytes.Contains(out, []byte("Could not find service")) {
			return ServiceState{}, errors.New("the bwfd service is not loaded; an administrator can load it: sudo launchctl bootstrap system /Library/LaunchDaemons/" + l.label + ".plist")
		}
		return ServiceState{}, fmt.Errorf("launchctl print: %v: %s", err, bytes.TrimSpace(out))
	}
	return parseLaunchctlPrint(out), nil
}

// parseLaunchctlPrint reads the job's own "state" and "last exit code"
// lines (one tab in: nested blocks have their own "state" lines) from
// launchctl print. Running is "running"; a job that is not running is
// stopped, and so is one waiting to be started again after a failure
// (its last exit code is not 0: KeepAlive restarts it).
func parseLaunchctlPrint(out []byte) ServiceState {
	var state string
	code, exited := 0, false
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch k {
		case "state":
			if state == "" {
				state = v
			}
		case "last exit code":
			// "0", "3", "78: EX_CONFIG" or "(never exited)".
			n, _, _ := strings.Cut(v, ":")
			if c, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
				code, exited = c, true
			}
		}
	}
	switch {
	case state == "running":
		return ServiceState{Running: true}
	case state == "not running":
		return ServiceState{Stopped: true, ExitCode: uint32(code)}
	case exited && code != 0:
		return ServiceState{Stopped: true, ExitCode: uint32(code)}
	}
	return ServiceState{}
}
