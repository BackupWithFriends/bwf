package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/backupwithfriends/bwf/internal/echo"
)

// ProbeHandler receives rendezvous echo packets (plan §5.1) that arrive on
// the shared WireGuard socket. src is the sender's address with any
// IPv4-mapped IPv6 address unmapped. payload is a private copy that the
// handler may keep.
//
// The handler is called synchronously on a WireGuard receive goroutine, so
// it must return quickly: hand the packet to a channel or similar and do the
// real work elsewhere. It may call SharedBind.SendProbe.
type ProbeHandler func(src netip.AddrPort, payload []byte)

// SharedBind is a wireguard-go conn.Bind that owns one UDP socket per
// address family and shares it between WireGuard and our rendezvous probes
// (plan §7.1):
//
//   - packets that start with echo.Magic are given to the ProbeHandler and
//     are never seen by WireGuard;
//   - every other packet is given to WireGuard;
//   - SendProbe sends from the same socket, so the rendezvous sees the same
//     public address and port that peers will see for WireGuard traffic.
//
// For simplicity and auditability SharedBind uses a batch size of 1: each
// receive call returns at most one packet and each socket write sends one
// packet. Throughput for backup traffic over home links does not need the
// GSO/GRO and recvmmsg optimisations of wireguard-go's StdNetBind.
//
// wireguard-go calls Close and then Open again on every BindUpdate: when
// the listen port changes, but also when the device comes up and when the
// netstack reports the interface up, with the same port. Closing the
// sockets there would release the port for a moment, and another program
// that takes it in that gap leaves the device with no socket at all
// (wireguard-go only logs "Unable to update bind"). So Close parks the
// sockets instead: it wakes and retires every receive func of the old
// generation, and an Open for the same port
// takes the parked sockets back. An Open for another port, or for port 0
// (a new random port), closes them and opens new ones. Shutdown closes parked sockets for good; the Tunnel
// calls it after the device is closed.
//
// All methods are safe for concurrent use.
type SharedBind struct {
	// mu guards the sockets and the port. It is never held while blocking
	// on a socket read or while calling the probe handler.
	mu   sync.RWMutex
	v4   *net.UDPConn // nil if closed or if IPv4 is unavailable
	v6   *net.UDPConn // nil if closed or if IPv6 is unavailable
	port uint16       // actual local port while open, 0 when closed

	// gen counts Close calls. A receive func belongs to the generation of
	// the Open that made it and returns net.ErrClosed once gen moves on.
	gen uint64
	// parkedV4, parkedV6 and parkedPort hold the sockets of the last
	// Close until the next Open takes them back or Shutdown closes them.
	parkedV4, parkedV6 *net.UDPConn
	parkedPort         uint16

	handlerMu sync.RWMutex
	handler   ProbeHandler
}

// Compile-time check that SharedBind implements conn.Bind.
var _ conn.Bind = (*SharedBind)(nil)

// NewSharedBind returns a closed SharedBind. wireguard-go opens it when the
// device is brought up.
func NewSharedBind() *SharedBind {
	return &SharedBind{}
}

// SetProbeHandler registers h to receive probe packets. A nil h discards
// probe packets (they are still kept away from WireGuard).
func (b *SharedBind) SetProbeHandler(h ProbeHandler) {
	b.handlerMu.Lock()
	b.handler = h
	b.handlerMu.Unlock()
}

// LocalPort returns the UDP port the bind is listening on, or 0 if it is
// closed. When both families are open they share this port.
func (b *SharedBind) LocalPort() uint16 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.port
}

