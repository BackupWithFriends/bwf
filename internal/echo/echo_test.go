package echo

import (
	"net"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	nonce, err := RandomNonce()
	if err != nil {
		t.Fatal(err)
	}
	req := NewRequest(nonce)
	if len(req) != RequestSize {
		t.Fatalf("request len %d", len(req))
	}
	got, err := ParseRequest(req)
	if err != nil || got != nonce {
		t.Fatalf("ParseRequest: %v %v", got, err)
	}
	for _, s := range []string{"192.0.2.7:51820", "[2001:db8::1]:443"} {
		ap := netip.MustParseAddrPort(s)
		n, a, err := ParseResponse(NewResponse(nonce, ap))
		if err != nil || n != nonce || a != ap {
			t.Fatalf("%s: got %v %v %v", s, n, a, err)
		}
	}
	// v4-in-v6 is unmapped.
	mapped := netip.MustParseAddrPort("[::ffff:192.0.2.7]:9")
	resp := NewResponse(nonce, mapped)
	if resp[offFam] != 4 || len(resp) != 28 {
		t.Fatalf("mapped not unmapped: %x", resp)
	}
	if NewResponse(nonce, netip.AddrPort{}) != nil {
		t.Fatal("invalid addr should give nil")
	}
}

func TestMalformed(t *testing.T) {
	var nonce [NonceSize]byte
	good := NewRequest(nonce)
	mut := func(f func(b []byte) []byte) []byte { return f(append([]byte(nil), good...)) }

	reqs := map[string][]byte{
		"empty":       nil,
		"short":       good[:RequestSize-1],
		"unpadded":    good[:offNonce+NonceSize],
		"wrong magic": mut(func(b []byte) []byte { b[0] = 'X'; return b }),
		"wrong type":  mut(func(b []byte) []byte { b[offType] = TypeResponse; return b }),
	}
	for name, b := range reqs {
		if _, err := ParseRequest(b); err == nil {
			t.Errorf("request %s accepted", name)
		}
	}

	r4 := NewResponse(nonce, netip.MustParseAddrPort("192.0.2.1:1"))
	r6 := NewResponse(nonce, netip.MustParseAddrPort("[2001:db8::1]:1"))
	resps := map[string][]byte{
		"empty":       nil,
		"short hdr":   r4[:offIP-1],
		"trunc v4":    r4[:len(r4)-1],
		"trunc v6":    r6[:len(r6)-1],
		"trailing":    append(append([]byte(nil), r4...), 0),
		"bad family":  func() []byte { b := append([]byte(nil), r4...); b[offFam] = 5; return b }(),
		"family 0":    func() []byte { b := append([]byte(nil), r4...); b[offFam] = 0; return b }(),
		"wrong magic": func() []byte { b := append([]byte(nil), r4...); b[1] = 0; return b }(),
		"wrong type":  func() []byte { b := append([]byte(nil), r4...); b[offType] = TypeRequest; return b }(),
		"v6 as v4":    func() []byte { b := append([]byte(nil), r6...); b[offFam] = 4; return b }(),
	}
	for name, b := range resps {
		if _, _, err := ParseResponse(b); err == nil {
			t.Errorf("response %s accepted", name)
		}
	}
}

// Every accepted request yields a response no larger than the request.
func TestAmplification(t *testing.T) {
	var nonce [NonceSize]byte
	for _, size := range []int{RequestSize, RequestSize + 1, 100, 1400} {
		req := append(NewRequest(nonce), make([]byte, size-RequestSize)...)
		if _, err := ParseRequest(req); err != nil {
			continue
		}
		for _, a := range []string{"1.2.3.4:5", "[::1]:5", "[::ffff:1.2.3.4]:5"} {
			if r := NewResponse(nonce, netip.MustParseAddrPort(a)); len(r) > len(req) {
				t.Fatalf("amplified: %d > %d", len(r), len(req))
			}
		}
	}
}

func FuzzParse(f *testing.F) {
	var nonce [NonceSize]byte
	f.Add(NewRequest(nonce))
	f.Add(NewResponse(nonce, netip.MustParseAddrPort("192.0.2.1:80")))
	f.Add(NewResponse(nonce, netip.MustParseAddrPort("[2001:db8::1]:80")))
	f.Add([]byte{})
	f.Add(Magic[:])
	f.Fuzz(func(t *testing.T, b []byte) {
		if n, err := ParseRequest(b); err == nil {
			if len(b) < RequestSize {
				t.Fatal("short request accepted")
			}
			// Amplification property for accepted requests.
			if r := NewResponse(n, netip.MustParseAddrPort("[2001:db8::1]:1")); len(r) > len(b) {
				t.Fatal("amplification")
			}
		}
		if n, a, err := ParseResponse(b); err == nil {
			// Canonical re-encoding must reproduce the input.
			if string(NewResponse(n, a)) != string(b) {
				t.Fatalf("non-canonical accepted: %x", b)
			}
		}
	})
}

func testServer(t *testing.T, network, listen, dial string) {
	srv, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(netip.MustParseAddrPort(listen)))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", listen, err)
	}
	done := make(chan error, 1)
	go func() { done <- Serve(srv) }()

	cli, err := net.DialUDP(network, nil, srv.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	_ = cli.SetDeadline(time.Now().Add(3 * time.Second))

	// Garbage and short requests get no reply.
	cli.Write([]byte("junk"))
	var nonce [NonceSize]byte
	cli.Write(NewRequest(nonce)[:RequestSize-1])

	nonce, _ = RandomNonce()
	if _, err := cli.Write(NewRequest(nonce)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := cli.Read(buf) // first datagram must be the real response
	if err != nil {
		t.Fatal(err)
	}
	gotNonce, addr, err := ParseResponse(buf[:n])
	if err != nil || gotNonce != nonce {
		t.Fatalf("bad response: %v %v", err, gotNonce == nonce)
	}
	local := cli.LocalAddr().(*net.UDPAddr)
	if int(addr.Port()) != local.Port {
		t.Fatalf("port %d != local %d", addr.Port(), local.Port)
	}
	if !addr.Addr().IsLoopback() {
		t.Fatalf("addr %v not loopback", addr)
	}

	srv.Close()
	if err := <-done; err != nil {
		t.Fatalf("Serve returned %v", err)
	}
}

func TestServerIPv4(t *testing.T) { testServer(t, "udp4", "127.0.0.1:0", "") }
func TestServerIPv6(t *testing.T) { testServer(t, "udp6", "[::1]:0", "") }

// A server on the wildcard address answers from the address each request
// was sent to, not from whatever source the kernel would pick (reply.go).
// Linux routes all of 127.0.0.0/8 to lo, so 127.0.0.2 is a second local
// address whose answers would otherwise leave from 127.0.0.1; the client's
// connected socket drops datagrams from any other source, as a NAT or a
// stateful firewall would.
func TestServerAnswersFromRequestDestination(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs a second loopback address (Linux routes 127.0.0.0/8 to lo)")
	}
	pc, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := pc.(*net.UDPConn)
	done := make(chan error, 1)
	go func() { done <- Serve(srv) }()
	defer func() {
		srv.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	}()

	port := srv.LocalAddr().(*net.UDPAddr).Port
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	nonce, _ := RandomNonce()
	if _, err := c.Write(NewRequest(nonce)); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 512)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("no answer from 127.0.0.2 (answered from another address?): %v", err)
	}
	got, obs, err := ParseResponse(buf[:n])
	if err != nil || got != nonce || obs != c.LocalAddr().(*net.UDPAddr).AddrPort() {
		t.Fatalf("response %v %v %v", got, obs, err)
	}
}
