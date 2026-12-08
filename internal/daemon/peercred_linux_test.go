//go:build linux

package daemon

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestSocketPeerUID: the local API learns the account of the process at
// the other end of its socket (here this test process).
func TestSocketPeerUID(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := <-accepted
	defer server.Close()
	if got := socketPeerUID(server); got != os.Getuid() {
		t.Fatalf("socketPeerUID = %d, want %d", got, os.Getuid())
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	c, err := net.Dial("tcp", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := socketPeerUID(c); got != -1 {
		t.Fatalf("socketPeerUID(TCP) = %d, want -1", got)
	}
}
