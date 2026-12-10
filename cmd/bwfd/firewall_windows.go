//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// runNetsh runs System32\netsh.exe with args joined by spaces as its
// command line, exactly: Go's own quoting would turn name="bwf (bwfd)"
// into "name=\"bwf (bwfd)\"", which netsh does not read as a name.
func runNetsh(args []string) ([]byte, error) {
	netsh := filepath.Join(os.Getenv("SystemRoot"), "System32", "netsh.exe")
	cmd := exec.Command(netsh)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: strings.Join(args, " "), HideWindow: true}
	return cmd.CombinedOutput()
}
