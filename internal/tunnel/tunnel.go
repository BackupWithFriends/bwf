package tunnel

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/netstack"
	"golang.zx2c4.com/wireguard/device"
)

// DefaultMTU is the tunnel MTU used when Config.MTU is 0. 1280 is the IPv6
// minimum and survives almost any path, including PPPoE and nested tunnels.
const DefaultMTU = 1280

// DefaultPersistentKeepalive is used when PeerConfig.PersistentKeepalive is
// 0. It keeps NAT mappings open on both sides (plan §7).
const DefaultPersistentKeepalive = 25 * time.Second

// Config configures a Tunnel.
type Config struct {
	// PrivateKey is the box key. Required.
	PrivateKey PrivateKey
	// ListenPort is the UDP port for WireGuard and probes; 0 picks a
	// random port (useful in tests). The plan's default is 41820.
	ListenPort uint16
	// MTU of the tunnel interface; 0 means DefaultMTU.
	MTU int
	// Logger receives wireguard-go's log lines: verbose lines at Debug
	// level, errors at Error level. nil discards them.
	Logger *slog.Logger
}

// PeerConfig describes one partner box.
type PeerConfig struct {
	// PublicKey is the partner's box key. Required.
	PublicKey PublicKey
	// PresharedKey is the pairing's wg_psk (plan §4). Required: every
	// pairing has one, so AddPeer rejects the all-zero key (which
	// wireguard-go would treat as "no preshared key").
	PresharedKey PresharedKey
	// Endpoint is the partner's UDP address, if known. The zero value means
	// none: WireGuard then waits for the partner to contact us.
	Endpoint netip.AddrPort
	// Candidates is an alternative to Endpoint: several addresses the
	// partner may be reachable at, in order of preference. WireGuard sends
	// to all of them until one answers with an authenticated packet, and
	// then uses only that one (see Endpoint in bind.go). The list is
	// normalised with NormalizeCandidates. Setting both Endpoint and
	// Candidates is an error.
	Candidates []netip.AddrPort
	// PersistentKeepalive is the keepalive interval, rounded down to whole
	// seconds. 0 means DefaultPersistentKeepalive; a negative value
	// disables keepalives.
	PersistentKeepalive time.Duration
}

// PeerStats is a snapshot of a peer's state as reported by wireguard-go.
type PeerStats struct {
	// Endpoint is the partner's current UDP address; zero if none, and
	// zero while a candidate set is installed.
	Endpoint netip.AddrPort
	// Candidates is the installed candidate set while WireGuard is still
	// sending to every candidate. It is nil once an authenticated packet
	// has arrived (Endpoint is then that packet's source address) and when
	// a single address was configured. A zero Endpoint with non-empty
	// Candidates means "probing, nothing authenticated yet".
	Candidates []netip.AddrPort
	// LastHandshake is the time of the last completed handshake; zero if
	// there has been none. It is a wall-clock time without a monotonic
	// reading (wireguard-go reports Unix seconds and nanoseconds), so its
	// age jumps when the system clock is stepped. Code that measures how
	// old a handshake is should note when the value changes on its own
	// monotonic clock instead (see the daemon's handshake tracker).
	LastHandshake time.Time
	// RxBytes and TxBytes count bytes received from and sent to the peer.
	RxBytes uint64
	TxBytes uint64
	// PersistentKeepalive is the peer's keepalive interval; 0 when
	// keepalives are off.
	PersistentKeepalive time.Duration
}

