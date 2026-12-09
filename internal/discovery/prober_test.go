package discovery

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/backupwithfriends/bwf/internal/echo"
	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// ---- A real bind and a real echo server on loopback

// openBind opens a SharedBind on a random port and runs its receive funcs,
// as wireguard-go would. Non-probe packets are discarded.
func openBind(t *testing.T) *tunnel.SharedBind {
	t.Helper()
	b := tunnel.NewSharedBind()
	fns, _, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bufs := [][]byte{make([]byte, 2048)}
			sizes := []int{0}
			eps := make([]conn.Endpoint, 1)
			for {
				if _, err := fn(bufs, sizes, eps); err != nil {
					return
				}
			}
		}()
	}
	t.Cleanup(func() {
		b.Close()
		wg.Wait()
	})
	return b
}

// startEcho runs an echo server on network ("udp4" or "udp6") loopback. If
// drop is set, it drops the first request it receives.
func startEcho(t *testing.T, network string, drop bool) netip.AddrPort {
	t.Helper()
	host := "127.0.0.1"
	if network == "udp6" {
		host = "::1"
	}
	pc, err := net.ListenPacket(network, net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("cannot listen on %s loopback: %v", network, err)
	}
	c := pc.(*net.UDPConn)
	var dropped atomic.Bool
	srv := &echo.Server{Allow: func(netip.Addr) bool {
		if drop && dropped.CompareAndSwap(false, true) {
			return false
		}
		return true
	}}
	go srv.Serve(c)
	t.Cleanup(func() { c.Close() })
	return c.LocalAddr().(*net.UDPAddr).AddrPort()
}

func TestProbeRealEcho(t *testing.T) {
	for _, network := range []string{"udp4", "udp6"} {
		t.Run(network, func(t *testing.T) {
			srv := startEcho(t, network, false)
			b := openBind(t)
			p := NewProber(b, nil)
			defer p.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			got, err := p.Probe(ctx, srv)
			if err != nil {
				t.Fatal(err)
			}
			want := netip.AddrPortFrom(srv.Addr(), b.LocalPort())
			if got != want {
				t.Fatalf("observed %v, want %v", got, want)
			}
		})
	}
}

func TestProbeRetransmits(t *testing.T) {
	srv := startEcho(t, "udp4", true) // the first request is dropped
	b := openBind(t)
	p := NewProber(b, nil)
	defer p.Close()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := p.Probe(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 200*time.Millisecond {
		t.Fatalf("answered after %v; the first request should have been dropped", el)
	}
}

func TestClassifyLoopbackStable(t *testing.T) {
	s1 := startEcho(t, "udp4", false)
	s2 := startEcho(t, "udp4", false)
	b := openBind(t)
	p := NewProber(b, nil)
	defer p.Close()
	r := Classify(context.Background(), p, EchoServers{V4: []netip.AddrPort{s1, s2}})
	if !r.IPv4.Available || r.IPv4.Mapping != MappingStable {
		t.Fatalf("IPv4 = %+v, want available and stable", r.IPv4)
	}
	if !r.IPv4.Direct || r.IPv4Kind() != IPv4Public {
		t.Fatalf("loopback should be direct (no NAT): %+v, kind %s", r.IPv4, r.IPv4Kind())
	}
	if r.IPv6.Probed || r.IPv6.Available || r.IPv6.Mapping != MappingUnknown {
		t.Fatalf("IPv6 = %+v, want not probed", r.IPv6)
	}
	// Loopback is never published, but it is reported.
	if c := r.ObservedCandidates(); len(c) != 0 {
		t.Fatalf("ObservedCandidates = %v, want none for loopback", c)
	}
	if c := r.AllObserved(); len(c) != 1 || c[0].Port() != b.LocalPort() {
		t.Fatalf("AllObserved = %v", c)
	}
}

// ---- A fake bind that answers in-process

// fakeBind answers every probe through the handler. answer decides the
// observed address and the source the answer appears to come from; ok
// false means no answer.
type fakeBind struct {
	mu      sync.Mutex
	handler tunnel.ProbeHandler
	answer  func(dst netip.AddrPort, nonce [echo.NonceSize]byte) (src, observed netip.AddrPort, n [echo.NonceSize]byte, ok bool)
	sent    atomic.Int32
	sendErr error
}

func (f *fakeBind) SetProbeHandler(h tunnel.ProbeHandler) {
	f.mu.Lock()
	f.handler = h
	f.mu.Unlock()
}

func (f *fakeBind) LocalPort() uint16 { return 41820 }

func (f *fakeBind) SendProbe(dst netip.AddrPort, payload []byte) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent.Add(1)
	nonce, err := echo.ParseRequest(payload)
	if err != nil {
		return err
	}
	if f.answer == nil {
		return nil
	}
	src, obs, n, ok := f.answer(dst, nonce)
	if !ok {
		return nil
	}
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		go h(src, echo.NewResponse(n, obs)) // as from the receive goroutine
	}
	return nil
}

