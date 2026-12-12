package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/launchd"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// svcHost is what bwf service account needs of the system (contracts
// §35.3); tests replace it.
type svcHost struct {
	goos string
	euid func() int
	// lookupUID is the user id of an account (on macOS through id(1):
	// os/user without cgo does not see Directory Services' accounts).
	lookupUID func(name string) (int, error)
	// launchctl runs /bin/launchctl with args and returns its output.
	launchctl func(args ...string) ([]byte, error)
	// The files and directories it changes.
	plist, runDirPlist, dataDir, logDir, runDir string
	// adminGID is the log directory's group (admin).
	adminGID int
	// wait is how long it waits for the old daemon to go after bootout.
	wait time.Duration
	// win is the Windows service manager (nil elsewhere).
	win *winOps
}

// winOps is what bwf service account needs of Windows (service_windows.go);
// tests replace it.
type winOps struct {
	// installed reports whether the bwfd service exists.
	installed func() bool
	// elevated reports whether bwf runs elevated.
	elevated func() bool
	// account is the service's account as the service manager has it
	// ("LocalSystem", "NT SERVICE\bwfd").
	account func() (string, error)
	// sid is an account's SID ("S-1-5-18" for LocalSystem).
	sid func(name string) (string, error)
	// state is the service's state: "running", "stopped", "starting",
	// "stopping" or "paused".
	state func() (string, error)
	// stop stops the service and waits until it has stopped; start starts
	// it and waits until it runs or has stopped again (an error then).
	stop, start func() error
	// setAccount sets the service's account (no password).
	setAccount func(name string) error
	// setDACL sets a directory's DACL from SDDL, protected, for it and
	// what it holds.
	setDACL func(path, sddl string) error
}

// Windows accounts (contracts §35.3): bwf service account sets only
// LocalSystem. The virtual account is recognised so that bwfd can be
// moved back from it: as it, bwfd could tell no administrator from
// another account (measured) and read no other account's folders.
const (
	winLocalSystem    = "LocalSystem"
	winVirtualAccount = `NT SERVICE\bwfd`
)

// winAccountName is name as the service manager writes it, or "".
func winAccountName(name string) string {
	switch strings.ToLower(name) {
	case "localsystem", `nt authority\system`, "system":
		return winLocalSystem
	case strings.ToLower(winVirtualAccount):
		return winVirtualAccount
	}
	return ""
}

// thisSvcHost is the system bwf runs on.
func thisSvcHost() *svcHost {
	data, _ := localapi.SystemDataDir()
	return &svcHost{
		goos: runtime.GOOS,
		euid: os.Geteuid,
		lookupUID: func(name string) (int, error) {
			out, err := exec.Command("/usr/bin/id", "-u", name).Output()
			if err != nil {
				return 0, fmt.Errorf("no account %q on this computer", name)
			}
			return strconv.Atoi(strings.TrimSpace(string(out)))
		},
		launchctl: func(args ...string) ([]byte, error) {
			return exec.Command("/bin/launchctl", args...).CombinedOutput()
		},
		win:   newWinOps(),
		plist: launchd.PlistPath, runDirPlist: launchd.RunDirPlistPath,
		dataDir: data, logDir: launchd.LogDir, runDir: launchd.RunDir,
		adminGID: launchd.AdminGID,
		wait:     60 * time.Second,
	}
}