// Open implements conn.Bind. It listens on port for udp4 and udp6. If port
// is 0 a random port is chosen and, where possible, both families use the
// same port. A family whose sockets cannot be created at all on this host is
// skipped; any other failure is an error. At least one family must open.
func (b *SharedBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.v4 != nil || b.v6 != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}

	var v4, v6 *net.UDPConn
	var actual uint16
	if port != 0 && port == b.parkedPort {
		// Same port as before the last Close: reuse the sockets, so the
		// port is never released (see the SharedBind comment). Port 0
		// asks for a new random port (roaming, listen_port=0), so it
		// does not reuse them.
		v4, v6, actual = b.parkedV4, b.parkedV6, b.parkedPort
		b.parkedV4, b.parkedV6, b.parkedPort = nil, nil, 0
		for _, c := range []*net.UDPConn{v4, v6} {
			if c != nil {
				c.SetReadDeadline(time.Time{}) // undo the wake-up of Close
			}
		}
	} else {
		b.closeParkedLocked()
		var err error
		v4, v6, actual, err = openSockets(port)
		if err != nil {
			return nil, 0, err
		}
	}
	b.v4, b.v6, b.port = v4, v6, actual

	// Each receive func captures the socket and the generation of this
	// Open call. After Close the generation has moved on, so a stale
	// receive func only ever returns net.ErrClosed, even when a later Open
	// reuses its socket.
	var fns []conn.ReceiveFunc
	if v4 != nil {
		fns = append(fns, b.makeReceiveFunc(v4, b.gen))
	}
	if v6 != nil {
		fns = append(fns, b.makeReceiveFunc(v6, b.gen))
	}
	return fns, actual, nil
}

// maxPortTries bounds how often Open retries a random port that turned out
// to be free for IPv4 but taken for IPv6. StdNetBind uses the same bound.
const maxPortTries = 100

// openSockets opens the udp4 and udp6 sockets for Open. See Open for the
// rules.
func openSockets(port uint16) (v4, v6 *net.UDPConn, actual uint16, err error) {
	for try := 0; ; try++ {
		var err4, err6 error

		v4, err4 = listenUDP("udp4", port)
		p := port
		if v4 != nil {
			p = localPort(v4)
		}
		// IPv6 tries the IPv4 port so both families share one port. Go
		// sets IPV6_V6ONLY on "udp6" sockets, so the two do not collide.
		v6, err6 = listenUDP("udp6", p)
		if v6 != nil && v4 == nil {
			p = localPort(v6)
		}

		switch {
		case err4 == nil && err6 == nil:
			return v4, v6, p, nil

		case err4 != nil && err6 != nil:
			return nil, nil, 0, fmt.Errorf("tunnel: cannot open UDP port %d: %w", port, errors.Join(err4, err6))

		case err6 != nil: // IPv4 open, IPv6 failed.
			if !familyAvailable("udp6") {
				return v4, nil, p, nil
			}
			v4.Close()
			// With a random port, the port IPv4 picked may simply be in
			// use for IPv6. Pick another one.
			if port == 0 && try < maxPortTries {
				continue
			}
			return nil, nil, 0, fmt.Errorf("tunnel: cannot open UDP port %d for IPv6: %w", p, err6)

		default: // IPv6 open, IPv4 failed.
			if !familyAvailable("udp4") {
				return nil, v6, p, nil
			}
			v6.Close()
			return nil, nil, 0, fmt.Errorf("tunnel: cannot open UDP port %d for IPv4: %w", port, err4)
		}
	}
}

// socketBufferSize is the kernel send and receive buffer size requested for
// the shared sockets. It matches wireguard-go's StdNetBind
// (conn/controlfns.go). With the kernel default (about 208 KiB on Linux) a
// busy transfer overflows the receive queue: WireGuard data and probe
// responses are dropped and TCP inside the tunnel slows to a crawl.
const socketBufferSize = 7 << 20

// listenUDP listens on all addresses of one family ("udp4" or "udp6").
func listenUDP(network string, port uint16) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: listenControl}
	pc, err := lc.ListenPacket(context.Background(), network, ":"+strconv.Itoa(int(port)))
	if err != nil {
		return nil, err
	}
	c := pc.(*net.UDPConn)
	// Best effort, like StdNetBind. The kernel may silently cap the size
	// (Linux: net.core.rmem_max / wmem_max). StdNetBind additionally tries
	// SO_RCVBUFFORCE, which needs CAP_NET_ADMIN; we do not, to stay within
	// the portable net package.
	_ = c.SetReadBuffer(socketBufferSize)
	_ = c.SetWriteBuffer(socketBufferSize)
	return c, nil
}

// localPort returns the local port of an open UDP socket.
func localPort(c *net.UDPConn) uint16 {
	return c.LocalAddr().(*net.UDPAddr).AddrPort().Port()
}

