// Package echo implements the UDP address echo wire format (plan §5.1).
package echo

// Magic starts every echo request and response. Its first byte (0x42, 'B') is
// outside WireGuard's message type range 1..4, and WireGuard messages always
// carry three zero bytes after the type, so the two can never be confused.
var Magic = [4]byte{'B', 'W', 'F', 0xEC}

// IsProbe reports whether b starts with Magic.
func IsProbe(b []byte) bool {
	return len(b) >= 4 && b[0] == Magic[0] && b[1] == Magic[1] && b[2] == Magic[2] && b[3] == Magic[3]
}
