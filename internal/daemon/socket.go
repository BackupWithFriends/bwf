package daemon

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
)

// SocketGroup is the group that may open the local API socket (bwfd
// --socket-group, contracts §27.4.1): the socket is mode 0660 with this
// group. Name is only for messages and the log.
type SocketGroup struct {
	Name string // as given: a name, or the numeric id
	GID  int
}

// socketModeText is the start log's description of the socket's mode.
func socketModeText(g *SocketGroup) string {
	if g == nil {
		return "mode 0600"
	}
	return "mode 0660, group " + g.Name
}

// socketModeTextFor is socketModeText, for a system install when system
// is set (listenSocketFor).
func socketModeTextFor(g *SocketGroup, system bool) string {
	if system {
		switch runtime.GOOS {
		case "windows":
			return "system install: any signed-in account may connect; administrators may change things"
		case "darwin":
			return "system install: mode 0666; administrators may change things"
		}
	}
	return socketModeText(g)
}

// tempSocketDirPrefix and tempSocketDirRandom make the name of the
// private directory the socket is made in: "." and 6 random characters
// from tempSocketDirChars (30 bits; made with os.Mkdir, a new name on a
// collision).
const (
	tempSocketDirPrefix = "."
	tempSocketDirRandom = 6
	tempSocketDirChars  = "abcdefghijklmnopqrstuvwxyz234567"
)

// tempSocketName is the socket's name inside that directory.
const tempSocketName = "s"

// tempSocketPathLen is the length of the temporary path listenSocket uses
// for path: DIR/.XXXXXX/s, as long as DIR/bwfd.sock, so the default
// socket name never needs more room than its final path.
func tempSocketPathLen(path string) int {
	return len(filepath.Dir(path)) + 1 + len(tempSocketDirPrefix) + tempSocketDirRandom + 1 + len(tempSocketName)
}

// socketPathLen is the longest path listenSocket binds for path: the
// temporary path or path itself, whichever is longer. On Windows the
// socket is made at path directly.
func socketPathLen(path string) int {
	if runtime.GOOS == "windows" {
		return len(path)
	}
	return max(len(path), tempSocketPathLen(path))
}

// mkTempSocketDir makes a new private (0700) directory with a short
// random name in dir.
func mkTempSocketDir(dir string) (string, error) {
	var b [tempSocketDirRandom]byte
	for range 100 {
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		for i := range b {
			b[i] = tempSocketDirChars[int(b[i])%len(tempSocketDirChars)]
		}
		p := filepath.Join(dir, tempSocketDirPrefix+string(b[:]))
		err := os.Mkdir(p, 0o700)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("no free temporary name")
}

// listenSocket listens on the unix socket at path and gives it its final
// mode before anyone can reach it: 0600 for bwfd's own account, or 0660
// with group g (contracts §27.4.1).
//
// The requirement is that no process other than the final owner and
// group can ever connect, also in the moment between listen and chmod,
// whatever the umask and the socket's directory. So the socket is made
// inside a new private directory (mode 0700, a fresh short name,
// mkTempSocketDir) in the socket's directory, then given its group (only when the
// new file's group is not already g: under the box unit's Group= it
// already is, so no chown call is made), then its mode, then renamed to
// path. Nobody but bwfd's account can enter the private directory, and
// the final name never exists with another mode. The listener's own
// unlink at close is turned off (the file moved); the caller removes
// path at shutdown. Any failure closes the listener and removes the
// temporary directory and socket.
//
// This departs from the contract's technique in one detail: the contract
// names a random socket name directly in the socket's directory, which a
// process that may list that directory could connect to between listen
// and chmod when the umask is lax; a private directory closes that gap.
//
// On Windows the socket is made at path directly: chmod does not apply
// there, the directory's ACL protects it, and --socket-group is refused
// at start.
func listenSocket(path string, g *SocketGroup) (net.Listener, error) {
	return listenSocketFor(path, g, false)
}

// listenSocketFor is listenSocket, for a system install when system is
// set (contracts §35.5): on Windows the socket file then gets its own
// DACL, which lets Authenticated Users connect (a failure stops the
// start); on macOS its mode is 0666 (systemSocketMode). Elsewhere a
// system install changes nothing.
func listenSocketFor(path string, g *SocketGroup, system bool) (net.Listener, error) {
	if runtime.GOOS == "windows" {
		ln, err := net.Listen("unix", path)
		if err != nil {
			return nil, fmt.Errorf("cannot listen on the socket %s: %w", path, err)
		}
		if system {
			if err := protectSocket(path); err != nil {
				ln.Close()
				return nil, fmt.Errorf("cannot protect the socket %s: %w", path, err)
			}
		}
		return ln, nil
	}
	tmpDir, err := mkTempSocketDir(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("cannot listen on the socket %s: %w", path, err)
	}
	tmp := filepath.Join(tmpDir, tempSocketName)
	ln, err := net.Listen("unix", tmp)
	if err != nil {
		os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("cannot listen on the socket %s: %w", path, err)
	}
	// The file will be renamed: closing must not unlink the final name
	// (shutdown removes it) or a name that no longer exists.
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	fail := func(err error) (net.Listener, error) {
		ln.Close()
		os.RemoveAll(tmpDir)
		return nil, err
	}
	mode := os.FileMode(0o600)
	if system {
		mode = systemSocketMode
	}
	if g != nil {
		mode = 0o660
		fi, err := os.Lstat(tmp)
		if err != nil {
			return fail(fmt.Errorf("cannot give the socket to group %s: %v", g.Name, err))
		}
		if gid, ok := fileGID(fi); !ok || gid != g.GID {
			if err := os.Lchown(tmp, -1, g.GID); err != nil {
				return fail(fmt.Errorf("cannot give the socket to group %s: %v: is bwfd a member of that group?", g.Name, cause(err)))
			}
		}
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return fail(fmt.Errorf("cannot set the socket %s to mode %#o: %w", path, mode, err))
	}
	if err := os.Rename(tmp, path); err != nil {
		return fail(fmt.Errorf("cannot listen on the socket %s: %w", path, err))
	}
	// An error leaves only an empty private directory behind; the socket
	// works, so it is not a reason to fail.
	_ = os.Remove(tmpDir)
	return ln, nil
}

// cause is the error under an *os.PathError (which repeats the
// temporary path), or err itself.
func cause(err error) error {
	if u := errors.Unwrap(err); u != nil {
		return u
	}
	return err
}