// familyAvailable reports whether this host can open any socket of the
// given network ("udp4" or "udp6"). It distinguishes "this family does not
// exist here" (tolerated) from "this port is taken" (an error).
func familyAvailable(network string) bool {
	c, err := net.ListenPacket(network, ":0")
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// makeReceiveFunc returns the conn.ReceiveFunc for one socket.
//
// Batch contract (BatchSize is 1): the func reads into packets[0], and for a
// WireGuard packet sets sizes[0] and eps[0] and returns 1. Probe packets are
// handled internally and the func keeps reading, so it never returns 0
// packets with a nil error. When the socket is closed it returns
// net.ErrClosed, which tells wireguard-go to stop the receive goroutine;
// so it does once the bind was closed after this func's Open (gen), even
// though the socket itself may be parked and reused (see SharedBind).
func (b *SharedBind) makeReceiveFunc(c *net.UDPConn, gen uint64) conn.ReceiveFunc {
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		for {
			if b.stale(gen) {
				return 0, net.ErrClosed
			}
			n, src, err := c.ReadFromUDPAddrPort(packets[0])
			if b.stale(gen) {
				// Woken by Close, or a packet read during it: this
				// generation is over and the packet is dropped.
				return 0, net.ErrClosed
			}
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return 0, net.ErrClosed
				}
				return 0, err
			}
			src = unmapAddrPort(src)
			payload := packets[0][:n]

			if echo.IsProbe(payload) {
				b.deliverProbe(src, payload)
				continue
			}

			sizes[0] = n
			// A fresh Endpoint per packet: wireguard-go may store it on
			// the peer, so it must not be reused or mutated later.
			eps[0] = &Endpoint{AddrPort: src}
			return 1, nil
		}
	}
}

// deliverProbe gives a copy of a probe packet to the registered handler.
func (b *SharedBind) deliverProbe(src netip.AddrPort, payload []byte) {
	b.handlerMu.RLock()
	h := b.handler
	b.handlerMu.RUnlock()
	if h == nil {
		return
	}
	// The receive buffer belongs to wireguard-go and is reused for the next
	// packet, so the handler gets its own copy.
	h(src, append([]byte(nil), payload...))
}

// stale reports whether the bind was closed since generation gen opened.
func (b *SharedBind) stale(gen uint64) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.gen != gen
}

// Close implements conn.Bind. Every outstanding receive func returns
// net.ErrClosed, and sends fail with net.ErrClosed until the next Open.
// The sockets are parked, not closed, so that an Open for the same port
// gets them back (see SharedBind); Shutdown closes them. Closing a closed
// bind is not an error.
func (b *SharedBind) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.v4 == nil && b.v6 == nil {
		return nil
	}
	b.gen++
	b.closeParkedLocked() // an older park, if any (cannot normally happen)
	b.parkedV4, b.parkedV6, b.parkedPort = b.v4, b.v6, b.port
	// Wake every receive func blocked in a read; it sees the new gen.
	var errs []error
	for _, c := range []*net.UDPConn{b.v4, b.v6} {
		if c != nil {
			errs = append(errs, c.SetReadDeadline(time.Now()))
		}
	}
	b.v4, b.v6, b.port = nil, nil, 0
	return errors.Join(errs...)
}

// Shutdown closes the bind and its parked sockets for good, releasing the
// port. The bind may still be opened again afterwards (with new sockets).
func (b *SharedBind) Shutdown() error {
	err := b.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	return errors.Join(err, b.closeParkedLocked())
}

// closeParkedLocked closes parked sockets, if any. b.mu must be held.
func (b *SharedBind) closeParkedLocked() error {
	var errs []error
	for _, c := range []*net.UDPConn{b.parkedV4, b.parkedV6} {
		if c != nil {
			errs = append(errs, c.Close())
		}
	}
	b.parkedV4, b.parkedV6, b.parkedPort = nil, nil, 0
	return errors.Join(errs...)
}

// SetMark implements conn.Bind. Firewall marks (Linux SO_MARK) are only
// needed to keep a kernel tunnel's own traffic out of the tunnel's routes.
// Our tunnel lives in a netstack with no host routes, so this is a no-op.
func (b *SharedBind) SetMark(mark uint32) error { return nil }

// BatchSize implements conn.Bind. See the SharedBind comment.
func (b *SharedBind) BatchSize() int { return 1 }