func fastSchedule(t *testing.T) {
	old, oldTimeout := retransmitSchedule, probeTimeout
	retransmitSchedule = []time.Duration{0, 20 * time.Millisecond, 40 * time.Millisecond}
	probeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { retransmitSchedule, probeTimeout = old, oldTimeout })
}

var (
	srvA = netip.MustParseAddrPort("192.0.2.1:41821")
	srvB = netip.MustParseAddrPort("192.0.2.1:41822")
	obsX = netip.MustParseAddrPort("198.51.100.7:50000")
)

func TestProbeRejectsWrongSourceAndNonce(t *testing.T) {
	fastSchedule(t)
	cases := []struct {
		name   string
		answer func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool)
		ok     bool
	}{
		{"right", func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			return dst, obsX, n, true
		}, true},
		{"mapped source is the same server", func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			return netip.AddrPortFrom(netip.AddrFrom16(dst.Addr().As16()), dst.Port()), obsX, n, true
		}, true},
		{"right nonce, other port of the same host", func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			return netip.AddrPortFrom(dst.Addr(), dst.Port()+1), obsX, n, true
		}, false},
		{"right nonce, spoofed host", func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			return netip.MustParseAddrPort("203.0.113.66:41821"), obsX, n, true
		}, false},
		{"wrong nonce", func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			n[0] ^= 1
			return dst, obsX, n, true
		}, false},
		{"other family observed", func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			return dst, netip.MustParseAddrPort("[2001:db8::1]:5"), n, true
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeBind{answer: tc.answer}
			p := newProber(f, nil)
			defer p.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			got, err := p.Probe(ctx, srvA)
			if tc.ok {
				if err != nil || got != obsX {
					t.Fatalf("Probe = %v, %v; want %v", got, err, obsX)
				}
				return
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Probe = %v, %v; want a timeout (answer must be ignored)", got, err)
			}
			if n := f.sent.Load(); n != int32(len(retransmitSchedule)) {
				t.Fatalf("sent %d requests, want %d", n, len(retransmitSchedule))
			}
		})
	}
}

func TestProbeIgnoresRequests(t *testing.T) {
	// A box is not an echo server: a request arriving at the handler is
	// dropped, never answered and never mistaken for an answer.
	f := &fakeBind{}
	p := newProber(f, nil)
	defer p.Close()
	n, _ := echo.RandomNonce()
	p.handle(srvA, echo.NewRequest(n))
	if f.sent.Load() != 0 {
		t.Fatal("the handler answered a request")
	}
}