// Tunnel is one userspace WireGuard device on an in-process network stack.
//
// The netstack has exactly one address, the box's derived IPv6 address
// (plan §4), and it is not connected to the host network: the only way in
// or out is through WireGuard peers, and each peer may only use its own
// derived /128.
//
// Crossed handshakes. If both boxes send a handshake initiation at nearly
// the same moment, each one answers the other's initiation, which replaces
// its own pending initiation (noise-protocol.go: the handshake state goes
// from "initiation created" to "response created"). Each response then
// arrives at a box that is no longer waiting for it and is rejected
// (ConsumeMessageResponse requires "initiation created"). Neither side has
// a confirmed session, and both retry after RekeyTimeout (5 s) plus up to
// 334 ms of random jitter, which almost always separates them. This cannot
// be fixed cleanly from outside wireguard-go:
//
//   - the stall cannot be shortened: SendHandshakeInitiation refuses to
//     send again within RekeyTimeout of the previous initiation, whatever
//     triggers it (send.go), and there is no UAPI to reset that;
//   - preventing the crossing means one side holding back its initiation,
//     but initiations are triggered by any outgoing packet, and hole
//     punching (plan §7.2) needs both sides to send;
//   - dropping or delaying one side's incoming initiation in the bind
//     would mean parsing WireGuard messages here and guessing about
//     packet loss: if the other initiation was lost (common while NAT
//     holes are being opened), holding back turns a handshake that would
//     have succeeded at once into the same 5 s stall.
//
// So the tunnel does nothing special. The cost is a one-off delay of about
// 5 s when both boxes start talking at once. A caller that controls both
// sides (tests, or the daemon when it kicks a handshake) can avoid it by
// letting one side go first, for example the side with the smaller public
// key, and the other side wait a second.
type Tunnel struct {
	addr      netip.Addr
	tnet      *netstack.Net
	bind      *SharedBind
	dev       *device.Device
	closeOnce sync.Once
	watch     handshakeWatcher // see watch.go
}

// New creates the netstack and the WireGuard device, configures the private
// key and listen port, and brings the device up.
func New(cfg Config) (*Tunnel, error) {
	if cfg.PrivateKey.IsZero() {
		return nil, errors.New("tunnel: private key is required")
	}
	mtu := cfg.MTU
	if mtu == 0 {
		mtu = DefaultMTU
	}

	addr := DeriveAddress(cfg.PrivateKey.PublicKey())

	// No DNS servers: names are never resolved inside the tunnel.
	tdev, tnet, err := netstack.CreateNetTUN([]netip.Addr{addr}, nil, mtu)
	if err != nil {
		return nil, fmt.Errorf("tunnel: create netstack: %w", err)
	}

	bind := NewSharedBind()
	// NewDevice takes ownership of tdev and bind; dev.Close closes both.
	dev := device.NewDevice(tdev, bind, newDeviceLogger(cfg.Logger))

	// The private key goes in its own UAPI call so that its error, which
	// could in principle echo the input, is never wrapped into our error.
	if err := dev.IpcSet("private_key=" + cfg.PrivateKey.hex() + "\n"); err != nil {
		dev.Close()
		bind.Shutdown()
		return nil, errors.New("tunnel: setting device private key failed")
	}
	if err := dev.IpcSet(fmt.Sprintf("listen_port=%d\n", cfg.ListenPort)); err != nil {
		dev.Close()
		bind.Shutdown()
		return nil, fmt.Errorf("tunnel: listen on UDP port %d: %w", cfg.ListenPort, err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		bind.Shutdown()
		return nil, fmt.Errorf("tunnel: bring device up: %w", err)
	}

	// netstack signals "interface up" as soon as it is created, and
	// wireguard-go reacts on its own goroutine, ignoring errors. That can
	// race with the calls above: if opening the requested port fails there,
	// wireguard-go silently falls back to a random port. A fixed port is a
	// promise to the user and the rendezvous, so check that we got it.
	if got := bind.LocalPort(); got == 0 || (cfg.ListenPort != 0 && got != cfg.ListenPort) {
		dev.Close()
		bind.Shutdown()
		return nil, fmt.Errorf("tunnel: could not listen on UDP port %d (got %d)", cfg.ListenPort, got)
	}

	t := &Tunnel{addr: addr, tnet: tnet, bind: bind, dev: dev}
	t.watch.init()
	return t, nil
}

// newDeviceLogger adapts an slog.Logger to wireguard-go's logger.
func newDeviceLogger(l *slog.Logger) *device.Logger {
	if l == nil {
		return &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf}
	}
	l = l.With("component", "wireguard")
	return &device.Logger{
		Verbosef: func(format string, args ...any) { l.Debug(fmt.Sprintf(format, args...)) },
		Errorf:   func(format string, args ...any) { l.Error(fmt.Sprintf(format, args...)) },
	}
}

