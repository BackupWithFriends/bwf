package tunnel

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/backupwithfriends/bwf/internal/echo"
)

// recvOne calls fn with a one-packet batch, as wireguard-go does for
// BatchSize 1.
func recvOne(fn conn.ReceiveFunc) ([]byte, conn.Endpoint, error) {
	packets := [][]byte{make([]byte, 2048)}
	sizes := []int{0}
	eps := []conn.Endpoint{nil}
	n, err := fn(packets, sizes, eps)
	if err != nil {
		return nil, nil, err
	}
	if n != 1 {
		return nil, nil, errors.New("receive func returned no packet and no error")
	}
	return packets[0][:sizes[0]], eps[0], nil
}

// TestBindSplitsProbes sends a probe and then a WireGuard-shaped packet to
// the bind's IPv4 socket. The probe must reach the handler only; the other
// packet must reach the receive func only.
func TestBindSplitsProbes(t *testing.T) {
	b := NewSharedBind()
	fns, port, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Shutdown() })
	if port == 0 || b.LocalPort() != port {
		t.Fatalf("port = %d, LocalPort = %d", port, b.LocalPort())
	}
	// fns[0] is the IPv4 socket (IPv4 is always opened first).
	testBindSplitsProbes(t, b, fns[0], "udp4", netip.MustParseAddr("127.0.0.1"))
}

// TestBindSplitsProbesIPv6 is TestBindSplitsProbes for the IPv6 socket
// (plan §5.1 probes over both families). It also checks that both families
// listen on the same port.
func TestBindSplitsProbesIPv6(t *testing.T) {
	if c, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback}); err != nil {
		t.Skipf("IPv6 loopback not available: %v", err)
	} else {
		c.Close()
	}
	b := NewSharedBind()
	fns, port, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Shutdown() })
	if len(fns) != 2 {
		t.Fatalf("Open returned %d receive funcs, want 2 (IPv4 and IPv6)", len(fns))
	}
	b.mu.RLock()
	p4, p6 := localPort(b.v4), localPort(b.v6)
	b.mu.RUnlock()
	if p4 != port || p6 != port || b.LocalPort() != port {
		t.Fatalf("ports: v4 %d, v6 %d, Open %d, LocalPort %d; want all equal", p4, p6, port, b.LocalPort())
	}
	// fns[1] is the IPv6 socket.
	testBindSplitsProbes(t, b, fns[1], "udp6", netip.IPv6Loopback())
}

