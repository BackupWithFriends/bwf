package tunnel

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/netstack"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
)

// TestSourceAddressBoundToPeer proves, at the receiver, the property the
// storage and control services rely on to identify a partner (plan §8,
// contracts §17.2): a packet arriving through a peer's session reaches
// the box's netstack only if its source address is that peer's own /128.
//
// Box B is a real Tunnel with two peers, S and A, each allowed only its
// derived /128. S is a raw wireguard-go device (as a partner running
// modified software could be) that routes everything to B (AllowedIPs
// ::/0) and whose netstack holds both S's own address and A's. UDP needs
// no return path, so what B receives is visible directly: datagrams from
// S's address arrive, datagrams claiming A's address, sent over S's
// session, do not.
func TestSourceAddressBoundToPeer(t *testing.T) {
	b, pubB := newTestTunnel(t)
	privS, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	privA, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pubS, pubA := privS.PublicKey(), privA.PublicKey()
	addrS, addrA := DeriveAddress(pubS), DeriveAddress(pubA)
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []PeerConfig{
		{PublicKey: pubS, PresharedKey: psk, PersistentKeepalive: -1},
		{PublicKey: pubA, PresharedKey: psk, PersistentKeepalive: -1},
	} {
		if err := b.AddPeer(p); err != nil {
			t.Fatal(err)
		}
	}

	// The hostile S.
	_, snet := rawPeer(t, privS, []netip.Addr{addrS, addrA}, pubB, psk, b.LocalPort())

	ln, err := b.Net().ListenUDPAddrPort(netip.AddrPortFrom(b.Address(), 9999))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type datagram struct {
		from netip.Addr
		text string
	}
	got := make(chan datagram, 100)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := ln.ReadFrom(buf)
			if err != nil {
				return
			}
			ap, _ := netip.ParseAddrPort(from.String())
			got <- datagram{ap.Addr().Unmap(), string(buf[:n])}
		}
	}()
	dst := netip.AddrPortFrom(b.Address(), 9999)
	send := func(from netip.Addr, text string) {
		t.Helper()
		c, err := snet.DialUDPAddrPort(netip.AddrPortFrom(from, 0), dst)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	// Wait for B to receive anything from S's own address; the first
	// datagram starts the handshake and may be lost while it runs.
	deadline := time.After(20 * time.Second)
	for ready := false; !ready; {
		send(addrS, "hello")
		select {
		case d := <-got:
			ready = d.from == addrS
		case <-time.After(500 * time.Millisecond):
		case <-deadline:
			t.Fatal("control: nothing from S's own address reached B")
		}
	}
	for len(got) > 0 {
		<-got
	}

	// Spoofed datagrams first, then one from S's own address. The session
	// keeps their order, so once the last one has arrived, the spoofed
	// ones would have arrived before it.
	for i := range 5 {
		send(addrA, fmt.Sprintf("spoofed %d", i))
	}
	send(addrS, "last")
	for {
		select {
		case d := <-got:
			if d.from != addrS {
				t.Fatalf("B accepted a datagram from %s (%q) over S's session", d.from, d.text)
			}
			if d.text == "last" {
				return
			}
		case <-time.After(10 * time.Second):
			t.Fatal("S's own datagram after the spoofed ones did not arrive")
		}
	}
}

// rawPeer is a wireguard-go device built directly (as a partner running
// modified software could build it), with a netstack holding locals, and
// one peer: box B with AllowedIPs ::/0.
func rawPeer(t *testing.T, priv PrivateKey, locals []netip.Addr, boxPub PublicKey, psk PresharedKey, boxPort uint16) (*device.Device, *netstack.Net) {
	t.Helper()
	tdev, tnet, err := netstack.CreateNetTUN(locals, nil, DefaultMTU)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(tdev, conn.NewDefaultBind(), &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf})
	t.Cleanup(dev.Close)
	cfg := fmt.Sprintf("private_key=%s\nlisten_port=0\npublic_key=%s\npreshared_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=::/0\n",
		hex.EncodeToString(priv[:]), hex.EncodeToString(boxPub[:]), hex.EncodeToString(psk[:]), boxPort)
	if err := dev.IpcSet(cfg); err != nil {
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	return dev, tnet
}

// udpSink collects the datagrams that arrive at addr on n.
func udpSink(t *testing.T, n *netstack.Net, addr netip.AddrPort) <-chan string {
	t.Helper()
	ln, err := n.ListenUDPAddrPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan string, 100)
	go func() {
		buf := make([]byte, 1500)
		for {
			k, _, err := ln.ReadFrom(buf)
			if err != nil {
				return
			}
			got <- string(buf[:k])
		}
	}()
	return got
}

// sendUntil sends text from n to dst every 500 ms until it arrives on got.
func sendUntil(t *testing.T, n *netstack.Net, dst netip.AddrPort, text string, got <-chan string) {
	t.Helper()
	c, err := n.DialUDPAddrPort(netip.AddrPort{}, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	deadline := time.After(20 * time.Second)
	for {
		c.Write([]byte(text))
		select {
		case s := <-got:
			if s == text {
				return
			}
		case <-time.After(500 * time.Millisecond):
		case <-deadline:
			t.Fatalf("%q did not arrive", text)
		}
	}
}

// TestNoForwardingBetweenPeers proves, at the receivers, that a box does
// not relay packets between its partners: S routes everything to B
// (AllowedIPs ::/0) and sends to A's tunnel address; A would accept
// anything B sends it (its AllowedIPs for B are ::/0 too), but receives
// nothing, because B's netstack does not forward. A datagram S sends to
// B itself right after shows the earlier ones reached B.
func TestNoForwardingBetweenPeers(t *testing.T) {
	b, pubB := newTestTunnel(t)
	privS, _ := GeneratePrivateKey()
	privA, _ := GeneratePrivateKey()
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	pubS, pubA := privS.PublicKey(), privA.PublicKey()
	addrS, addrA := DeriveAddress(pubS), DeriveAddress(pubA)
	_, netS := rawPeer(t, privS, []netip.Addr{addrS}, pubB, psk, b.LocalPort())
	_, netA := rawPeer(t, privA, []netip.Addr{addrA}, pubB, psk, b.LocalPort())
	for _, p := range []PublicKey{pubS, pubA} {
		if err := b.AddPeer(PeerConfig{PublicKey: p, PresharedKey: psk, PersistentKeepalive: -1}); err != nil {
			t.Fatal(err)
		}
	}
	atB := udpSink(t, b.Net(), netip.AddrPortFrom(b.Address(), 9999))
	atA := udpSink(t, netA, netip.AddrPortFrom(addrA, 9999))
	// Both sessions up (B learns each peer's endpoint from it).
	sendUntil(t, netA, netip.AddrPortFrom(b.Address(), 9999), "A here", atB)
	sendUntil(t, netS, netip.AddrPortFrom(b.Address(), 9999), "S here", atB)

	c, err := netS.DialUDPAddrPort(netip.AddrPort{}, netip.AddrPortFrom(addrA, 9999))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := range 5 {
		c.Write([]byte(fmt.Sprintf("relay me %d", i)))
	}
	sendUntil(t, netS, netip.AddrPortFrom(b.Address(), 9999), "after", atB)
	select {
	case s := <-atA:
		t.Fatalf("A received %q from S through B", s)
	case <-time.After(2 * time.Second):
	}
}