// service is "bwf service account [NAME]" (contracts §35.3): the account
// a system install's bwfd runs as. It talks to the service manager and
// changes files, not to bwfd. macOS only for now.
func (c *cli) service(g globals, args []string) error {
	flags := c.newFlagSet("service", &g)
	pos, err := parseArgs(flags, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 && pos[0] == "role" {
		return c.serviceRole(g, pos[1:])
	}
	if len(pos) == 0 || pos[0] != "account" {
		return usagef("service: give account [NAME] or role [client]")
	}
	if len(pos) > 2 {
		// The account's name only: a password is never an argument.
		return usagef("service account takes one account name and nothing else")
	}
	h := c.svc
	if h == nil {
		h = thisSvcHost()
	}
	switch h.goos {
	case "darwin":
	case "windows":
		return h.windowsAccount(c, pos[1:])
	default:
		return usagef("service account is for a system install on Windows and macOS; on Linux, set User= in the bwfd.service unit")
	}
	cur, err := os.ReadFile(h.plist)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("bwf is not installed for all users on this Mac (no %s)", h.plist)
	}
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		fmt.Fprintln(c.out, launchd.Account(string(cur)))
		return nil
	}
	name := pos[1]
	if !launchd.ValidAccount(name) {
		return usagef("%q is not an account name", name)
	}
	if h.euid() != 0 {
		return fmt.Errorf("run it with sudo: sudo bwf service account %s", name)
	}
	uid, err := h.lookupUID(name)
	if err != nil {
		return err
	}
	return h.setAccount(c, name, uid)
}

// setAccount runs the daemon as name (uid): the files first, then
// launchd (contracts §35.3).
func (h *svcHost) setAccount(c *cli, name string, uid int) error {
	// 1. Stop the daemon, so that nothing writes while the owner changes.
	h.launchctl("bootout", "system/"+launchd.Label)
	for end := time.Now().Add(h.wait); ; time.Sleep(250 * time.Millisecond) {
		if _, err := h.launchctl("print", "system/"+launchd.Label); err != nil {
			break // gone
		}
		if time.Now().After(end) {
			return errors.New("bwfd did not stop; try again, or: sudo launchctl bootout system/" + launchd.Label)
		}
	}
	// 2. The data directory, all of it, 0700 (§35.5).
	if err := os.MkdirAll(h.dataDir, 0o700); err != nil {
		return err
	}
	if err := chownTree(h.dataDir, uid, -1); err != nil {
		return err
	}
	if err := os.Chmod(h.dataDir, 0o700); err != nil {
		return err
	}
	// 3. The logs: the directory 0750 with group admin, so that bwfd can
	// rotate its log there and administrators read it.
	if err := os.MkdirAll(h.logDir, 0o750); err != nil {
		return err
	}
	if err := chownTree(h.logDir, uid, h.adminGID); err != nil {
		return err
	}
	if err := os.Chmod(h.logDir, 0o750); err != nil {
		return err
	}
	// 4. The socket's directory, cleared at boot: an account other than
	// root cannot make it in /var/run, so a LaunchDaemon of its own makes
	// it at boot; now it is made here.
	if err := os.MkdirAll(h.runDir, 0o755); err != nil {
		return err
	}
	if err := os.Lchown(h.runDir, uid, -1); err != nil {
		return err
	}
	if err := os.Chmod(h.runDir, 0o755); err != nil {
		return err
	}
	if name == "root" {
		if err := os.Remove(h.runDirPlist); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if err := writeRootFile(h.runDirPlist, launchd.RunDirPlist(name)); err != nil {
		return err
	}
	// 5. The daemon's property list, then launchd.
	if err := writeRootFile(h.plist, launchd.DaemonPlist(name)); err != nil {
		return err
	}
	var out []byte
	var err error
	for range 5 {
		// launchd may still be letting go of the old job ("5:
		// Input/output error"): try again for a few seconds.
		if out, err = h.launchctl("bootstrap", "system", h.plist); err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, bytes.TrimSpace(out))
	}
	fmt.Fprintf(c.out, "bwfd now runs as %s. What it cannot read is listed by bwf doctor and in each backup's warnings.\n", name)
	return nil
}

// chownTree gives dir and everything in it to uid (and gid, unless -1);
// links themselves, not what they point to.
func chownTree(dir string, uid, gid int) error {
	return filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}

