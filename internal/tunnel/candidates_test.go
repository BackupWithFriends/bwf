package tunnel

// Tests for the M3 hooks (contracts §13.2): candidate sets, roaming, and
// handshake notifications.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBindParseEndpointCandidates(t *testing.T) {
	b := NewSharedBind()

	ep, err := b.ParseEndpoint("198.51.100.7:41820,[2001:db8::7]:41820,[::ffff:198.51.100.7]:41820,192.0.2.1:1")
	if err != nil {
		t.Fatal(err)
	}
	e := ep.(*Endpoint)
	want := []netip.AddrPort{
		netip.MustParseAddrPort("198.51.100.7:41820"),
		netip.MustParseAddrPort("[2001:db8::7]:41820"),
		netip.MustParseAddrPort("192.0.2.1:1"),
	}
	if !slices.Equal(e.Candidates, want) {
		t.Errorf("Candidates = %v, want %v (mapped duplicate removed, order kept)", e.Candidates, want)
	}
	if e.AddrPort != want[0] {
		t.Errorf("AddrPort = %v, want first candidate %v", e.AddrPort, want[0])
	}
	if got, wantS := ep.DstToString(), "198.51.100.7:41820,[2001:db8::7]:41820,192.0.2.1:1"; got != wantS {
		t.Errorf("DstToString = %q, want %q", got, wantS)
	}
	if ep.DstIP() != want[0].Addr() {
		t.Errorf("DstIP = %v, want %v", ep.DstIP(), want[0].Addr())
	}

	// Duplicates only: a single-address endpoint, as in M0.
	ep, err = b.ParseEndpoint("192.0.2.1:5,192.0.2.1:5")
	if err != nil {
		t.Fatal(err)
	}
	if e := ep.(*Endpoint); e.Candidates != nil || e.AddrPort != netip.MustParseAddrPort("192.0.2.1:5") {
		t.Errorf("duplicate-only list = %+v, want single endpoint", e)
	}

	// Exactly MaxCandidates is fine, one more is not.
	var list []string
	for i := 1; i <= MaxCandidates+1; i++ {
		list = append(list, fmt.Sprintf("192.0.2.%d:41820", i))
	}
	if _, err := b.ParseEndpoint(strings.Join(list[:MaxCandidates], ",")); err != nil {
		t.Errorf("%d candidates rejected: %v", MaxCandidates, err)
	}
	if _, err := b.ParseEndpoint(strings.Join(list, ",")); err == nil {
		t.Errorf("%d candidates accepted", MaxCandidates+1)
	}

	for _, bad := range []string{
		"",
		",",
		"192.0.2.1:1,",
		"192.0.2.1:1, 192.0.2.2:1", // whitespace is not allowed
		" 192.0.2.1:1",
		"192.0.2.1:0",
		"0.0.0.0:41820",
		"[::]:41820",
		"192.0.2.1:1,host.example:1",
	} {
		if _, err := b.ParseEndpoint(bad); err == nil {
			t.Errorf("ParseEndpoint(%q) accepted", bad)
		}
	}
}

// listenLoopback opens a UDP socket on 127.0.0.1 that the test reads itself.
func listenLoopback(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func udpAddrPort(c *net.UDPConn) netip.AddrPort {
	return c.LocalAddr().(*net.UDPAddr).AddrPort()
}

// readWithin reads one datagram or fails the test.
func readWithin(t *testing.T, c *net.UDPConn, d time.Duration) []byte {
	t.Helper()
	buf := make([]byte, 2048)
	c.SetReadDeadline(time.Now().Add(d))
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("no datagram at %v: %v", udpAddrPort(c), err)
	}
	return buf[:n]
}

func TestBindSendAllCandidates(t *testing.T) {
	b := NewSharedBind()
	if _, _, err := b.Open(0); err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	l1, l2 := listenLoopback(t), listenLoopback(t)
	ep, err := b.ParseEndpoint(udpAddrPort(l1).String() + "," + udpAddrPort(l2).String())
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Send([][]byte{[]byte("one"), []byte("two")}, ep); err != nil {
		t.Fatal(err)
	}
	for _, l := range []*net.UDPConn{l1, l2} {
		for _, want := range []string{"one", "two"} {
			if got := string(readWithin(t, l, 2*time.Second)); got != want {
				t.Errorf("listener %v got %q, want %q", udpAddrPort(l), got, want)
			}
		}
	}

	// An IPv6 candidate that cannot be reached (or no IPv6 socket at all)
	// does not stop delivery to the IPv4 one.
	ep, err = b.ParseEndpoint("[2001:db8::1]:1," + udpAddrPort(l1).String())
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Send([][]byte{[]byte("mixed")}, ep); err != nil {
		t.Errorf("Send with one usable candidate: %v", err)
	}
	if got := string(readWithin(t, l1, 2*time.Second)); got != "mixed" {
		t.Errorf("got %q, want %q", got, "mixed")
	}

	b.Close()
	if err := b.Send([][]byte{[]byte("x")}, ep); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Send on closed bind = %v, want net.ErrClosed", err)
	}
}

