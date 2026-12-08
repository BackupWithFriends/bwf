package testnet

import (
	"fmt"
	"net"
	"net/netip"
	"testing"
)

// TestAddr: addresses are loopback, outside 127.0.0.0/16, distinct, held
// while the test runs (a second claim on the same address fails, as it
// would in another process) and free again after it.
func TestAddr(t *testing.T) {
	seen := map[string]bool{}
	var first string
	t.Run("claim", func(t *testing.T) {
		for range 50 {
			a := Addr(t)
			ip, err := netip.ParseAddr(a)
			if err != nil || !ip.Is4() || !ip.IsLoopback() || ip.As4()[1] < 100 {
				t.Fatalf("Addr = %q", a)
			}
			if seen[a] {
				t.Fatalf("Addr handed out %s twice", a)
			}
			seen[a] = true
			first = a
		}
		lock := net.JoinHostPort(first, fmt.Sprint(LockPort))
		if ln, err := net.Listen("tcp", lock); err == nil {
			ln.Close()
			t.Fatalf("%s could be claimed again while held", lock)
		}
		// The address itself is free for the test's own listeners.
		ln, err := net.Listen("tcp", net.JoinHostPort(first, "8431"))
		if err != nil {
			t.Fatalf("listen on a claimed address: %v", err)
		}
		ln.Close()
	})
	ln, err := net.Listen("tcp", net.JoinHostPort(first, fmt.Sprint(LockPort)))
	if err != nil {
		t.Fatalf("the claim on %s was not released when its test ended: %v", first, err)
	}
	ln.Close()
}