// testBindSplitsProbes checks, on the bind socket that fn reads and that
// listens on loopback lo of network, that a probe goes to the handler, a
// WireGuard packet goes to fn, and SendProbe leaves from the bind's port.
func testBindSplitsProbes(t *testing.T, b *SharedBind, fn conn.ReceiveFunc, network string, lo netip.Addr) {
	t.Helper()
	port := b.LocalPort()

	type probe struct {
		src     netip.AddrPort
		payload []byte
	}
	probes := make(chan probe, 1)
	b.SetProbeHandler(func(src netip.AddrPort, payload []byte) {
		probes <- probe{src, payload}
	})

	client, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(netip.AddrPortFrom(lo, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	clientAddr := unmapAddrPort(client.LocalAddr().(*net.UDPAddr).AddrPort())
	dst := netip.AddrPortFrom(lo, port)

	probePayload := append(echo.Magic[:], 1, 2, 3)
	wgPayload := []byte{4, 0, 0, 0, 'w', 'g'} // type 4 = transport data
	if _, err := client.WriteToUDPAddrPort(probePayload, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := client.WriteToUDPAddrPort(wgPayload, dst); err != nil {
		t.Fatal(err)
	}

	got, ep, err := recvOne(fn)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, wgPayload) {
		t.Fatalf("WireGuard got %x, want %x", got, wgPayload)
	}
	if ep.(*Endpoint).AddrPort != clientAddr {
		t.Fatalf("endpoint = %v, want %v", ep.DstToString(), clientAddr)
	}

	select {
	case p := <-probes:
		if !bytes.Equal(p.payload, probePayload) || p.src != clientAddr {
			t.Fatalf("probe = %v %x", p.src, p.payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("probe handler not called")
	}

	// SendProbe goes out from the bind's own port.
	if err := b.SendProbe(clientAddr, probePayload); err != nil {
		t.Fatal(err)
	}
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, from, err := client.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatal(err)
	}
	if from.Port() != port || !bytes.Equal(buf[:n], probePayload) {
		t.Fatalf("SendProbe arrived from %v with %x", from, buf[:n])
	}

	// Send (WireGuard's path) also leaves from the bind's port.
	if err := b.Send([][]byte{wgPayload}, &Endpoint{AddrPort: clientAddr}); err != nil {
		t.Fatal(err)
	}
	n, from, err = client.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatal(err)
	}
	if from.Port() != port || !bytes.Equal(buf[:n], wgPayload) {
		t.Fatalf("Send arrived from %v with %x", from, buf[:n])
	}

	if lo.Is4() {
		// An IPv4-mapped destination must use the IPv4 socket.
		mapped := netip.AddrPortFrom(netip.AddrFrom16(clientAddr.Addr().As16()), clientAddr.Port())
		if err := b.SendProbe(mapped, probePayload); err != nil {
			t.Fatalf("SendProbe to v4-mapped address: %v", err)
		}
	}
}

// TestBindCloseReopen checks that Close unblocks receive funcs with
// net.ErrClosed and that the bind can be opened again, as wireguard-go
// does on BindUpdate.
func TestBindCloseReopen(t *testing.T) {
	b := NewSharedBind()
	fns, port, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Shutdown() })

	if _, _, err := b.Open(0); !errors.Is(err, conn.ErrBindAlreadyOpen) {
		t.Fatalf("second Open: %v", err)
	}

	errs := make(chan error, len(fns))
	for _, fn := range fns {
		go func() {
			_, _, err := recvOne(fn)
			errs <- err
		}()
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for range fns {
		select {
		case err := <-errs:
			if !errors.Is(err, net.ErrClosed) {
				t.Fatalf("receive after Close: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("receive func not unblocked by Close")
		}
	}
	if b.LocalPort() != 0 {
		t.Fatal("LocalPort not 0 after Close")
	}
	ep, _ := b.ParseEndpoint("127.0.0.1:9")
	if err := b.Send([][]byte{{1}}, ep); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Send after Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// Reopen on the same fixed port.
	_, port2, err := b.Open(port)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if port2 != port {
		t.Fatalf("reopen port = %d, want %d", port2, port)
	}
}

func TestBindParseEndpoint(t *testing.T) {
	b := NewSharedBind()
	for in, want := range map[string]string{
		"192.0.2.1:41820":        "192.0.2.1:41820",
		"[2001:db8::1]:41820":    "[2001:db8::1]:41820",
		"[::ffff:192.0.2.1]:123": "192.0.2.1:123",
	} {
		ep, err := b.ParseEndpoint(in)
		if err != nil {
			t.Fatalf("ParseEndpoint(%q): %v", in, err)
		}
		if got := ep.DstToString(); got != want {
			t.Errorf("ParseEndpoint(%q) = %s, want %s", in, got, want)
		}
	}
	if _, err := b.ParseEndpoint("not an endpoint"); err == nil {
		t.Error("bad endpoint accepted")
	}
}

// TestBindKeepsPortAcrossReopen: wireguard-go closes and reopens the bind
// with the same port on every BindUpdate (device up, interface up). The
// port must stay held in between, or another program can take it and
// leave the device with no socket ("Unable to update bind"). An old
// generation's receive func must stop, the reopened bind must receive,
// and Shutdown must release the port.
func TestBindKeepsPortAcrossReopen(t *testing.T) {
	b := NewSharedBind()
	fns, port, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Shutdown() })

	// A receive func blocked in a read when Close runs must return
	// net.ErrClosed.
	stale := make(chan error, 1)
	go func() {
		_, _, err := recvOne(fns[0])
		stale <- err
	}()
	time.Sleep(50 * time.Millisecond) // let it block in the read
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-stale:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("old receive func after Close: %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("old receive func still blocked after Close")
	}
	if b.LocalPort() != 0 {
		t.Fatalf("LocalPort after Close = %d, want 0", b.LocalPort())
	}

	// Between Close and Open the port is still held.
	addr := net.UDPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port))
	if c, err := net.ListenUDP("udp4", addr); err == nil {
		c.Close()
		t.Fatalf("port %d was free between Close and Open", port)
	}

	fns2, port2, err := b.Open(port)
	if err != nil {
		t.Fatal(err)
	}
	if port2 != port {
		t.Fatalf("reopen got port %d, want %d", port2, port)
	}
	// The old receive func stays retired even though its socket is back.
	if _, _, err := recvOne(fns[0]); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("old receive func after reopen: %v, want net.ErrClosed", err)
	}
	// The new one receives.
	client, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	want := []byte{4, 0, 0, 0, 'h', 'i'} // not a probe
	if _, err := client.WriteToUDP(want, addr); err != nil {
		t.Fatal(err)
	}
	got, _, err := recvOne(fns2[0])
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("reopened bind received %q, %v; want %q", got, err, want)
	}

	// Shutdown releases the port.
	if err := b.Shutdown(); err != nil {
		t.Fatal(err)
	}
	c, err := net.ListenUDP("udp4", addr)
	if err != nil {
		t.Fatalf("port %d still held after Shutdown: %v", port, err)
	}
	c.Close()
}

// TestBindReopenNewRandomPort: an Open for port 0 after Close is a request
// for a new random port (roaming), so the parked sockets are closed.
func TestBindReopenNewRandomPort(t *testing.T) {
	b := NewSharedBind()
	_, port, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Shutdown() })
	b.Close()
	if _, _, err := b.Open(0); err != nil {
		t.Fatal(err)
	}
	b.mu.RLock()
	parked := b.parkedV4 != nil || b.parkedV6 != nil
	b.mu.RUnlock()
	if parked {
		t.Fatal("sockets still parked after Open(0)")
	}
	// The old port is free again (unless the new random port is the same).
	if b.LocalPort() != port {
		addr := net.UDPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port))
		c, err := net.ListenUDP("udp4", addr)
		if err != nil {
			t.Fatalf("old port %d still held after Open(0): %v", port, err)
		}
		c.Close()
	}
}