// TestCandidatesDeadAndLive is the core M3 hook: A knows two candidate
// addresses for B, the first dead (a silent socket), the second live.
// WireGuard must send its first initiation to both, so the handshake
// completes well before a 5 s retry could, and then settle on the live one.
func TestCandidatesDeadAndLive(t *testing.T) {
	a, pubA := newTestTunnel(t)
	b, pubB := newTestTunnel(t)
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	dead := listenLoopback(t)
	live := netip.AddrPortFrom(loopback, b.LocalPort())

	// B stays silent (see connectPair) so only A initiates.
	if err := b.AddPeer(PeerConfig{
		PublicKey:           pubA,
		PresharedKey:        psk,
		Endpoint:            netip.AddrPortFrom(loopback, a.LocalPort()),
		PersistentKeepalive: -1,
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := a.AddPeer(PeerConfig{
		PublicKey:    pubB,
		PresharedKey: psk,
		Candidates:   []netip.AddrPort{udpAddrPort(dead), live},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	st, err := a.WaitHandshake(ctx, pubB, time.Time{})
	if err != nil {
		t.Fatalf("no handshake within 4 s (a single retry would take 5 s): %v", err)
	}
	t.Logf("handshake after %v", time.Since(start))

	// The dead candidate got the very first initiation (148 bytes, type 1).
	if pkt := readWithin(t, dead, time.Second); len(pkt) != 148 || pkt[0] != 1 {
		t.Errorf("dead candidate got %d bytes, type %d; want a 148-byte initiation", len(pkt), pkt[0])
	}

	if st.Endpoint != live || st.Candidates != nil {
		t.Errorf("after handshake Endpoint = %v, Candidates = %v; want %v and none", st.Endpoint, st.Candidates, live)
	}

	// Drain whatever reached the dead address before the switch, then
	// check that tunnel traffic now goes to the live address only.
	buf := make([]byte, 2048)
	for {
		dead.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if _, err := dead.Read(buf); err != nil {
			break
		}
	}
	serveHTTP(t, b, "via candidates")
	if got := get(t, a, b); got != "via candidates" {
		t.Errorf("body = %q", got)
	}
	dead.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, err := dead.Read(buf); err == nil {
		t.Errorf("dead candidate still gets traffic after the switch (%d bytes, type %d)", n, buf[0])
	}
}

// TestSetPeerCandidatesWhileDown: a peer that has been trying a wrong
// address gets new candidates. wireguard-go sends at most one initiation per
// 5 s, so the handshake happens at the next retry, not at once.
func TestSetPeerCandidatesWhileDown(t *testing.T) {
	a, pubA := newTestTunnel(t)
	b, pubB := newTestTunnel(t)
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	if err := b.AddPeer(PeerConfig{
		PublicKey:           pubA,
		PresharedKey:        psk,
		Endpoint:            netip.AddrPortFrom(loopback, a.LocalPort()),
		PersistentKeepalive: -1,
	}); err != nil {
		t.Fatal(err)
	}
	wrong := listenLoopback(t)
	if err := a.AddPeer(PeerConfig{PublicKey: pubB, PresharedKey: psk, Endpoint: udpAddrPort(wrong)}); err != nil {
		t.Fatal(err)
	}
	readWithin(t, wrong, 2*time.Second) // A is trying the wrong address

	start := time.Now()
	dead := listenLoopback(t)
	live := netip.AddrPortFrom(loopback, b.LocalPort())
	if err := a.SetPeerCandidates(pubB, []netip.AddrPort{udpAddrPort(dead), live}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	st, err := a.WaitHandshake(ctx, pubB, time.Time{})
	if err != nil {
		t.Fatalf("no handshake after SetPeerCandidates: %v", err)
	}
	t.Logf("handshake %v after SetPeerCandidates", time.Since(start))
	if st.Endpoint != live {
		t.Errorf("Endpoint = %v, want %v", st.Endpoint, live)
	}
}

// TestSetPeerCandidatesFallback: on a working tunnel, installing candidates
// again makes A fan out to all of them (that is the daemon's fallback when
// the confirmed address stops working), and the next authenticated packet
// from B settles A on B's address again.
func TestSetPeerCandidatesFallback(t *testing.T) {
	a, b, _, pubB := connectPair(t)
	serveHTTP(t, b, "fallback")
	if got := get(t, a, b); got != "fallback" {
		t.Fatalf("body = %q", got)
	}
	live := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), b.LocalPort())
	dead := listenLoopback(t)
	cands := []netip.AddrPort{udpAddrPort(dead), live}

	// The kick: A has keepalives on, so it sends at once, to every
	// candidate. With a live session that is a keepalive (type 4).
	//
	// A packet from B still in flight from the request above (a TCP ACK or
	// FIN) settles A on B's address again when it arrives, which is
	// correct; if it lands between the install and the kick, the kick goes
	// to B only. So the install is tried a few times.
	var pkt []byte
	for attempt := 1; pkt == nil; attempt++ {
		if err := a.SetPeerCandidates(pubB, cands); err != nil {
			t.Fatal(err)
		}
		st, err := a.PeerStats(pubB)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Endpoint.IsValid() && slices.Equal(st.Candidates, cands) {
			buf := make([]byte, 2048)
			dead.SetReadDeadline(time.Now().Add(2 * time.Second))
			if n, err := dead.Read(buf); err == nil {
				pkt = buf[:n]
			}
		}
		if pkt == nil && attempt == 5 {
			t.Fatalf("after 5 installs, last Endpoint = %v, Candidates = %v; want none and %v, and a packet at the dead candidate",
				st.Endpoint, st.Candidates, cands)
		}
	}
	if pkt[0] != 4 && pkt[0] != 1 {
		t.Errorf("dead candidate got message type %d, want keepalive or initiation", pkt[0])
	}

	if got := get(t, a, b); got != "fallback" {
		t.Fatalf("body = %q", got)
	}
	st, err := a.PeerStats(pubB)
	if err != nil {
		t.Fatal(err)
	}
	if st.Endpoint != live || st.Candidates != nil {
		t.Errorf("after traffic Endpoint = %v, Candidates = %v; want %v and none", st.Endpoint, st.Candidates, live)
	}
}

// TestRoaming: when A's address changes (here: its port), B follows as soon
// as an authenticated packet arrives from the new address, without a new
// handshake.
func TestRoaming(t *testing.T) {
	a, b, pubA, _ := connectPair(t)
	serveHTTP(t, b, "roam")
	if got := get(t, a, b); got != "roam" {
		t.Fatalf("body = %q", got)
	}
	before, err := b.PeerStats(pubA)
	if err != nil {
		t.Fatal(err)
	}
	oldPort := a.LocalPort()
	if before.Endpoint.Port() != oldPort {
		t.Fatalf("B sees A at %v, want port %d", before.Endpoint, oldPort)
	}

	// Rebind A to a new random port, as a NAT rebinding would look to B.
	for a.LocalPort() == oldPort {
		if err := a.dev.IpcSet("listen_port=0\n"); err != nil {
			t.Fatal(err)
		}
	}

	if got := get(t, a, b); got != "roam" {
		t.Fatalf("body after roaming = %q", got)
	}
	after, err := b.PeerStats(pubA)
	if err != nil {
		t.Fatal(err)
	}
	if after.Endpoint.Port() != a.LocalPort() {
		t.Errorf("B sees A at %v, want new port %d", after.Endpoint, a.LocalPort())
	}
	if !after.LastHandshake.Equal(before.LastHandshake) {
		t.Errorf("roaming needed a new handshake (%v -> %v)", before.LastHandshake, after.LastHandshake)
	}
}

func TestSetPeerCandidatesErrors(t *testing.T) {
	a, _ := newTestTunnel(t)
	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey()
	addr := netip.MustParseAddrPort("192.0.2.1:41820")

	if err := a.SetPeerCandidates(pub, []netip.AddrPort{addr}); !errors.Is(err, ErrUnknownPeer) {
		t.Errorf("unknown peer: err = %v, want ErrUnknownPeer", err)
	}
	// update_only must not have created it.
	if _, err := a.PeerStats(pub); !errors.Is(err, ErrUnknownPeer) {
		t.Errorf("peer created by SetPeerCandidates: %v", err)
	}

	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(PeerConfig{PublicKey: pub, PresharedKey: psk, PersistentKeepalive: -1}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPeerCandidates(pub, nil); err == nil {
		t.Error("empty candidate list accepted")
	}
	// A single address is installed as a plain endpoint.
	if err := a.SetPeerCandidates(pub, []netip.AddrPort{addr, addr}); err != nil {
		t.Fatal(err)
	}
	st, err := a.PeerStats(pub)
	if err != nil {
		t.Fatal(err)
	}
	if st.Endpoint != addr || st.Candidates != nil {
		t.Errorf("Endpoint = %v, Candidates = %v; want %v and none", st.Endpoint, st.Candidates, addr)
	}
	// With keepalives disabled there is no kick: the setting stays off.
	if got := peerUAPI(t, a, pub)["persistent_keepalive_interval"]; !slices.Equal(got, []string{"0"}) {
		t.Errorf("persistent_keepalive_interval = %v, want [0]", got)
	}
}

func TestAddPeerCandidates(t *testing.T) {
	a, _ := newTestTunnel(t)
	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey()
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	c1 := netip.MustParseAddrPort("192.0.2.1:41820")
	c2 := netip.MustParseAddrPort("[2001:db8::1]:41820")

	if err := a.AddPeer(PeerConfig{PublicKey: pub, PresharedKey: psk, Endpoint: c1, Candidates: []netip.AddrPort{c2}}); err == nil {
		t.Error("Endpoint and Candidates together accepted")
	}
	if err := a.AddPeer(PeerConfig{PublicKey: pub, PresharedKey: psk, Candidates: []netip.AddrPort{c1, {}}}); err == nil {
		t.Error("invalid candidate accepted")
	}
	if err := a.AddPeer(PeerConfig{PublicKey: pub, PresharedKey: psk, Endpoint: netip.MustParseAddrPort("192.0.2.1:0")}); err == nil {
		t.Error("endpoint with port 0 accepted")
	}
	if _, err := a.PeerStats(pub); !errors.Is(err, ErrUnknownPeer) {
		t.Errorf("rejected AddPeer left a peer behind: %v", err)
	}

	if err := a.AddPeer(PeerConfig{PublicKey: pub, PresharedKey: psk, Candidates: []netip.AddrPort{c1, c2}, PersistentKeepalive: -1}); err != nil {
		t.Fatal(err)
	}
	if got := peerUAPI(t, a, pub)["endpoint"]; !slices.Equal(got, []string{c1.String() + "," + c2.String()}) {
		t.Errorf("UAPI endpoint = %v", got)
	}
	st, err := a.PeerStats(pub)
	if err != nil {
		t.Fatal(err)
	}
	if st.Endpoint.IsValid() || !slices.Equal(st.Candidates, []netip.AddrPort{c1, c2}) {
		t.Errorf("Endpoint = %v, Candidates = %v", st.Endpoint, st.Candidates)
	}
}

func TestNotifyHandshake(t *testing.T) {
	a, pubA := newTestTunnel(t)
	b, pubB := newTestTunnel(t)
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	loopback := netip.MustParseAddr("127.0.0.1")

	// Subscribe before the peer exists, on both sides.
	chA, stopA := a.NotifyHandshake(pubB)
	defer stopA()
	chB, stopB := b.NotifyHandshake(pubA)
	defer stopB()

	// Same ordering as connectPair: B silent, A initiates.
	if err := b.AddPeer(PeerConfig{PublicKey: pubA, PresharedKey: psk,
		Endpoint: netip.AddrPortFrom(loopback, a.LocalPort()), PersistentKeepalive: -1}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(PeerConfig{PublicKey: pubB, PresharedKey: psk,
		Endpoint: netip.AddrPortFrom(loopback, b.LocalPort())}); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]<-chan struct{}{"A": chA, "B": chB} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("no handshake notification at %s", name)
		}
	}

	st, err := a.WaitHandshake(context.Background(), pubB, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if st.LastHandshake.IsZero() {
		t.Fatal("WaitHandshake returned no handshake time")
	}

	// Waiting for a handshake later than the current one times out.
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if _, err := a.WaitHandshake(ctx, pubB, st.LastHandshake); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitHandshake for a newer handshake = %v, want deadline exceeded", err)
	}

	// Unknown peer.
	priv, _ := GeneratePrivateKey()
	if _, err := a.WaitHandshake(context.Background(), priv.PublicKey(), time.Time{}); !errors.Is(err, ErrUnknownPeer) {
		t.Errorf("WaitHandshake for unknown peer = %v, want ErrUnknownPeer", err)
	}

	// Close wakes waiters and closes subscription channels.
	ch2, stop2 := a.NotifyHandshake(pubB)
	defer stop2()
	errc := make(chan error, 1)
	go func() {
		_, err := a.WaitHandshake(context.Background(), pubB, time.Now().Add(time.Hour))
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	a.Close()
	select {
	case _, ok := <-ch2:
		if ok {
			// A pending wake-up may come first; the close follows.
			if _, ok := <-ch2; ok {
				t.Error("channel not closed by Close")
			}
		}
	case <-time.After(2 * time.Second):
		t.Error("channel not closed by Close")
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Error("WaitHandshake after Close returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Error("WaitHandshake not woken by Close")
	}
	// Subscribing after Close gives a closed channel.
	ch3, stop3 := a.NotifyHandshake(pubB)
	stop3()
	if _, ok := <-ch3; ok {
		t.Error("NotifyHandshake after Close: channel open")
	}
}