func TestProbeLimitAndClose(t *testing.T) {
	f := &fakeBind{} // never answers
	p := newProber(f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errs := make(chan error, MaxOutstanding)
	for range MaxOutstanding {
		go func() {
			_, err := p.Probe(ctx, srvA)
			errs <- err
		}()
	}
	// Wait until all are registered.
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.mu.Lock()
		n := len(p.waiters)
		p.mu.Unlock()
		if n == MaxOutstanding {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d probes registered", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := p.Probe(ctx, srvA); !errors.Is(err, ErrTooManyProbes) {
		t.Fatalf("probe 65 = %v, want ErrTooManyProbes", err)
	}
	p.Close()
	for range MaxOutstanding {
		if err := <-errs; !errors.Is(err, net.ErrClosed) {
			t.Fatalf("waiting probe after Close = %v, want net.ErrClosed", err)
		}
	}
	if _, err := p.Probe(ctx, srvA); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("probe after Close = %v", err)
	}
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		t.Fatal("Close did not detach the probe handler")
	}
}

func TestProbeFirstSendFails(t *testing.T) {
	f := &fakeBind{sendErr: errors.New("no IPv6 socket")}
	p := newProber(f, nil)
	defer p.Close()
	start := time.Now()
	if _, err := p.Probe(context.Background(), srvA); err == nil || time.Since(start) > time.Second {
		t.Fatalf("Probe = %v after %v; want an immediate error", err, time.Since(start))
	}
}

func TestClassifyMapping(t *testing.T) {
	fastSchedule(t)
	old := localAddrs
	t.Cleanup(func() { localAddrs = old })
	localAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("10.0.0.2")} }

	type obsFn func(dst netip.AddrPort) (netip.AddrPort, bool)
	run := func(fn obsFn, servers EchoServers) Report {
		f := &fakeBind{answer: func(dst netip.AddrPort, n [echo.NonceSize]byte) (netip.AddrPort, netip.AddrPort, [echo.NonceSize]byte, bool) {
			o, ok := fn(dst)
			return dst, o, n, ok
		}}
		p := newProber(f, nil)
		defer p.Close()
		return Classify(context.Background(), p, servers)
	}
	v4 := EchoServers{V4: []netip.AddrPort{srvA, srvB}}

	// Same answer from both ports: stable, an ordinary NAT.
	r := run(func(netip.AddrPort) (netip.AddrPort, bool) { return obsX, true }, v4)
	if r.IPv4.Mapping != MappingStable || r.IPv4Kind() != IPv4Ordinary || r.IPv4.Direct {
		t.Fatalf("stable: %+v kind %s", r.IPv4, r.IPv4Kind())
	}
	// A different port per destination: varies, restrictive.
	r = run(func(dst netip.AddrPort) (netip.AddrPort, bool) {
		return netip.AddrPortFrom(obsX.Addr(), dst.Port()+10000), true
	}, v4)
	if r.IPv4.Mapping != MappingVaries || r.IPv4Kind() != IPv4Restrictive {
		t.Fatalf("varies: %+v kind %s", r.IPv4, r.IPv4Kind())
	}
	if c := r.ObservedCandidates(); len(c) != 2 {
		t.Fatalf("varies: ObservedCandidates = %v, want both", c)
	}
	// Only one port answers: available, unknown mapping.
	r = run(func(dst netip.AddrPort) (netip.AddrPort, bool) { return obsX, dst == srvA }, v4)
	if !r.IPv4.Available || r.IPv4.Mapping != MappingUnknown || r.IPv4Kind() != IPv4UnknownNAT {
		t.Fatalf("one answer: %+v kind %s", r.IPv4, r.IPv4Kind())
	}
	// No answer at all.
	r = run(func(netip.AddrPort) (netip.AddrPort, bool) { return netip.AddrPort{}, false }, v4)
	if r.IPv4.Available || r.IPv4Kind() != IPv4NoAnswer {
		t.Fatalf("no answer: %+v kind %s", r.IPv4, r.IPv4Kind())
	}
	// Our own address and port: no NAT.
	own := netip.MustParseAddrPort("10.0.0.2:41820")
	r = run(func(netip.AddrPort) (netip.AddrPort, bool) { return own, true }, v4)
	if !r.IPv4.Direct || r.IPv4Kind() != IPv4Public {
		t.Fatalf("direct: %+v kind %s", r.IPv4, r.IPv4Kind())
	}
	// IPv6 next to IPv4; candidates come IPv6 first.
	v6a := netip.MustParseAddrPort("[2001:db8::1]:41821")
	v6b := netip.MustParseAddrPort("[2001:db8::1]:41822")
	obs6 := netip.MustParseAddrPort("[2001:db8:5::7]:41820")
	r = run(func(dst netip.AddrPort) (netip.AddrPort, bool) {
		if dst.Addr().Is6() {
			return obs6, true
		}
		return obsX, true
	}, EchoServers{V4: v4.V4, V6: []netip.AddrPort{v6a, v6b}})
	if !r.HasIPv6() || r.IPv6.Mapping != MappingStable {
		t.Fatalf("v6: %+v", r.IPv6)
	}
	if c := r.ObservedCandidates(); len(c) != 2 || c[0] != obs6 || c[1] != obsX {
		t.Fatalf("ObservedCandidates = %v, want [%v %v]", c, obs6, obsX)
	}
	if got := r.Describe(); got != "ordinary NAT, IPv6" {
		t.Fatalf("Describe = %q", got)
	}
	// No servers at all: nothing probed, nothing known.
	r = run(func(netip.AddrPort) (netip.AddrPort, bool) { return obsX, true }, EchoServers{})
	if r.IPv4.Probed || r.IPv4Kind() != IPv4NotChecked || r.HasIPv6() {
		t.Fatalf("no servers: %+v", r)
	}
}

