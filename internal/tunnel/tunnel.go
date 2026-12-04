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

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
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
	// PersistentKeepalive is the keepalive interval, rounded down to whole
	// seconds. 0 means DefaultPersistentKeepalive; a negative value
	// disables keepalives.
	PersistentKeepalive time.Duration
}

// PeerStats is a snapshot of a peer's state as reported by wireguard-go.
type PeerStats struct {
	// Endpoint is the partner's current UDP address; zero if none.
	Endpoint netip.AddrPort
	// LastHandshake is the time of the last completed handshake; zero if
	// there has been none.
	LastHandshake time.Time
	// RxBytes and TxBytes count bytes received from and sent to the peer.
	RxBytes uint64
	TxBytes uint64
}

// Tunnel is one userspace WireGuard device on an in-process network stack.
//
// The netstack has exactly one address, the box's derived IPv6 address
// (plan §4), and it is not connected to the host network: the only way in
// or out is through WireGuard peers, and each peer may only use its own
// derived /128.
type Tunnel struct {
	addr      netip.Addr
	tnet      *netstack.Net
	bind      *SharedBind
	dev       *device.Device
	closeOnce sync.Once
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
		return nil, errors.New("tunnel: setting device private key failed")
	}
	if err := dev.IpcSet(fmt.Sprintf("listen_port=%d\n", cfg.ListenPort)); err != nil {
		dev.Close()
		return nil, fmt.Errorf("tunnel: listen on UDP port %d: %w", cfg.ListenPort, err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("tunnel: bring device up: %w", err)
	}

	// netstack signals "interface up" as soon as it is created, and
	// wireguard-go reacts on its own goroutine, ignoring errors. That can
	// race with the calls above: if opening the requested port fails there,
	// wireguard-go silently falls back to a random port. A fixed port is a
	// promise to the user and the rendezvous, so check that we got it.
	if got := bind.LocalPort(); got == 0 || (cfg.ListenPort != 0 && got != cfg.ListenPort) {
		dev.Close()
		return nil, fmt.Errorf("tunnel: could not listen on UDP port %d (got %d)", cfg.ListenPort, got)
	}

	return &Tunnel{addr: addr, tnet: tnet, bind: bind, dev: dev}, nil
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
	if p.Endpoint.IsValid() {
		fmt.Fprintf(&b, "endpoint=%s\n", unmapAddrPort(p.Endpoint))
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

// ErrUnknownPeer is returned by PeerStats for a peer that is not configured.
var ErrUnknownPeer = errors.New("tunnel: unknown peer")

// PeerStats returns a snapshot of one peer's state.
func (t *Tunnel) PeerStats(pub PublicKey) (PeerStats, error) {
	all, err := t.allPeerStats()
	if err != nil {
		return PeerStats{}, err
	}
	s, ok := all[pub]
	if !ok {
		return PeerStats{}, ErrUnknownPeer
	}
	return s, nil
}

// allPeerStats parses the UAPI "get" output for every peer. The output is
// "key=value" lines; device-level keys come first, and each "public_key="
// line starts a new peer section.
func (t *Tunnel) allPeerStats() (map[PublicKey]PeerStats, error) {
	out, err := t.dev.IpcGet()
	if err != nil {
		return nil, fmt.Errorf("tunnel: read device state: %w", err)
	}

	stats := make(map[PublicKey]PeerStats)
	var (
		cur      *PeerStats // nil while still in the device section
		curKey   PublicKey
		hsSec    int64
		hsNsec   int64
		finalize = func() {
			if cur == nil {
				return
			}
			if hsSec != 0 || hsNsec != 0 {
				cur.LastHandshake = time.Unix(hsSec, hsNsec)
			}
			stats[curKey] = *cur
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
			cur, curKey, hsSec, hsNsec = &PeerStats{}, pk, 0, 0
			continue
		}
		if cur == nil {
			continue // device-level key such as private_key; ignored.
		}
		var err error
		switch key {
		case "endpoint":
			if ap, err := netip.ParseAddrPort(value); err == nil {
				cur.Endpoint = ap
			}
		case "last_handshake_time_sec":
			hsSec, err = strconv.ParseInt(value, 10, 64)
		case "last_handshake_time_nsec":
			hsNsec, err = strconv.ParseInt(value, 10, 64)
		case "rx_bytes":
			cur.RxBytes, err = strconv.ParseUint(value, 10, 64)
		case "tx_bytes":
			cur.TxBytes, err = strconv.ParseUint(value, 10, 64)
		}
		if err != nil {
			return nil, fmt.Errorf("tunnel: parse %s=%q: %w", key, value, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("tunnel: read device state: %w", err)
	}
	finalize()
	return stats, nil
}

// Close shuts down the device, the netstack and the UDP sockets. It is safe
// to call more than once.
func (t *Tunnel) Close() error {
	t.closeOnce.Do(t.dev.Close)
	return nil
}
