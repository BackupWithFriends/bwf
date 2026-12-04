package echo

import (
	"encoding/binary"
	"errors"
	"net/netip"
)

// Message types (plan §5.1).
const (
	TypeRequest  = 1
	TypeResponse = 2
)

const (
	// NonceSize is the size of the random nonce echoed back to the client.
	NonceSize = 16

	// MaxResponseSize is the largest possible response:
	// magic(4) + type(1) + nonce(16) + family(1) + IPv6(16) + port(2).
	MaxResponseSize = 4 + 1 + NonceSize + 1 + 16 + 2

	// RequestSize is the minimum (and generated) request length. Requests are
	// zero padded to the largest possible response so a response can never be
	// bigger than the request that triggered it (anti-amplification, §5.1).
	RequestSize = MaxResponseSize
)

// Offsets shared by requests and responses.
const (
	offType  = 4
	offNonce = 5
	offFam   = offNonce + NonceSize // response only
	offIP    = offFam + 1           // response only
)

// Errors returned by the parsers.
var (
	ErrShort    = errors.New("echo: message too short")
	ErrMagic    = errors.New("echo: bad magic")
	ErrType     = errors.New("echo: unexpected message type")
	ErrFamily   = errors.New("echo: bad address family")
	ErrTrailing = errors.New("echo: unexpected trailing bytes")
	ErrBadAddr  = errors.New("echo: invalid address")
)

// NewRequest builds a request carrying nonce, padded to RequestSize.
func NewRequest(nonce [NonceSize]byte) []byte {
	b := make([]byte, RequestSize) // zero padding for free
	copy(b, Magic[:])
	b[offType] = TypeRequest
	copy(b[offNonce:], nonce[:])
	return b
}

// ParseRequest validates b and returns its nonce. Requests shorter than
// RequestSize are rejected; trailing bytes (padding) are ignored.
func ParseRequest(b []byte) (nonce [NonceSize]byte, err error) {
	if len(b) < RequestSize {
		return nonce, ErrShort
	}
	if !IsProbe(b) {
		return nonce, ErrMagic
	}
	if b[offType] != TypeRequest {
		return nonce, ErrType
	}
	copy(nonce[:], b[offNonce:offNonce+NonceSize])
	return nonce, nil
}

// NewResponse builds a response telling the client it was seen at addr.
// IPv4-mapped IPv6 addresses are unmapped so IPv4 clients see family 4.
// An invalid addr yields nil.
func NewResponse(nonce [NonceSize]byte, addr netip.AddrPort) []byte {
	ip := addr.Addr().Unmap()
	if !ip.IsValid() {
		return nil
	}
	b := make([]byte, 0, MaxResponseSize)
	b = append(b, Magic[:]...)
	b = append(b, TypeResponse)
	b = append(b, nonce[:]...)
	if ip.Is4() {
		a := ip.As4()
		b = append(b, 4)
		b = append(b, a[:]...)
	} else {
		// Zones are not representable on the wire and are dropped.
		a := ip.As16()
		b = append(b, 6)
		b = append(b, a[:]...)
	}
	return binary.BigEndian.AppendUint16(b, addr.Port())
}

// ParseResponse validates b strictly (exact length for the stated family)
// and returns the nonce and observed address.
func ParseResponse(b []byte) (nonce [NonceSize]byte, addr netip.AddrPort, err error) {
	if len(b) < offIP {
		return nonce, addr, ErrShort
	}
	if !IsProbe(b) {
		return nonce, addr, ErrMagic
	}
	if b[offType] != TypeResponse {
		return nonce, addr, ErrType
	}
	var ipLen int
	switch b[offFam] {
	case 4:
		ipLen = 4
	case 6:
		ipLen = 16
	default:
		return nonce, addr, ErrFamily
	}
	want := offIP + ipLen + 2
	if len(b) < want {
		return nonce, addr, ErrShort
	}
	if len(b) > want {
		return nonce, addr, ErrTrailing
	}
	ip, ok := netip.AddrFromSlice(b[offIP : offIP+ipLen])
	// Senders unmap v4-in-v6, so a family-6 IPv4-mapped address is non-canonical.
	if !ok || ip.Is4In6() {
		return nonce, addr, ErrBadAddr
	}
	copy(nonce[:], b[offNonce:offNonce+NonceSize])
	port := binary.BigEndian.Uint16(b[offIP+ipLen:])
	return nonce, netip.AddrPortFrom(ip, port), nil
}