// Address returns this box's tunnel address.
func (t *Tunnel) Address() netip.Addr { return t.addr }

// Net returns the in-process network stack, for listening and dialling
// inside the tunnel.
func (t *Tunnel) Net() *netstack.Net { return t.tnet }

// Bind returns the shared UDP bind, for sending and receiving probes.
func (t *Tunnel) Bind() *SharedBind { return t.bind }

// LocalPort returns the actual UDP port in use (useful when ListenPort was
// 0). It returns 0 after Close.
func (t *Tunnel) LocalPort() uint16 { return t.bind.LocalPort() }

// AddPeer adds a peer, or replaces the configuration of an existing peer
// with the same public key. The peer's AllowedIPs is set to exactly its
// derived /128 (plan §4).
func (t *Tunnel) AddPeer(p PeerConfig) error {
	if p.PublicKey.IsZero() {
		return errors.New("tunnel: peer public key is required")
	}
	if p.PresharedKey.IsZero() {
		return errors.New("tunnel: peer preshared key is required")
	}
	if p.Endpoint.IsValid() && len(p.Candidates) > 0 {
		return errors.New("tunnel: set either Endpoint or Candidates, not both")
	}
	// Check the candidates before touching the device, so that a bad list
	// never leaves a half-configured peer behind.
	var cands []netip.AddrPort
	switch {
	case len(p.Candidates) > 0:
		var err error
		if cands, err = NormalizeCandidates(p.Candidates); err != nil {
			return err
		}
	case p.Endpoint.IsValid():
		var err error
		if cands, err = NormalizeCandidates([]netip.AddrPort{p.Endpoint}); err != nil {
			return err
		}
	}

	keepalive := p.PersistentKeepalive
	switch {
	case keepalive == 0:
		keepalive = DefaultPersistentKeepalive
	case keepalive < 0:
		keepalive = 0 // 0 disables keepalives in the UAPI.
	}

	// Lines must not be blank: a blank line ends the UAPI operation.
	var b strings.Builder
	fmt.Fprintf(&b, "public_key=%s\n", p.PublicKey.hex())
	// The UAPI wants hex. Use the explicit hex method: PresharedKey's
	// Format method would print the redaction placeholder for %x.
	fmt.Fprintf(&b, "preshared_key=%s\n", p.PresharedKey.hex())
	if len(cands) > 0 {
		fmt.Fprintf(&b, "endpoint=%s\n", joinAddrPorts(cands))
	}
	fmt.Fprintf(&b, "persistent_keepalive_interval=%d\n", int(keepalive/time.Second))
	b.WriteString("replace_allowed_ips=true\n")
	fmt.Fprintf(&b, "allowed_ip=%s\n", DerivePrefix(p.PublicKey))

	if err := t.dev.IpcSet(b.String()); err != nil {
		// The config holds the preshared key, so it is not included.
		return fmt.Errorf("tunnel: add peer %s failed", p.PublicKey)
	}
	return nil
}

// RemovePeer removes a peer. Removing an unknown peer is not an error.
func (t *Tunnel) RemovePeer(pub PublicKey) error {
	if err := t.dev.IpcSet(fmt.Sprintf("public_key=%s\nremove=true\n", pub.hex())); err != nil {
		return fmt.Errorf("tunnel: remove peer %s: %w", pub, err)
	}
	return nil
}

