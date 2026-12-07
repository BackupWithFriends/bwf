package tunnel

import (
	"errors"
	"net/netip"
	"testing"
	"time"
)

// TestSetPeerKeepalive: an unknown peer is ErrUnknownPeer; the value is
// installed; turning it on from 0 starts a handshake to the installed
// candidates (contracts §24.5.6).
func TestSetPeerKeepalive(t *testing.T) {
	a, pubA := newTestTunnel(t)
	b, pubB := newTestTunnel(t)
	if err := a.SetPeerKeepalive(pubB, 5*time.Second); !errors.Is(err, ErrUnknownPeer) {
		t.Fatalf("unknown peer: %v", err)
	}
	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	loop := netip.MustParseAddr("127.0.0.1")
	// Both sides know each other, but neither sends anything: no
	// keepalive, and A has only a candidate set (B has no address of A).
	if err := b.AddPeer(PeerConfig{PublicKey: pubA, PresharedKey: psk}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(PeerConfig{PublicKey: pubB, PresharedKey: psk}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPeerCandidates(pubB, []netip.AddrPort{netip.AddrPortFrom(loop, b.LocalPort())}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if st, _ := a.PeerStats(pubB); !st.LastHandshake.IsZero() {
		t.Fatal("a handshake happened before the keepalive was turned on")
	}
	if err := a.SetPeerKeepalive(pubB, 25*time.Second); err != nil {
		t.Fatal(err)
	}
	st, _ := a.PeerStats(pubB)
	if st.PersistentKeepalive != 25*time.Second {
		t.Fatalf("keepalive %v", st.PersistentKeepalive)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, _ := a.PeerStats(pubB)
		if !st.LastHandshake.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("turning the keepalive on did not start a handshake")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := a.SetPeerKeepalive(pubB, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := a.PeerStats(pubB); st.PersistentKeepalive != 0 {
		t.Fatalf("keepalive not off: %v", st.PersistentKeepalive)
	}
}
