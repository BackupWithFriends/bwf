package web

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// The sign-in link's peer check (contracts §26.8.3 step 5, §26.9.2).
//
// On Linux every account can read every process's command line, so the
// URL that the tray hands to xdg-open can be seen by another user of the
// computer. The web UI therefore accepts a link only from a browser of
// bwfd's own account: it finds the client's end of the TCP connection in
// the kernel's socket table (/proc/net/tcp and /proc/net/tcp6) and
// compares the socket's owner with its own user id. The parser is pure
// and has no build tag, so that its tests run on every system; only the
// reading of /proc is Linux code (peer_linux.go).

// errPeerNotFound: no established socket matches the connection.
var errPeerNotFound = errors.New("the connection is not in the kernel's socket table")

// tcpStateEstablished is the "st" column of an established socket.
const tcpStateEstablished = "01"

// socketOwner finds, in one /proc/net/tcp or /proc/net/tcp6 text, the
// established socket whose own address is local and whose peer is
// remote, and returns its owner's user id. Addresses are compared without
// IPv4-mapped prefixes and zones. order is the kernel's byte order for
// the address words (the host's: binary.NativeEndian); ports are plain
// hexadecimal numbers.
func socketOwner(table string, local, remote netip.AddrPort, order binary.ByteOrder) (uid int, found bool, err error) {
	local = netip.AddrPortFrom(local.Addr().Unmap().WithZone(""), local.Port())
	remote = netip.AddrPortFrom(remote.Addr().Unmap().WithZone(""), remote.Port())
	sc := bufio.NewScanner(strings.NewReader(table))
	first := true
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if first {
			// The header: "sl local_address rem_address st ... uid ...".
			first = false
			if len(f) < 8 || f[0] != "sl" {
				return 0, false, errors.New("the socket table has an unknown header")
			}
			continue
		}
		// sl local rem st tx:rx tr:when retrnsmt uid ...
		if len(f) < 8 || f[3] != tcpStateEstablished {
			continue
		}
		l, err1 := procAddr(f[1], order)
		r, err2 := procAddr(f[2], order)
		if err1 != nil || err2 != nil {
			return 0, false, fmt.Errorf("the socket table has an unknown address: %v", errors.Join(err1, err2))
		}
		if l != local || r != remote {
			continue
		}
		n, err := strconv.Atoi(f[7])
		if err != nil || n < 0 {
			return 0, false, errors.New("the socket table has an unknown user id")
		}
		return n, true, nil
	}
	return 0, false, sc.Err()
}

// procAddr reads "0100007F:1F90" (IPv4) or 32 hex digits and a port
// (IPv6): the address as 32-bit words in the kernel's byte order, the port
// as a hexadecimal number. The result is unmapped.
func procAddr(s string, order binary.ByteOrder) (netip.AddrPort, error) {
	hexAddr, hexPort, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, fmt.Errorf("%q has no port", s)
	}
	port, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("%q: bad port", s)
	}
	raw, err := hex.DecodeString(hexAddr)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, fmt.Errorf("%q: bad address", s)
	}
	// Each 4-byte group is one 32-bit word printed as a number: put it
	// back into memory order.
	b := make([]byte, len(raw))
	for i := 0; i < len(raw); i += 4 {
		order.PutUint32(b[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	a, _ := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(a.Unmap(), uint16(port)), nil
}
