package web

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// Fixture texts in the layout of /proc/net/tcp and /proc/net/tcp6 (the
// header and column order of a Linux kernel; addresses are 32-bit words
// printed in the kernel's byte order, ports plain hexadecimal).
const tcp4LE = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:20E4 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 101 1 0000000000000000 100 0 0 10 0
   1: 0100007F:9C40 0100007F:20E4 06 00000000:00000000 00:00000000 00000000  2000        0 102 1 0000000000000000 100 0 0 10 0
   2: 0100007F:9C40 0100007F:20E4 01 00000000:00000000 00:00000000 00000000  1001        0 103 1 0000000000000000 100 0 0 10 0
   3: 0100007F:20E4 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 104 1 0000000000000000 100 0 0 10 0
`

// The same table as a big-endian kernel prints it.
const tcp4BE = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   2: 7F000001:9C40 7F000001:20E4 01 00000000:00000000 00:00000000 00000000  1001        0 103 1 0000000000000000 100 0 0 10 0
`

// IPv6: ::1 port 40000 to ::1 port 8420, and an IPv4-mapped
// 127.0.0.1 port 40001 to ::ffff:127.0.0.1 port 8420 (little-endian).
const tcp6LE = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:9C40 00000000000000000000000001000000:20E4 01 00000000:00000000 00:00000000 00000000  1002        0 201 1 0000000000000000 100 0 0 10 0
   1: 0000000000000000FFFF00000100007F:9C41 0000000000000000FFFF00000100007F:20E4 01 00000000:00000000 00:00000000 00000000  1003        0 202 1 0000000000000000 100 0 0 10 0
`

func TestSocketOwner(t *testing.T) {
	ap := netip.MustParseAddrPort
	for _, tc := range []struct {
		name          string
		table         string
		order         binary.ByteOrder
		local, remote string
		uid           int
		found         bool
	}{
		// The client's end: local = the browser, remote = the server. The
		// TIME_WAIT row (06) with another uid is skipped.
		{"IPv4 little-endian", tcp4LE, binary.LittleEndian, "127.0.0.1:40000", "127.0.0.1:8420", 1001, true},
		{"IPv4 big-endian", tcp4BE, binary.BigEndian, "127.0.0.1:40000", "127.0.0.1:8420", 1001, true},
		{"IPv4 the server's end", tcp4LE, binary.LittleEndian, "127.0.0.1:8420", "127.0.0.1:40000", 1000, true},
		{"IPv4 mapped addresses given", tcp4LE, binary.LittleEndian, "[::ffff:127.0.0.1]:40000", "[::ffff:127.0.0.1]:8420", 1001, true},
		{"IPv4 no match", tcp4LE, binary.LittleEndian, "127.0.0.1:40002", "127.0.0.1:8420", 0, false},
		{"IPv4 wrong byte order", tcp4LE, binary.BigEndian, "127.0.0.1:40000", "127.0.0.1:8420", 0, false},
		{"IPv6", tcp6LE, binary.LittleEndian, "[::1]:40000", "[::1]:8420", 1002, true},
		{"IPv6 mapped in the table", tcp6LE, binary.LittleEndian, "127.0.0.1:40001", "127.0.0.1:8420", 1003, true},
		{"IPv6 no match", tcp6LE, binary.LittleEndian, "[::1]:40001", "[::1]:8420", 0, false},
	} {
		uid, found, err := socketOwner(tc.table, ap(tc.local), ap(tc.remote), tc.order)
		if err != nil || found != tc.found || uid != tc.uid {
			t.Errorf("%s: uid %d found %v err %v; want %d %v", tc.name, uid, found, err, tc.uid, tc.found)
		}
	}
	if _, _, err := socketOwner("garbage\n", ap("127.0.0.1:1"), ap("127.0.0.1:2"), binary.LittleEndian); err == nil {
		t.Error("an unknown header was accepted")
	}
	bad := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid\n   0: ZZ:1 0100007F:20E4 01 0 0 0 1000\n"
	if _, _, err := socketOwner(bad, ap("127.0.0.1:1"), ap("127.0.0.1:2"), binary.LittleEndian); err == nil {
		t.Error("a damaged address was accepted")
	}
}
