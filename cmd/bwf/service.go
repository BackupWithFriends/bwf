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
	if len(pos) == 0 || pos[0] != "account" {
		return usagef("service: give account [NAME]")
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
		return errors.New("bwf service account is not built for Windows yet; change the bwfd service's account in services.msc (Log On)")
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
