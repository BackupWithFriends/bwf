//go:build linux || darwin

package web

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"
)

// TestSamePeerAccountReal: a real loopback connection made by this test
// process is found in the kernel's table (Linux /proc, macOS pcblist64) with this process's uid, from
// the server's point of view (remote = the client's end).
func TestSamePeerAccountReal(t *testing.T) {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/proc/net/tcp"); err != nil {
			t.Skip("no /proc/net/tcp:", err)
		}
	}
	for _, network := range []string{"tcp4", "tcp6"} {
		addr := "127.0.0.1:0"
		if network == "tcp6" {
			addr = "[::1]:0"
		}
		ln, err := net.Listen(network, addr)
		if err != nil {
			t.Logf("%s: %v (skipped)", network, err)
			continue
		}
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		client, err := net.Dial(network, ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		server := <-accepted
		remote := netip.MustParseAddrPort(server.RemoteAddr().String())
		local := netip.MustParseAddrPort(server.LocalAddr().String())
		if err := samePeerAccount(remote, local, -1); err != nil {
			t.Errorf("%s: own connection refused: %v", network, err)
		}
		// The same connection seen by a server of another account (its
		// uid differs from the socket's owner) is refused.
		ownUID = func() int { return os.Getuid() + 1 }
		err = samePeerAccount(remote, local, -1)
		ownUID = os.Getuid
		if !errors.Is(err, errOtherAccount) {
			t.Errorf("%s: another account's connection: %v", network, err)
		}
		// A link bound to the requesting account: bwfd may run as a
		// service account of its own (ownUID differs), and the browser of
		// the account that asked is still accepted; another account's
		// is not.
		ownUID = func() int { return os.Getuid() + 1 }
		errSame := samePeerAccount(remote, local, os.Getuid())
		errOther := samePeerAccount(remote, local, os.Getuid()+2)
		ownUID = os.Getuid
		if errSame != nil {
			t.Errorf("%s: the requesting account's browser refused: %v", network, errSame)
		}
		if !errors.Is(errOther, errOtherAccount) {
			t.Errorf("%s: a link of another account was accepted: %v", network, errOther)
		}
		// A port nobody uses is not found: fail closed.
		other := netip.AddrPortFrom(remote.Addr(), remote.Port()+1)
		if err := samePeerAccount(other, local, -1); err == nil {
			t.Errorf("%s: a connection that does not exist was accepted", network)
		}
		client.Close()
		server.Close()
		ln.Close()
	}
}
