// Package testnet hands out loopback addresses to tests, so that tests
// which run whole daemons on one host can run in parallel, and two test
// processes (two "go test" runs, two sessions) can run at the same time,
// without ever binding the same address and port.
//
// A daemon's restic forwarders listen on settings.forwarder_bind from
// port 8431 up, and a pairing's port is fixed in its state before the
// forwarder binds it. Two boxes on one address therefore collide: the
// second forwarder cannot listen (it retries every 30 s), and a test's
// restic can reach another box's forwarder. Giving every box an address
// of its own avoids that without changing any port.
//
// The address space is 127.100.0.0 to 127.254.255.255 (Linux routes all of
// 127.0.0.0/8 to the loopback interface). It never meets 127.0.0.x, where
// the product's defaults and port-0 listeners live. An address is claimed
// by listening on it at LockPort for as long as the test runs; every
// allocator, in every process, must bind that port before it hands the
// address out, so two holders never exist at once. The random choice from
// about ten million addresses keeps even a non-participating process from
// meeting one by chance.
//
// It is test support: only _test.go files import it.
package testnet

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"syscall"
	"testing"
)

// LockPort is the TCP port a claim holds on its address. It is far above
// the few forwarder ports a test box allocates from 8431, is not the web
// UI's 8420, and is below Linux's ephemeral range (32768 to 60999), so no
// forwarder, web UI or outgoing connection on a claimed address uses it.
const LockPort = 30999

// AliasPool is how many addresses, 127.100.0.1 and up, Addr tries where
// the random ones cannot be bound: macOS has only 127.0.0.1 on lo0 until
// aliases are added (scripts/ci-loopback.sh adds these, as CI does).
const AliasPool = 200

// Addr returns an IPv4 loopback address of t's own (127.a.b.c), held
// until t and its subtests end. Where the random addresses cannot be
// bound (only Linux routes all of 127.0.0.0/8 to loopback by default) it
// takes a free one of the alias pool, and skips t when none of those can
// be bound either.
func Addr(t testing.TB) string {
	t.Helper()
	var last error
	for range 200 {
		ip := fmt.Sprintf("127.%d.%d.%d", 100+rand.IntN(155), rand.IntN(256), 1+rand.IntN(254))
		ln, err := claim(ip)
		if err == nil {
			t.Cleanup(func() { ln.Close() })
			return ip
		}
		if errors.Is(err, syscall.EADDRNOTAVAIL) {
			return aliasAddr(t, ip, err)
		}
		last = err // in use: another test holds it; draw again
	}
	t.Fatalf("testnet: no free loopback address after 200 draws: %v", last)
	return ""
}

// claim listens on ip at LockPort.
func claim(ip string) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort(ip, fmt.Sprint(LockPort)))
}

// aliasAddr is Addr from the alias pool, in a random order. drawn and
// why are the random address that could not be bound, for the skip.
func aliasAddr(t testing.TB, drawn string, why error) string {
	t.Helper()
	usable := false
	for _, i := range rand.Perm(AliasPool) {
		ip := fmt.Sprintf("127.100.0.%d", i+1)
		ln, err := claim(ip)
		if err == nil {
			t.Cleanup(func() { ln.Close() })
			return ip
		}
		usable = usable || !errors.Is(err, syscall.EADDRNOTAVAIL)
	}
	if usable {
		t.Fatalf("testnet: every address of the alias pool is in use")
	}
	t.Skipf("loopback address %s is not usable here, nor the alias pool 127.100.0.1-%d (scripts/ci-loopback.sh adds it): %v", drawn, AliasPool, why)
	return ""
}

// Port returns a TCP port that is free on ip, an address from Addr, for a
// daemon the test starts. The listener that finds it is closed at once;
// as only t uses ip, no other test binds that address and port in the
// meantime. A fixed port such as the web UI's 8420 is not used: a process
// outside the tests (a bwfd on the same host) may hold it on every
// address.
func Port(t testing.TB, ip string) string {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatalf("testnet: no free port on %s: %v", ip, err)
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}