func TestUsable(t *testing.T) {
	for s, want := range map[string]bool{
		"198.51.100.7":        true,
		"10.1.2.3":            true, // labs use RFC 1918 as their "internet"
		"100.64.0.1":          true,
		"fdbf:5000::1":        true, // ULA
		"2001:db8::1":         true,
		"127.0.0.1":           false,
		"::1":                 false,
		"fe80::1":             false,
		"169.254.1.1":         false,
		"0.0.0.0":             false,
		"224.0.0.1":           false,
		"255.255.255.255":     false,
		"0.1.2.3":             false, // "this network"
		"240.0.0.1":           false, // reserved
		"ff02::1":             false,
		"::ffff:127.0.0.1":    false, // mapped loopback
		"::ffff:198.51.100.7": true,
	} {
		if got := Usable(netip.MustParseAddr(s)); got != want {
			t.Errorf("Usable(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestResolveEchoServers(t *testing.T) {
	old := lookupNetIP
	t.Cleanup(func() { lookupNetIP = old })
	lookupNetIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host != "rv.example" {
			return nil, errors.New("no such host")
		}
		return []netip.Addr{
			netip.MustParseAddr("fe80::1"), // link-local: unusable without a zone, skipped
			netip.MustParseAddr("2001:db8::10"),
			netip.MustParseAddr("::ffff:192.0.2.10"),
			netip.MustParseAddr("192.0.2.11"),
		}, nil
	}
	ctx := context.Background()
	s, err := ResolveEchoServers(ctx, "rv.example", []uint16{41821, 0, 41822, 41823})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.V4) != 2 || s.V4[0] != netip.MustParseAddrPort("192.0.2.10:41821") || s.V4[1] != netip.MustParseAddrPort("192.0.2.10:41822") {
		t.Fatalf("V4 = %v", s.V4)
	}
	if len(s.V6) != 2 || s.V6[0].Port() != 41821 {
		t.Fatalf("V6 = %v", s.V6)
	}
	if _, err := ResolveEchoServers(ctx, "rv.example", nil); !errors.Is(err, ErrNoEchoPorts) {
		t.Fatalf("no ports: %v", err)
	}
	if s, err := ResolveEchoServers(ctx, "192.0.2.1", []uint16{1, 2}); err != nil || len(s.V4) != 2 || len(s.V6) != 0 {
		t.Fatalf("literal: %v, %v", s, err)
	}
	if _, err := ResolveEchoServers(ctx, "nowhere.example", []uint16{1}); err == nil {
		t.Fatal("unresolvable host accepted")
	}
}
