package echo

import (
	"net"
	"net/netip"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// Answering from the right address.
//
// A server socket bound to the wildcard address (":41821") on a host with
// several addresses of one family lets the kernel pick the source of each
// answer by route, and that need not be the address the request was sent
// to. IPv6 hosts commonly have several (a static address plus a SLAAC or
// privacy address). The client then sees the answer come from an address
// it never talked to: its NAT or stateful firewall drops it, and the
// client's prober would reject it as spoofed anyway. Found in the VM lab:
// the rendezvous host had fdbf:5000:250::10 (static, in DNS) and a SLAAC
// address, answered from the SLAAC one, and no box ever saw an IPv6 answer.
//
// So on a wildcard socket the server asks the kernel for each request's
// destination address (IP_PKTINFO / IPV6_PKTINFO) and sends the answer from
// it. Where that is not supported (Windows), or the socket is bound to one
// address anyway, plain reads and writes are used.

// packetIO reads requests and writes answers. dst is the address a request
// was sent to, and the source to answer from; invalid means "let the
// kernel choose".
type packetIO interface {
	read(b []byte) (n int, src netip.AddrPort, dst netip.Addr, err error)
	write(b []byte, to netip.AddrPort, from netip.Addr) error
}

// newPacketIO returns the best packetIO for conn.
func newPacketIO(conn *net.UDPConn) packetIO {
	plain := plainIO{conn}
	local, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || local.IP != nil && !local.IP.IsUnspecified() {
		return plain // bound to one address: the kernel answers from it
	}
	if local.IP.To4() != nil { // "0.0.0.0": a udp4 socket
		p := ipv4.NewPacketConn(conn)
		if p.SetControlMessage(ipv4.FlagDst, true) == nil {
			return v4IO{p}
		}
		return plain
	}
	p := ipv6.NewPacketConn(conn)
	if p.SetControlMessage(ipv6.FlagDst, true) == nil {
		return v6IO{p}
	}
	return plain
}

// plainIO lets the kernel choose the answer's source address.
type plainIO struct{ conn *net.UDPConn }

func (p plainIO) read(b []byte) (int, netip.AddrPort, netip.Addr, error) {
	n, src, err := p.conn.ReadFromUDPAddrPort(b)
	return n, src, netip.Addr{}, err
}

func (p plainIO) write(b []byte, to netip.AddrPort, _ netip.Addr) error {
	_, err := p.conn.WriteToUDPAddrPort(b, to)
	return err
}

// v4IO answers IPv4 requests from their destination address.
type v4IO struct{ p *ipv4.PacketConn }

func (v v4IO) read(b []byte) (int, netip.AddrPort, netip.Addr, error) {
	n, cm, src, err := v.p.ReadFrom(b)
	if err != nil {
		return 0, netip.AddrPort{}, netip.Addr{}, err
	}
	return n, udpAddrPort(src), unicastDst(cm != nil, func() net.IP { return cm.Dst }), nil
}

func (v v4IO) write(b []byte, to netip.AddrPort, from netip.Addr) error {
	var cm *ipv4.ControlMessage
	if from.IsValid() {
		cm = &ipv4.ControlMessage{Src: from.AsSlice()}
	}
	_, err := v.p.WriteTo(b, cm, net.UDPAddrFromAddrPort(to))
	return err
}

// v6IO answers IPv6 requests from their destination address.
type v6IO struct{ p *ipv6.PacketConn }

func (v v6IO) read(b []byte) (int, netip.AddrPort, netip.Addr, error) {
	n, cm, src, err := v.p.ReadFrom(b)
	if err != nil {
		return 0, netip.AddrPort{}, netip.Addr{}, err
	}
	return n, udpAddrPort(src), unicastDst(cm != nil, func() net.IP { return cm.Dst }), nil
}

func (v v6IO) write(b []byte, to netip.AddrPort, from netip.Addr) error {
	var cm *ipv6.ControlMessage
	if from.IsValid() {
		cm = &ipv6.ControlMessage{Src: from.AsSlice()}
	}
	_, err := v.p.WriteTo(b, cm, net.UDPAddrFromAddrPort(to))
	return err
}

// udpAddrPort converts a source address from x/net to netip, unmapped.
func udpAddrPort(a net.Addr) netip.AddrPort {
	ua, ok := a.(*net.UDPAddr)
	if !ok {
		return netip.AddrPort{}
	}
	ap := ua.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// unicastDst returns the request's destination address if the kernel
// reported one and it can be used as a source: not multicast, broadcast,
// unspecified or link-local (which would need its interface as well; no
// client reaches a rendezvous that way). Otherwise the kernel chooses.
func unicastDst(have bool, ip func() net.IP) netip.Addr {
	if !have {
		return netip.Addr{}
	}
	a, ok := netip.AddrFromSlice(ip())
	if !ok {
		return netip.Addr{}
	}
	a = a.Unmap()
	if a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return netip.Addr{}
	}
	return a
}
