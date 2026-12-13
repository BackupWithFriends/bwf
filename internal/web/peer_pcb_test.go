package web

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// pcbRec is one socket of a synthesized net.inet.tcp.pcblist64 table.
type pcbRec struct {
	local, remote netip.AddrPort
	vflag         byte
	state         int32
	uid           uint32
	size          int // 0: xtcpRecordMin
}

// pcbTable lays records out as macOS does: xinpgen, the records, a
// closing xinpgen.
func pcbTable(recs ...pcbRec) []byte {
	le := binary.LittleEndian
	gen := make([]byte, xinpgenLen)
	le.PutUint32(gen, xinpgenLen)
	b := append([]byte(nil), gen...)
	for _, r := range recs {
		n := r.size
		if n == 0 {
			n = xtcpRecordMin
		}
		rec := make([]byte, n)
		le.PutUint32(rec, uint32(n))
		le.PutUint32(rec[xtState:], uint32(r.state))
		inp := rec[xtInpcb:]
		inp[xiVflag] = r.vflag
		put := func(ap netip.AddrPort, addrOff, portOff int) {
			binary.BigEndian.PutUint16(inp[portOff:], ap.Port())
			if r.vflag&inpIPv4 != 0 {
				a4 := ap.Addr().As4()
				copy(inp[addrOff+12:], a4[:])
			} else {
				a16 := ap.Addr().As16()
				copy(inp[addrOff:], a16[:])
			}
		}
		put(r.local, xiLocalAddr, xiLocalPort)
		put(r.remote, xiForeignAddr, xiForeignPort)
		le.PutUint32(inp[xiSocket+xsoUID:], r.uid)
		b = append(b, rec...)
	}
	return append(b, gen...)
}

func TestPcbOwner(t *testing.T) {
	server := netip.MustParseAddrPort("127.0.0.1:8420")
	client := netip.MustParseAddrPort("127.0.0.1:50123")
	server6 := netip.MustParseAddrPort("[::1]:8420")
	client6 := netip.MustParseAddrPort("[::1]:50124")
	table := pcbTable(
		// The server's own end of the connection (bwfd's account): not
		// the one asked for.
		pcbRec{local: server, remote: client, vflag: inpIPv4, state: tcpEstablished, uid: 0},
		// A closed socket with the same ends: skipped.
		pcbRec{local: client, remote: server, vflag: inpIPv4, state: 0, uid: 7},
		// The browser's end.
		pcbRec{local: client, remote: server, vflag: inpIPv4, state: tcpEstablished, uid: 501},
		pcbRec{local: client6, remote: server6, vflag: inpIPv6, state: tcpEstablished, uid: 502, size: xtcpRecordMin + 40},
	)
	cases := []struct {
		name          string
		local, remote netip.AddrPort
		uid           int
		found         bool
	}{
		{"IPv4 client end", client, server, 501, true},
		{"IPv4 server end", server, client, 0, true},
		{"IPv6, longer record", client6, server6, 502, true},
		{"IPv4-mapped asked", netip.AddrPortFrom(netip.MustParseAddr("::ffff:127.0.0.1"), client.Port()), server, 501, true},
		{"other port", netip.AddrPortFrom(client.Addr(), client.Port()+1), server, 0, false},
	}
	for _, c := range cases {
		uid, found, err := pcbOwner(table, c.local, c.remote)
		if err != nil || found != c.found || (found && uid != c.uid) {
			t.Errorf("%s: uid %d found %v err %v; want %d %v", c.name, uid, found, err, c.uid, c.found)
		}
	}

	// A socket of neither family is never a match.
	odd := pcbTable(pcbRec{local: client, remote: server, vflag: 0, state: tcpEstablished, uid: 9})
	if _, found, err := pcbOwner(odd, client, server); found || err != nil {
		t.Errorf("no-family socket: found %v err %v", found, err)
	}
}

// TestPcbOwnerMalformed: anything unexpected is an error, so that the
// caller refuses (fail closed).
func TestPcbOwnerMalformed(t *testing.T) {
	client := netip.MustParseAddrPort("127.0.0.1:50123")
	server := netip.MustParseAddrPort("127.0.0.1:8420")
	good := pcbTable(pcbRec{local: client, remote: server, vflag: inpIPv4, state: tcpEstablished, uid: 501})

	badHeader := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(badHeader, 99)

	short := pcbTable(pcbRec{local: client, remote: server, vflag: inpIPv4, state: tcpEstablished, uid: 501})
	binary.LittleEndian.PutUint32(short[xinpgenLen:], xtcpRecordMin-8)

	overrun := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(overrun[xinpgenLen:], uint32(len(good)))

	noTrailer := good[:len(good)-xinpgenLen]

	for name, b := range map[string][]byte{
		"empty": nil, "bad header": badHeader, "short record": short,
		"record past the end": overrun, "no closing record": noTrailer,
	} {
		if _, found, err := pcbOwner(b, netip.MustParseAddrPort("127.0.0.1:1"), server); err == nil || found {
			t.Errorf("%s: found %v err %v; want an error", name, found, err)
		}
	}
}
