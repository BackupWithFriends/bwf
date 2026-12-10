//go:build windows

package daemon

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// sioAFUnixGetPeerPID is SIO_AF_UNIX_GETPEERPID, _WSAIOR(IOC_VENDOR,
// 256): the process id of an AF_UNIX socket's peer.
const sioAFUnixGetPeerPID = 0x58000100

// serviceSID is the user SID of bwfd's own token: the service account.
var serviceSID = sync.OnceValues(func() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
})

// systemPeerAdmin decides a Windows caller (contracts §35.4): the peer's
// process id from the socket, the process opened at once and held during
// the check (so that its id cannot be reused meanwhile), its token's
// user and groups (tokenIsAdmin). Any failure is no. All of it is done
// at once, on the accept loop: the process id must be used while the
// connection is fresh.
func (d *Daemon) systemPeerAdmin(c net.Conn) func() bool {
	admin, err := windowsPeerAdmin(c)
	if err != nil {
		d.log.Debug("local API caller: cannot check its account; status only", "err", err)
	}
	return func() bool { return err == nil && admin }
}

// windowsPeerAdmin is systemPeerAdmin with its error.
func windowsPeerAdmin(c net.Conn) (bool, error) {
	svc, err := serviceSID()
	if err != nil {
		return false, fmt.Errorf("own account: %w", err)
	}
	pid, err := peerPID(c)
	if err != nil {
		return false, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false, fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return false, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer tok.Close()
	return tokenIsAdmin(windowsToken{tok}, svc), nil
}

// peerPID asks the socket for its peer's process id.
func peerPID(c net.Conn) (uint32, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid, n uint32
	var ioErr error
	if err := raw.Control(func(fd uintptr) {
		ioErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &n, nil, 0)
	}); err != nil {
		return 0, err
	}
	if ioErr != nil {
		return 0, fmt.Errorf("WSAIoctl(SIO_AF_UNIX_GETPEERPID): %w", ioErr)
	}
	if pid == 0 {
		return 0, errors.New("no peer process id")
	}
	return pid, nil
}

// windowsToken reads a real access token for tokenIsAdmin.
type windowsToken struct{ t windows.Token }

func (w windowsToken) User() (string, error) {
	u, err := w.t.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

func (w windowsToken) Groups() ([]tokenGroup, error) {
	gs, err := w.t.GetTokenGroups()
	if err != nil {
		return nil, err
	}
	var out []tokenGroup
	for _, g := range gs.AllGroups() {
		out = append(out, tokenGroup{SID: g.Sid.String(), Attributes: g.Attributes})
	}
	return out, nil
}
