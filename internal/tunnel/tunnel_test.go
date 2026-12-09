package tunnel

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/echo"
)

// newTestTunnel starts a tunnel with a fresh key on a random port.
func newTestTunnel(t *testing.T) (*Tunnel, PublicKey) {
	t.Helper()
	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	tun, err := New(Config{PrivateKey: priv})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tun.Close() })
	if tun.LocalPort() == 0 {
		t.Fatal("LocalPort is 0 after New")
	}
	if tun.Address() != DeriveAddress(priv.PublicKey()) {
		t.Fatal("Address does not match derived address")
	}
	return tun, priv.PublicKey()
}

// connectPair starts two tunnels on 127.0.0.1 that know each other's keys,
// endpoints and a shared random preshared key.
func connectPair(t *testing.T) (a, b *Tunnel, pubA, pubB PublicKey) {
	t.Helper()
	a, pubA = newTestTunnel(t)
	b, pubB = newTestTunnel(t)

	psk, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	loopback := netip.MustParseAddr("127.0.0.1")

	// Order matters for test speed, not correctness. Adding a peer with a
	// keepalive makes WireGuard send a handshake initiation at once. If
	// both sides do that at the same moment the initiations cross, both
	// responses are rejected, and WireGuard recovers only after its 5s
	// rekey timeout. So B is configured first with keepalives off (it
	// stays silent), and A then starts the one and only handshake.
	if err := b.AddPeer(PeerConfig{
		PublicKey:           pubA,
		PresharedKey:        psk,
		Endpoint:            netip.AddrPortFrom(loopback, a.LocalPort()),
		PersistentKeepalive: -1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(PeerConfig{
		PublicKey:    pubB,
		PresharedKey: psk,
		Endpoint:     netip.AddrPortFrom(loopback, b.LocalPort()),
	}); err != nil {
		t.Fatal(err)
	}
	return a, b, pubA, pubB
}

// serveHTTP serves body on B's tunnel address, port 8000.
func serveHTTP(t *testing.T, b *Tunnel, body string) {
	t.Helper()
	ln, err := b.Net().ListenTCP(&net.TCPAddr{IP: b.Address().AsSlice(), Port: 8000})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// get fetches http://[B]:8000/ through A's tunnel.
func get(t *testing.T, a, b *Tunnel) string {
	t.Helper()
	client := &http.Client{
		Transport: &http.Transport{DialContext: a.Net().DialContext},
		Timeout:   8 * time.Second,
	}
	defer client.CloseIdleConnections()
	url := "http://" + netip.AddrPortFrom(b.Address(), 8000).String() + "/"
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

// TestHTTPOverTunnel is milestone M0: an HTTP request crosses the tunnel.
func TestHTTPOverTunnel(t *testing.T) {
	a, b, _, pubB := connectPair(t)
	const body = "hello through the tunnel"
	serveHTTP(t, b, body)

	if got := get(t, a, b); got != body {
		t.Fatalf("body = %q, want %q", got, body)
	}

	st, err := a.PeerStats(pubB)
	if err != nil {
		t.Fatal(err)
	}
	if st.LastHandshake.IsZero() {
		t.Fatal("no handshake recorded")
	}
	if time.Since(st.LastHandshake) > time.Minute {
		t.Fatalf("handshake time implausible: %v", st.LastHandshake)
	}
	if st.RxBytes == 0 || st.TxBytes == 0 {
		t.Fatalf("byte counters not updated: %+v", st)
	}
	if want := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), b.LocalPort()); st.Endpoint != want {
		t.Fatalf("endpoint = %v, want %v", st.Endpoint, want)
	}

	if _, err := a.PeerStats(PublicKey{1}); err != ErrUnknownPeer {
		t.Fatalf("PeerStats(unknown) = %v", err)
	}
	if err := a.RemovePeer(pubB); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PeerStats(pubB); err != ErrUnknownPeer {
		t.Fatalf("PeerStats after RemovePeer = %v", err)
	}
}

// TestProbeSharesSocket is the M0 shared-socket test: probes travel between
// the two WireGuard sockets in both directions, arrive with the WireGuard
// port as their source, and do not disturb the tunnel.
func TestProbeSharesSocket(t *testing.T) {
	a, b, _, _ := connectPair(t)
	const body = "still working"
	serveHTTP(t, b, body)

	// Bring the tunnel up first, so probes are interleaved with live
	// WireGuard sessions.
	if got := get(t, a, b); got != body {
		t.Fatalf("body = %q, want %q", got, body)
	}

	type probe struct {
		src     netip.AddrPort
		payload []byte
	}
	gotA := make(chan probe, 16)
	gotB := make(chan probe, 16)
	a.Bind().SetProbeHandler(func(src netip.AddrPort, p []byte) { gotA <- probe{src, p} })
	b.Bind().SetProbeHandler(func(src netip.AddrPort, p []byte) { gotB <- probe{src, p} })

	loopback := netip.MustParseAddr("127.0.0.1")
	addrA := netip.AddrPortFrom(loopback, a.LocalPort())
	addrB := netip.AddrPortFrom(loopback, b.LocalPort())
	payload := append(echo.Magic[:], 1, 'p', 'r', 'o', 'b', 'e')

	expect := func(ch chan probe, from netip.AddrPort) {
		t.Helper()
		select {
		case p := <-ch:
			if p.src != from || !bytes.Equal(p.payload, payload) {
				t.Fatalf("probe from %v = %x, want from %v", p.src, p.payload, from)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("probe not delivered")
		}
	}

	if err := a.Bind().SendProbe(addrB, payload); err != nil {
		t.Fatal(err)
	}
	expect(gotB, addrA)
	if err := b.Bind().SendProbe(addrA, payload); err != nil {
		t.Fatal(err)
	}
	expect(gotA, addrB)

	// The tunnel still works after probes went through its sockets.
	if got := get(t, a, b); got != body {
		t.Fatalf("after probes: body = %q, want %q", got, body)
	}
}

// TestNewPortInUse checks that a fixed ListenPort that is already taken is
// an error, never a silent fallback to another port. wireguard-go brings
// the device up from a netstack event concurrently with New, so the check
// is repeated to cover both orderings.
func TestNewPortInUse(t *testing.T) {
	held, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	port := uint16(held.LocalAddr().(*net.UDPAddr).Port)

	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		tun, err := New(Config{PrivateKey: priv, ListenPort: port})
		if err == nil {
			p := tun.LocalPort()
			tun.Close()
			t.Fatalf("New on a used port succeeded (iteration %d, LocalPort %d)", i, p)
		}
	}

	// And the fixed port is honoured when it is free.
	held.Close()
	tun, err := New(Config{PrivateKey: priv, ListenPort: port})
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Close()
	if tun.LocalPort() != port {
		t.Fatalf("LocalPort = %d, want %d", tun.LocalPort(), port)
	}
}

// peerUAPI returns the UAPI "get" lines of one peer, grouped by key (for
// example "allowed_ip" may occur several times). It reads the device's own
// view, so it checks what wireguard-go really installed, not what we meant
// to send.
func peerUAPI(t *testing.T, tun *Tunnel, pub PublicKey) map[string][]string {
	t.Helper()
	out, err := tun.dev.IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	var cur map[string][]string // nil outside the wanted peer's section
	var found map[string][]string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		if key == "public_key" {
			cur = nil
			if value == pub.hex() {
				cur = map[string][]string{}
				found = cur
			}
			continue
		}
		if cur != nil {
			cur[key] = append(cur[key], value)
		}
	}
	if found == nil {
		t.Fatalf("peer %s not in device state", pub)
	}
	return found
}

// TestPeerConfigInstalled checks the security-relevant peer settings as
// wireguard-go reports them (plan §4): the preshared key is the pairing's
// wg_psk, and AllowedIPs is exactly the peer's derived /128, also after the
// peer is reconfigured.
func TestPeerConfigInstalled(t *testing.T) {
	a, _ := newTestTunnel(t)
	privB, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pubB := privB.PublicKey()

	for i := 0; i < 2; i++ { // the second AddPeer replaces the first
		psk, err := GeneratePresharedKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := a.AddPeer(PeerConfig{PublicKey: pubB, PresharedKey: psk, PersistentKeepalive: -1}); err != nil {
			t.Fatal(err)
		}
		got := peerUAPI(t, a, pubB)
		if want := []string{psk.hex()}; !slices.Equal(got["preshared_key"], want) {
			t.Fatalf("round %d: device preshared_key does not match the configured key", i)
		}
		if want := []string{DerivePrefix(pubB).String()}; !slices.Equal(got["allowed_ip"], want) {
			t.Fatalf("round %d: allowed_ip = %v, want exactly %v", i, got["allowed_ip"], want)
		}
	}
}

// TestAddPeerRequiresPSK checks that a peer without a preshared key is
// rejected rather than silently configured without one.
func TestAddPeerRequiresPSK(t *testing.T) {
	a, _ := newTestTunnel(t)
	priv, err := GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(PeerConfig{PublicKey: priv.PublicKey()}); err == nil {
		t.Fatal("AddPeer without a preshared key succeeded")
	}
}

// TestPSKMismatch checks that the preshared key really takes part in the
// handshake: with different keys on the two sides no handshake completes.
// The control at the end fixes the key and requires the same pair to
// connect, so the first half cannot pass for an unrelated reason.
func TestPSKMismatch(t *testing.T) {
	a, pubA := newTestTunnel(t)
	b, pubB := newTestTunnel(t)
	pskA, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	pskB, err := GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	peerOnB := PeerConfig{PublicKey: pubA, PresharedKey: pskB,
		Endpoint: netip.AddrPortFrom(loopback, a.LocalPort()), PersistentKeepalive: -1}
	peerOnA := PeerConfig{PublicKey: pubB, PresharedKey: pskA,
		Endpoint: netip.AddrPortFrom(loopback, b.LocalPort())}
	if err := b.AddPeer(peerOnB); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(peerOnA); err != nil { // keepalive: A initiates now
		t.Fatal(err)
	}
	serveHTTP(t, b, "control body")

	// A sends its initiation at once and retries every 5s. On loopback a
	// matching key completes the handshake in milliseconds, so 2s with no
	// handshake on either side shows the mismatch was rejected.
	time.Sleep(2 * time.Second)
	for _, side := range []struct {
		tun  *Tunnel
		peer PublicKey
	}{{a, pubB}, {b, pubA}} {
		st, err := side.tun.PeerStats(side.peer)
		if err != nil {
			t.Fatal(err)
		}
		if !st.LastHandshake.IsZero() {
			t.Fatal("handshake completed although the preshared keys differ")
		}
	}

	// Control: with the same key on both sides the pair connects.
	peerOnB.PresharedKey = pskA
	if err := b.AddPeer(peerOnB); err != nil {
		t.Fatal(err)
	}
	if got := getWithin(t, a, b, 15*time.Second); got != "control body" {
		t.Fatalf("control: body = %q", got)
	}
}

// getWithin is like get but retries until timeout, for cases where the
// handshake is expected only after WireGuard's next retry.
func getWithin(t *testing.T, a, b *Tunnel, timeout time.Duration) string {
	t.Helper()
	client := &http.Client{
		Transport: &http.Transport{DialContext: a.Net().DialContext},
		Timeout:   timeout,
	}
	defer client.CloseIdleConnections()
	url := "http://" + netip.AddrPortFrom(b.Address(), 8000).String() + "/"
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}