// SetPeerCandidates replaces the UDP address(es) of an existing peer with
// cands, in order of preference (normalised with NormalizeCandidates). With
// more than one address WireGuard sends to all of them until one answers
// with an authenticated packet, and then sticks to that one.
//
// Installing addresses overrides whatever endpoint WireGuard learned by
// roaming, so the daemon does this only while the tunnel is down
// (contracts §13.3). If a confirmed address stops working, calling
// SetPeerCandidates again makes WireGuard fan out to all candidates once
// more.
//
// If the peer has persistent keepalives enabled, SetPeerCandidates also
// makes WireGuard send a keepalive, which starts a handshake to every
// candidate when there is no session. Without this, a peer whose handshake
// attempts have given up (after about 90 s) would stay silent until the
// next outgoing packet. A peer with keepalives disabled is not kicked; the
// caller then has to send traffic itself.
//
// wireguard-go sends at most one handshake initiation per RekeyTimeout
// (5 s). If one was sent in the last 5 s (to the old addresses), the new
// candidates get the next one, up to about 5.3 s later. So a newly added
// peer should get its candidates in AddPeer, not right after it.
//
// It returns ErrUnknownPeer if pub is not configured. There is no way to
// clear a peer's address, so an empty cands is an error.
func (t *Tunnel) SetPeerCandidates(pub PublicKey, cands []netip.AddrPort) error {
	cands, err := NormalizeCandidates(cands)
	if err != nil {
		return err
	}
	// "update_only=true" below silently does nothing for an unknown peer,
	// so look first. (A peer removed between the two calls is also not
	// recreated, which is what we want.)
	all, err := t.allPeers()
	if err != nil {
		return err
	}
	cur, ok := all[pub]
	if !ok {
		return ErrUnknownPeer
	}

	var b strings.Builder
	fmt.Fprintf(&b, "public_key=%s\n", pub.hex())
	b.WriteString("update_only=true\n")
	fmt.Fprintf(&b, "endpoint=%s\n", joinAddrPorts(cands))
	if cur.keepaliveSecs > 0 {
		// wireguard-go sends an immediate keepalive when an IpcSet turns
		// the persistent keepalive from off to on (device/uapi.go,
		// "pkaOn"). Turning it off and back on to the same value in one
		// operation uses exactly that documented behaviour as a kick.
		b.WriteString("persistent_keepalive_interval=0\n")
		fmt.Fprintf(&b, "persistent_keepalive_interval=%d\n", cur.keepaliveSecs)
	}
	if err := t.dev.IpcSet(b.String()); err != nil {
		return fmt.Errorf("tunnel: set addresses of peer %s: %w", pub, err)
	}
	return nil
}

// SetPeerKeepalive sets a known peer's persistent keepalive: 0 turns it
// off (contracts §24.5.6). It returns ErrUnknownPeer for an unknown peer
// (checked first, as SetPeerCandidates does, because update_only is
// silently a no-op). Turning it on from 0 makes wireguard-go send a
// keepalive at once ("pkaOn"), which starts a handshake to the installed
// candidates. d is rounded down to whole seconds.
func (t *Tunnel) SetPeerKeepalive(pub PublicKey, d time.Duration) error {
	if d < 0 {
		d = 0
	}
	secs := int64(d / time.Second)
	if secs > 65535 {
		secs = 65535
	}
	all, err := t.allPeers()
	if err != nil {
		return err
	}
	if _, ok := all[pub]; !ok {
		return ErrUnknownPeer
	}
	cmd := fmt.Sprintf("public_key=%s\nupdate_only=true\npersistent_keepalive_interval=%d\n", pub.hex(), secs)
	if err := t.dev.IpcSet(cmd); err != nil {
		return fmt.Errorf("tunnel: set keepalive of peer %s: %w", pub, err)
	}
	return nil
}

// ErrUnknownPeer is returned for a peer that is not configured.
var ErrUnknownPeer = errors.New("tunnel: unknown peer")