// writeRootFile writes a LaunchDaemon's property list as launchd wants
// it: mode 0644, owned by root:wheel (the files bwf service account
// writes are root's, as it runs with sudo), replaced in one step.
func writeRootFile(path, content string) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// windowsAccount is bwf service account on Windows (contracts §35.3): it
// prints the account, or moves bwfd back to LocalSystem from another
// account (set in services.msc or by an earlier bwf). bwfd sets its data
// directory's DACL at each start and
// cannot start when that fails, so the new account gets full control of
// the directory before it runs bwfd; any step that fails puts the old
// account and DACL back and starts bwfd again.
func (h *svcHost) windowsAccount(c *cli, args []string) error {
	w := h.win
	if w == nil || !w.installed() {
		return errors.New("bwf is not installed for all users on this computer (no bwfd service)")
	}
	cur, err := w.account()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		fmt.Fprintln(c.out, cur)
		return nil
	}
	name := winAccountName(args[0])
	if name != winLocalSystem {
		return usagef("on Windows bwfd runs as %s only: as another account it cannot tell administrators from other accounts (so bwf could only show the status) or read other accounts' folders", winLocalSystem)
	}
	if !w.elevated() {
		return fmt.Errorf("run it as an administrator (a terminal started with \"Run as administrator\"): bwf service account %q", name)
	}
	if winAccountName(cur) == name {
		fmt.Fprintf(c.out, "bwfd already runs as %s.\n", name)
		return nil
	}
	newSID, err := w.sid(name)
	if err != nil {
		return fmt.Errorf("the account %s: %w", name, err)
	}
	oldSID, err := w.sid(cur)
	if err != nil {
		return fmt.Errorf("the account %s: %w", cur, err)
	}
	if err := w.stop(); err != nil {
		return fmt.Errorf("stopping bwfd: %w", err)
	}
	// undo puts the old account and DACL back and starts bwfd; it returns
	// what failed, with what undo itself could not do.
	undo := func(step string, cause error) error {
		msg := fmt.Sprintf("%s: %v; bwfd is left on %s", step, cause, cur)
		if err := w.setAccount(cur); err != nil {
			msg += fmt.Sprintf(" (setting the account back failed too: %v)", err)
		}
		if err := w.setDACL(h.dataDir, localapi.DataDirSDDL(oldSID)); err != nil {
			msg += fmt.Sprintf(" (setting the folder's permissions back failed too: %v)", err)
		}
		if err := w.start(); err != nil {
			msg += fmt.Sprintf(" (starting it failed too: %v; start it with: sc start bwfd)", err)
		}
		return errors.New(msg)
	}
	if err := w.setDACL(h.dataDir, localapi.DataDirSDDL(newSID)); err != nil {
		return undo("giving "+name+" the data folder "+h.dataDir, err)
	}
	if err := w.setAccount(name); err != nil {
		return undo("setting the account", err)
	}
	if err := w.start(); err != nil {
		return undo("starting bwfd as "+name, err)
	}
	fmt.Fprintf(c.out, "bwfd now runs as %s.\n", name)
	return nil
}

// serviceRole is bwf service role [client] (contracts §35.7): without an
// argument it prints this computer's role, and whether it may still
// become a client; with client it makes an empty server of a system
// install a client (POST /v1/role), and bwfd restarts as one.
func (c *cli) serviceRole(g globals, args []string) error {
	if len(args) > 1 {
		return usagef("service role takes one word: client")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	if len(args) == 0 {
		st, err := c.api.Status(cx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, roleWord(st.Role))
		if st.RoleChoice {
			fmt.Fprintln(c.out, "This server is empty and can still become a client: bwf service role client")
		}
		return nil
	}
	var role string
	switch strings.ToLower(args[0]) {
	case "client", "device":
		role = "device"
	case "server", "box":
		role = "box"
	default:
		return usagef("service role: give client (or server), not %q", args[0])
	}
	r, err := c.api.SetRole(cx, role)
	if err != nil {
		return err
	}
	if !r.Restarting {
		fmt.Fprintf(c.out, "This computer is already a %s.\n", roleWord(r.Role))
		return nil
	}
	fmt.Fprintln(c.out, "This computer is now a client: bwfd is starting again as one.")
	fmt.Fprintln(c.out, `In a few seconds, connect it to your server: on the server's web page open Clients and "Add a client" (or run bwf client add NAME there) for a code, then run bwf connect CODE here.`)
	return nil
}

// roleWord is the people's word for a local API role.
func roleWord(role string) string {
	if role == "device" {
		return "client"
	}
	return "server"
}
