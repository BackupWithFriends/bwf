package rendezvous

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/echo"
)

// newEchoServer starts a Server with echo on two random ports and the
// given echo rate limit.
func newEchoServer(t *testing.T, rate float64, burst int, now func() time.Time) *Server {
	t.Helper()
	srv, err := NewServer(Config{
		EchoAddrs:         []string{":0", ":0"},
		EchoRatePerSecond: rate,
		EchoRateBurst:     burst,
		RatePerSecond:     -1,
		Now:               now,
		Logger:            testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv
}

// loopbacks returns the loopback addresses to test: 127.0.0.1 always, ::1
// if this host has IPv6.
func loopbacks(t *testing.T) []netip.Addr {
	out := []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	if c, err := net.ListenPacket("udp6", "[::1]:0"); err == nil {
		c.Close()
		out = append(out, netip.MustParseAddr("::1"))
	} else {
		t.Logf("no IPv6 loopback, skipping ::1: %v", err)
	}
	return out
}

// probe sends one datagram from c to dst and returns the reply, or nil
// after the timeout.
func probe(t *testing.T, c *net.UDPConn, dst netip.AddrPort, req []byte, timeout time.Duration) []byte {
	t.Helper()
	if _, err := c.WriteToUDPAddrPort(req, dst); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	c.SetReadDeadline(time.Now().Add(timeout))
	n, from, err := c.ReadFromUDPAddrPort(buf)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if from.Addr().Unmap() != dst.Addr() || from.Port() != dst.Port() {
		t.Fatalf("reply from %v, want %v", from, dst)
	}
	return buf[:n]
}

func listenLoopback(t *testing.T, ip netip.Addr) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// TestEchoAddresses is the M1 "done when" check: the echo returns the
// correct observed address over IPv4 and IPv6, on both ports.
func TestEchoAddresses(t *testing.T) {
	srv := newEchoServer(t, -1, 0, nil)
	for _, ip := range []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")} {
		for i, port := range srv.EchoPorts() {
			t.Run(fmt.Sprintf("%v/port%d", ip, i+1), func(t *testing.T) {
				if ip.Is6() && len(loopbacks(t)) < 2 {
					t.Skip("no IPv6 loopback on this host")
				}
				c := listenLoopback(t, ip)
				self := c.LocalAddr().(*net.UDPAddr).AddrPort()
				nonce, err := echo.RandomNonce()
				if err != nil {
					t.Fatal(err)
				}
				req := echo.NewRequest(nonce)
				resp := probe(t, c, netip.AddrPortFrom(ip, port), req, 2*time.Second)
				if resp == nil {
					t.Fatal("no reply")
				}
				gotNonce, seen, err := echo.ParseResponse(resp)
				if err != nil || gotNonce != nonce {
					t.Fatalf("bad reply: %v", err)
				}
				if seen != self {
					t.Fatalf("seen as %v, want %v", seen, self)
				}
				// Anti-amplification: never larger than the request.
				if len(resp) > len(req) {
					t.Fatalf("response %d bytes > request %d", len(resp), len(req))
				}
				t.Logf("seen as %v (%d-byte reply to a %d-byte request)", seen, len(resp), len(req))
			})
		}
	}
}

// TestEchoAmplification checks that the server never answers with more
// bytes than it received: malformed, short and non-probe datagrams get no
// answer at all, and the largest response (IPv6) fits in the smallest
// valid request.
func TestEchoAmplification(t *testing.T) {
	if echo.MaxResponseSize > echo.RequestSize {
		t.Fatalf("MaxResponseSize %d > RequestSize %d", echo.MaxResponseSize, echo.RequestSize)
	}
	srv := newEchoServer(t, -1, 0, nil)
	var nonce [echo.NonceSize]byte
	good := echo.NewRequest(nonce)
	for _, ip := range loopbacks(t) {
		c := listenLoopback(t, ip)
		dst := netip.AddrPortFrom(ip, srv.EchoPorts()[0])
		for name, req := range map[string][]byte{
			"one byte":       {0x42},
			"unpadded":       good[:echo.RequestSize-1],
			"wireguard-like": {1, 0, 0, 0, 1, 2, 3, 4},
			"wrong type":     append([]byte{'B', 'W', 'F', 0xEC, echo.TypeResponse}, make([]byte, 40)...),
		} {
			if resp := probe(t, c, dst, req, 200*time.Millisecond); resp != nil {
				t.Errorf("%v %s: got a %d-byte reply", ip, name, len(resp))
			}
		}
		resp := probe(t, c, dst, good, 2*time.Second)
		if resp == nil || len(resp) > len(good) {
			t.Fatalf("%v: good request: reply %d bytes", ip, len(resp))
		}
	}
}

func TestEchoRateLimit(t *testing.T) {
	clock := newFakeClock() // frozen: no refill during the test
	srv := newEchoServer(t, 1, 3, clock.Now)
	c := listenLoopback(t, netip.MustParseAddr("127.0.0.1"))
	dst := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), srv.EchoPorts()[0])
	var nonce [echo.NonceSize]byte
	answered := 0
	for range 6 {
		if probe(t, c, dst, echo.NewRequest(nonce), 300*time.Millisecond) != nil {
			answered++
		}
	}
	if answered != 3 {
		t.Fatalf("%d of 6 requests answered with a burst of 3", answered)
	}
	// The second port shares the limiter: the client is still out of tokens.
	dst2 := netip.AddrPortFrom(dst.Addr(), srv.EchoPorts()[1])
	if probe(t, c, dst2, echo.NewRequest(nonce), 300*time.Millisecond) != nil {
		t.Fatal("other port answered an over-limit client")
	}
	clock.Advance(time.Second)
	if probe(t, c, dst, echo.NewRequest(nonce), 2*time.Second) == nil {
		t.Fatal("no answer after refill")
	}
	if srv.stats.udpRate.Load() < 4 {
		t.Fatalf("dropped count %d", srv.stats.udpRate.Load())
	}
}

func TestEchoClosed(t *testing.T) {
	srv := newEchoServer(t, -1, 0, nil)
	port := srv.EchoPorts()[0]
	srv.Close()
	// The port is free again.
	c, err := net.ListenPacket("udp4", net.JoinHostPort("", strconv.Itoa(int(port))))
	if err != nil {
		t.Fatalf("port still bound after Close: %v", err)
	}
	c.Close()
}
