//go:build linux

package web

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"
)

// TestSamePeerAccountReal: a real loopback connection made by this test
// process is found in the kernel's table with this process's uid, from
// the server's point of view (remote = the client's end).
func TestSamePeerAccountReal(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp:", err)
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
		if err := samePeerAccount(remote, local); err != nil {
			t.Errorf("%s: own connection refused: %v", network, err)
		}
		// The same connection seen by a server of another account (its
		// uid differs from the socket's owner) is refused.
		ownUID = func() int { return os.Getuid() + 1 }
		err = samePeerAccount(remote, local)
		ownUID = os.Getuid
		if !errors.Is(err, errOtherAccount) {
			t.Errorf("%s: another account's connection: %v", network, err)
		}
		// A port nobody uses is not found: fail closed.
		other := netip.AddrPortFrom(remote.Addr(), remote.Port()+1)
		if err := samePeerAccount(other, local); err == nil {
			t.Errorf("%s: a connection that does not exist was accepted", network)
		}
		client.Close()
		server.Close()
		ln.Close()
	}
}
