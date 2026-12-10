// Command runas runs a program as another local account, for the CI job
// windows-service (contracts §35.10): a standard account made with "net
// user" uses the system install's bwf. It logs on with
// CreateProcessWithLogonW (no runas prompt, no password on a console),
// sends the program's output to a file the account may write, then
// prints that file and exits with the program's exit status.
//
//	runas -user NAME -password PASSWORD -dir DIR PROGRAM [ARG...]
//
// DIR is the program's working directory and holds the output file; the
// account must be able to write there. Exit status 125 when runas itself
// fails. Not part of bwf: built and run by the CI job only.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	advapi32                    = windows.NewLazySystemDLL("advapi32.dll")
	procCreateProcessWithLogonW = advapi32.NewProc("CreateProcessWithLogonW")
)

const logonWithProfile = 1 // LOGON_WITH_PROFILE

func main() {
	user := flag.String("user", "", "the local account")
	password := flag.String("password", "", "its password")
	dir := flag.String("dir", "", "working directory, which the account may write")
	flag.Parse()
	if *user == "" || *dir == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: runas -user NAME -password PASSWORD -dir DIR PROGRAM [ARG...]")
		os.Exit(125)
	}
	out := filepath.Join(*dir, fmt.Sprintf("runas-%d.txt", os.Getpid()))
	// cmd.exe redirects the output; /s keeps the outer quotes rule
	// simple: everything between the first and the last quote is the
	// command.
	var args []string
	for _, a := range flag.Args() {
		args = append(args, syscall.EscapeArg(a))
	}
	cmdline := fmt.Sprintf(`%s /d /s /c "%s > "%s" 2>&1"`,
		syscall.EscapeArg(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")), strings.Join(args, " "), out)
	code, err := run(*user, *password, *dir, cmdline)
	b, rerr := os.ReadFile(out)
	os.Stdout.Write(b)
	os.Remove(out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "runas:", err)
		os.Exit(125)
	}
	if rerr != nil {
		fmt.Fprintln(os.Stderr, "runas: no output:", rerr)
	}
	os.Exit(int(code))
}

// run starts cmdline as user (a local account) in dir, waits up to two
// minutes and returns its exit status.
func run(user, password, dir, cmdline string) (uint32, error) {
	u, err := windows.UTF16PtrFromString(user)
	if err != nil {
		return 0, err
	}
	dom, _ := windows.UTF16PtrFromString(".")
	p, err := windows.UTF16PtrFromString(password)
	if err != nil {
		return 0, err
	}
	c, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		return 0, err
	}
	d, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	r, _, e := procCreateProcessWithLogonW.Call(
		uintptr(unsafe.Pointer(u)), uintptr(unsafe.Pointer(dom)), uintptr(unsafe.Pointer(p)),
		logonWithProfile, 0, uintptr(unsafe.Pointer(c)), windows.CREATE_NO_WINDOW, 0,
		uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&si)), uintptr(unsafe.Pointer(&pi)))
	if r == 0 {
		return 0, fmt.Errorf("CreateProcessWithLogonW: %w", e)
	}
	defer windows.CloseHandle(pi.Process)
	defer windows.CloseHandle(pi.Thread)
	ev, err := windows.WaitForSingleObject(pi.Process, 120_000)
	if err != nil {
		return 0, err
	}
	if ev != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(pi.Process, 1)
		return 0, errors.New("the program did not exit within two minutes")
	}
	var code uint32
	if err := windows.GetExitCodeProcess(pi.Process, &code); err != nil {
		return 0, err
	}
	return code, nil
}