// Send implements conn.Bind. It writes every buffer in bufs, in order, to
// ep from the socket of ep's address family.
//
// For a candidate set (see Endpoint) it writes every buffer to every
// candidate, in candidate order. Candidates whose address family has no
// open socket, and candidates whose write fails, are skipped. Send returns
// nil if at least one candidate was written to, and otherwise all the
// failures joined. This is how WireGuard's handshake initiations and
// keepalives reach every candidate while none has answered.
func (b *SharedBind) Send(bufs [][]byte, ep conn.Endpoint) error {
	e, ok := ep.(*Endpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	if len(e.Candidates) == 0 {
		return b.sendTo(bufs, e.AddrPort)
	}

	var errs []error
	sent := false
	for _, dst := range e.Candidates {
		err := b.sendTo(bufs, dst)
		if errors.Is(err, net.ErrClosed) {
			// The whole bind is closed; the other candidates would fail
			// the same way.
			return err
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sent = true
	}
	if sent {
		return nil
	}
	return errors.Join(errs...)
}

// sendTo writes every buffer in bufs, in order, to one address.
func (b *SharedBind) sendTo(bufs [][]byte, dst netip.AddrPort) error {
	c, dst, err := b.socketFor(dst)
	if err != nil {
		return err
	}
	for _, buf := range bufs {
		if _, err := c.WriteToUDPAddrPort(buf, dst); err != nil {
			return err
		}
	}
	return nil
}

// SendProbe writes one probe packet to dst from the shared socket of dst's
// address family. payload should start with echo.Magic; SendProbe does not
// check, because the echo package owns the wire format.
func (b *SharedBind) SendProbe(dst netip.AddrPort, payload []byte) error {
	c, dst, err := b.socketFor(dst)
	if err != nil {
		return err
	}
	_, err = c.WriteToUDPAddrPort(payload, dst)
	return err
}

// socketFor picks the socket for dst's family and returns dst unmapped.
// It returns net.ErrClosed if the bind is closed.
func (b *SharedBind) socketFor(dst netip.AddrPort) (*net.UDPConn, netip.AddrPort, error) {
	dst = unmapAddrPort(dst)
	if !dst.IsValid() {
		return nil, dst, fmt.Errorf("tunnel: invalid destination %v", dst)
	}

	b.mu.RLock()
	v4, v6 := b.v4, b.v6
	b.mu.RUnlock()

	if v4 == nil && v6 == nil {
		return nil, dst, net.ErrClosed
	}
	if dst.Addr().Is4() {
		if v4 == nil {
			return nil, dst, fmt.Errorf("tunnel: no IPv4 socket for destination %v", dst)
		}
		return v4, dst, nil
	}
	if v6 == nil {
		return nil, dst, fmt.Errorf("tunnel: no IPv6 socket for destination %v", dst)
	}
	return v6, dst, nil
}

// ParseEndpoint implements conn.Bind. s is one address of the form
// "ip:port" or "[ipv6]:port", or a candidate set: several such addresses
// separated by commas, without spaces. Addresses are unmapped and
// duplicates removed, keeping the first occurrence (see NormalizeCandidates).
// One distinct address gives a plain single-address Endpoint.
//
// wireguard-go calls this for the UAPI "endpoint=" key, which is how
// Tunnel.AddPeer and Tunnel.SetPeerCandidates install a candidate set.
func (b *SharedBind) ParseEndpoint(s string) (conn.Endpoint, error) {
	parts := strings.Split(s, ",")
	cands := make([]netip.AddrPort, 0, len(parts))
	for _, part := range parts {
		ap, err := netip.ParseAddrPort(part)
		if err != nil {
			return nil, err
		}
		cands = append(cands, ap)
	}
	cands, err := NormalizeCandidates(cands)
	if err != nil {
		return nil, err
	}
	return newEndpoint(cands), nil
}

// MaxCandidates is the largest number of addresses in a candidate set.
// It leaves room for the daemon's set (the last confirmed address plus the
// partner's published candidates, contracts §13.3).
const MaxCandidates = 16

// NormalizeCandidates checks and normalises a list of peer addresses: each
// must be a valid address with a non-zero port and a specified (not
// 0.0.0.0 or ::) IP. IPv4-mapped IPv6 addresses are unmapped, and duplicates
// are removed, keeping the first occurrence so the caller's order (its
// preference) is kept. The result has 1 to MaxCandidates entries and never
// shares memory with cands.
func NormalizeCandidates(cands []netip.AddrPort) ([]netip.AddrPort, error) {
	out := make([]netip.AddrPort, 0, len(cands))
	seen := make(map[netip.AddrPort]bool, len(cands))
	for _, ap := range cands {
		ap = unmapAddrPort(ap)
		if !ap.IsValid() || ap.Port() == 0 || ap.Addr().IsUnspecified() {
			return nil, fmt.Errorf("tunnel: invalid peer address %v", ap)
		}
		if seen[ap] {
			continue
		}
		seen[ap] = true
		out = append(out, ap)
	}
	if len(out) == 0 {
		return nil, errors.New("tunnel: no peer address")
	}
	if len(out) > MaxCandidates {
		return nil, fmt.Errorf("tunnel: %d peer addresses, at most %d allowed", len(out), MaxCandidates)
	}
	return out, nil
}

// newEndpoint makes the Endpoint for a normalised, non-empty address list.
func newEndpoint(cands []netip.AddrPort) *Endpoint {
	if len(cands) == 1 {
		return &Endpoint{AddrPort: cands[0]}
	}
	return &Endpoint{AddrPort: cands[0], Candidates: cands}
}

// joinAddrPorts formats addresses as a comma-separated list, the form
// ParseEndpoint accepts and UAPI "get" prints for a candidate set.
func joinAddrPorts(aps []netip.AddrPort) string {
	strs := make([]string, len(aps))
	for i, ap := range aps {
		strs[i] = ap.String()
	}
	return strings.Join(strs, ",")
}

// unmapAddrPort turns an IPv4-mapped IPv6 address (::ffff:a.b.c.d) into a
// plain IPv4 address, so it is sent from and compared as IPv4.
func unmapAddrPort(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// Endpoint is a peer's UDP address as seen by SharedBind.
//
// It has two forms:
//
//   - a single address: Candidates is nil and AddrPort is the address.
//     Every endpoint made by the receive path has this form.
//   - a candidate set (plan §7.2, contracts §13): Candidates holds 2 to
//     MaxCandidates distinct, unmapped addresses in order of preference,
//     and AddrPort equals Candidates[0]. Send writes to all of them.
//
// No bookkeeping is needed to settle on the candidate that works.
// wireguard-go replaces a peer's endpoint with the endpoint of every
// authenticated packet it receives from that peer (valid handshake
// initiations and responses, and transport data; device/receive.go calls
// peer.SetEndpointFromPacket). Our receive func makes a fresh single-address
// Endpoint for each packet, so the first authenticated packet from one
// candidate replaces the set with that one address. That is ordinary
// WireGuard roaming, which also handles a later change of address.
//
// An Endpoint is never modified after it is made: wireguard-go may hold it
// and use it from several goroutines.
//
// Endpoint does not track a local source address (the "sticky socket"
// feature of StdNetBind on Linux); the kernel picks the source address.
type Endpoint struct {
	AddrPort   netip.AddrPort
	Candidates []netip.AddrPort
}

// Compile-time check that *Endpoint implements conn.Endpoint.
var _ conn.Endpoint = (*Endpoint)(nil)

// ClearSrc implements conn.Endpoint. There is no cached source to clear.
func (e *Endpoint) ClearSrc() {}

// SrcToString implements conn.Endpoint. No source address is tracked.
func (e *Endpoint) SrcToString() string { return "" }

// SrcIP implements conn.Endpoint. No source address is tracked.
func (e *Endpoint) SrcIP() netip.Addr { return netip.Addr{} }

// DstToString implements conn.Endpoint. For a candidate set it is the
// comma-separated list, which is what UAPI "get" prints for the peer.
func (e *Endpoint) DstToString() string {
	if len(e.Candidates) > 0 {
		return joinAddrPorts(e.Candidates)
	}
	return e.AddrPort.String()
}

// DstIP implements conn.Endpoint. For a candidate set it is the IP of the
// first candidate.
func (e *Endpoint) DstIP() netip.Addr { return e.AddrPort.Addr() }

// DstToBytes implements conn.Endpoint. wireguard-go uses these bytes as the
// source identity in mac2 cookie calculations, and only for endpoints of
// received packets, which are always single addresses. For a candidate set
// it returns the bytes of the first candidate.
func (e *Endpoint) DstToBytes() []byte {
	b, _ := e.AddrPort.MarshalBinary()
	return b
}