// PeerStats returns a snapshot of one peer's state.
func (t *Tunnel) PeerStats(pub PublicKey) (PeerStats, error) {
	all, err := t.allPeers()
	if err != nil {
		return PeerStats{}, err
	}
	p, ok := all[pub]
	if !ok {
		return PeerStats{}, ErrUnknownPeer
	}
	return p.stats, nil
}

// peerState is one peer's section of the UAPI "get" output: the public
// PeerStats plus settings we need internally.
type peerState struct {
	stats         PeerStats
	keepaliveSecs int // persistent_keepalive_interval; 0 means disabled
}

// allPeers parses the UAPI "get" output for every peer. The output is
// "key=value" lines; device-level keys come first, and each "public_key="
// line starts a new peer section.
func (t *Tunnel) allPeers() (map[PublicKey]peerState, error) {
	out, err := t.dev.IpcGet()
	if err != nil {
		return nil, fmt.Errorf("tunnel: read device state: %w", err)
	}

	peers := make(map[PublicKey]peerState)
	var (
		cur      *peerState // nil while still in the device section
		curKey   PublicKey
		hsSec    int64
		hsNsec   int64
		finalize = func() {
			if cur == nil {
				return
			}
			if hsSec != 0 || hsNsec != 0 {
				cur.stats.LastHandshake = time.Unix(hsSec, hsNsec)
			}
			cur.stats.PersistentKeepalive = time.Duration(cur.keepaliveSecs) * time.Second
			peers[curKey] = *cur
		}
	)

	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		if key == "public_key" {
			finalize()
			pk, err := parseHexPublicKey(value)
			if err != nil {
				return nil, err
			}
			cur, curKey, hsSec, hsNsec = &peerState{}, pk, 0, 0
			continue
		}
		if cur == nil {
			continue // device-level key such as private_key; ignored.
		}
		var err error
		switch key {
		case "endpoint":
			cur.stats.Endpoint, cur.stats.Candidates = parseUAPIEndpoint(value)
		case "last_handshake_time_sec":
			hsSec, err = strconv.ParseInt(value, 10, 64)
		case "last_handshake_time_nsec":
			hsNsec, err = strconv.ParseInt(value, 10, 64)
		case "rx_bytes":
			cur.stats.RxBytes, err = strconv.ParseUint(value, 10, 64)
		case "tx_bytes":
			cur.stats.TxBytes, err = strconv.ParseUint(value, 10, 64)
		case "persistent_keepalive_interval":
			cur.keepaliveSecs, err = strconv.Atoi(value)
		}
		if err != nil {
			return nil, fmt.Errorf("tunnel: parse %s=%q: %w", key, value, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("tunnel: read device state: %w", err)
	}
	finalize()
	return peers, nil
}

// parseUAPIEndpoint interprets a UAPI "endpoint=" value: one address (the
// configured or last authenticated one) or a comma-separated candidate set
// (Endpoint.DstToString). Unparsable values are ignored, as in M0.
func parseUAPIEndpoint(value string) (single netip.AddrPort, cands []netip.AddrPort) {
	if !strings.Contains(value, ",") {
		if ap, err := netip.ParseAddrPort(value); err == nil {
			return ap, nil
		}
		return netip.AddrPort{}, nil
	}
	for _, part := range strings.Split(value, ",") {
		if ap, err := netip.ParseAddrPort(part); err == nil {
			cands = append(cands, ap)
		}
	}
	return netip.AddrPort{}, cands
}

// Close shuts down the device, the netstack and the UDP sockets. It is safe
// to call more than once.
func (t *Tunnel) Close() error {
	t.closeOnce.Do(func() {
		t.watch.close()
		t.dev.Close()
		// dev.Close closed the bind, which parks its sockets (bind.go);
		// release them and the port.
		t.bind.Shutdown()
	})
	return nil
}
