package web

import (
	"encoding/binary"
	"errors"
	"net/netip"
)

// The macOS socket table (peer_darwin.go reads it): the sysctl
// net.inet.tcp.pcblist64 is a struct xinpgen, then one struct xtcpcb64
// per TCP socket, then a closing xinpgen. The offsets below are from
// macOS's own headers (sys/socketvar.h, netinet/in_pcb.h,
// netinet/tcp_var.h), measured with offsetof on macOS 26 and checked by
// the compiler to be the same for arm64 and x86_64 (both little-endian).
// Each record carries its own length, so a longer record of a later macOS
// is stepped over correctly as long as these fields stay in place; a
// record shorter than xtcpRecordMin is refused (fail closed).
const (
	xinpgenLen     = 24  // sizeof(struct xinpgen)
	xtcpRecordMin  = 472 // sizeof(struct xtcpcb64)
	xtInpcb        = 4   // offsetof(xtcpcb64, xt_inpcb)
	xtState        = 292 // offsetof(xtcpcb64, t_state)
	xiForeignPort  = 16  // offsetof(xinpcb64, inp_fport), network order
	xiLocalPort    = 18  // offsetof(xinpcb64, inp_lport), network order
	xiVflag        = 92  // offsetof(xinpcb64, inp_vflag)
	xiForeignAddr  = 96  // offsetof(xinpcb64, inp_dependfaddr): 16 bytes
	xiLocalAddr    = 112 // offsetof(xinpcb64, inp_dependladdr): 16 bytes
	xiSocket       = 144 // offsetof(xinpcb64, xi_socket)
	xsoUID         = 104 // offsetof(xsocket64, so_uid)
	inpIPv4        = 0x1 // INP_IPV4: the address is in the last 4 bytes
	inpIPv6        = 0x2 // INP_IPV6
	tcpEstablished = 4   // TCPS_ESTABLISHED
)

// pcbOwner finds, in a net.inet.tcp.pcblist64 buffer, the established
// socket whose own address is local and whose peer is remote, and
// returns its owner's user id. Addresses are compared without
// IPv4-mapped prefixes and zones, as socketOwner does for Linux.
func pcbOwner(buf []byte, local, remote netip.AddrPort) (uid int, found bool, err error) {
	local = netip.AddrPortFrom(local.Addr().Unmap().WithZone(""), local.Port())
	remote = netip.AddrPortFrom(remote.Addr().Unmap().WithZone(""), remote.Port())
	le := binary.LittleEndian
	if len(buf) < xinpgenLen || le.Uint32(buf) != xinpgenLen {
		return 0, false, errors.New("the socket table has an unknown header")
	}
	off := xinpgenLen
	for off+4 <= len(buf) {
		n := int(le.Uint32(buf[off:]))
		if n == xinpgenLen {
			return 0, false, nil // the closing xinpgen
		}
		if n < xtcpRecordMin || off+n > len(buf) {
			return 0, false, errors.New("the socket table has a record of an unknown size")
		}
		rec := buf[off : off+n]
		off += n
		if int32(le.Uint32(rec[xtState:])) != tcpEstablished {
			continue
		}
		inp := rec[xtInpcb:]
		l, okL := pcbAddr(inp, xiLocalAddr, xiLocalPort)
		r, okR := pcbAddr(inp, xiForeignAddr, xiForeignPort)
		if !okL || !okR || l != local || r != remote {
			continue
		}
		return int(le.Uint32(inp[xiSocket+xsoUID:])), true, nil
	}
	return 0, false, errors.New("the socket table ends without its closing record")
}

// pcbAddr reads one end of a socket from an xinpcb64: the 16-byte address
// (IPv4 in its last 4 bytes when INP_IPV4 is set) and the port in network
// order. ok is false for a socket of neither family.
func pcbAddr(inp []byte, addrOff, portOff int) (netip.AddrPort, bool) {
	port := binary.BigEndian.Uint16(inp[portOff:])
	v := inp[xiVflag]
	var a netip.Addr
	switch {
	case v&inpIPv4 != 0:
		a = netip.AddrFrom4([4]byte(inp[addrOff+12 : addrOff+16]))
	case v&inpIPv6 != 0:
		a = netip.AddrFrom16([16]byte(inp[addrOff : addrOff+16])).Unmap()
	default:
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a, port), true
}
