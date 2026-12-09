package pairing

import (
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

// Invite is a parsed invite string (contracts §3):
//
//	bwf1:<26 base32 characters>@host[:port]
//
// The invite contains its secret, so it follows the redaction pattern:
// String, Format, LogValue and MarshalText print "bwf1:(secret)@host[:port]",
// and only SecretString returns the real string.
type Invite struct {
	Secret InviteSecret
	Host   string // lowercase, no brackets, no trailing dot
	Port   uint16 // 443 when the string had no port
}

// inviteEncoding is RFC 4648 §6 base32 without padding. Invites are printed
// in lowercase and parsed case-insensitively.
var inviteEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// inviteSecretChars is the length of the encoded secret: 16 bytes give 26
// characters, the last holding 3 data bits and 2 zero bits.
const inviteSecretChars = 26

// ErrNotInvite means the text does not start with a bwf invite prefix.
var ErrNotInvite = errors.New("this is not a bwf invite; it should start with bwf1:")

// ErrInvalidInvite means the text starts like an invite but is damaged.
// Errors from ParseInvite that wrap it add a fixed reason and never include
// the secret part of the input.
var ErrInvalidInvite = errors.New("this bwf invite is not valid; check that it was copied completely")

// InviteVersionError is returned for an invite with another format number,
// for example "bwf2:".
type InviteVersionError struct{ Got int }

func (e *InviteVersionError) Error() string {
	who := "this server"
	if e.Got < 1 {
		who = "the server that made the invite"
	}
	return fmt.Sprintf("this invite uses invite format %d, but this version of bwf understands format 1; update bwf on %s", e.Got, who)
}

// invalidInvite wraps ErrInvalidInvite with a fixed, non-secret reason.
func invalidInvite(reason string) error {
	return fmt.Errorf("%w (%s)", ErrInvalidInvite, reason)
}

// NewInvite makes an invite with a fresh random secret for the given
// rendezvous host and port. host is a DNS name or an IP address without
// brackets; it is validated and normalised as in contracts §3.1.
func NewInvite(host string, port uint16) (Invite, error) {
	h, err := normalizeHost(asciiLower(host))
	if err != nil {
		return Invite{}, fmt.Errorf("pairing: cannot make an invite for meeting point host %q: not a valid DNS name or IP address", host)
	}
	if port == 0 {
		return Invite{}, errors.New("pairing: cannot make an invite for meeting point port 0")
	}
	s, err := NewInviteSecret()
	if err != nil {
		return Invite{}, err
	}
	return Invite{Secret: s, Host: h, Port: port}, nil
}

// isInviteJunk reports whether r is removed before parsing: white space and
// the zero-width characters that chat apps insert.
func isInviteJunk(r rune) bool {
	switch r {
	case '\u200B', '\u200C', '\u200D', '\u2060', '\uFEFF':
		return true
	}
	return unicode.IsSpace(r)
}

// ParseInvite parses an invite string (contracts §3.2). It ignores case,
// white space and zero-width characters anywhere, and is strict about
// everything else. No error ever contains the secret part of s.
func ParseInvite(s string) (Invite, error) {
	// 1. Remove white space and zero-width characters.
	s = strings.Map(func(r rune) rune {
		if isInviteJunk(r) {
			return -1
		}
		return r
	}, s)

	// 2. The prefix, matched case-insensitively.
	rest, err := stripInvitePrefix(s)
	if err != nil {
		return Invite{}, err
	}

	// Everything after the prefix must be ASCII. This also stops Unicode
	// case mapping (for example U+017F, long s, to "S") from letting a
	// non-canonical string decode.
	for i := 0; i < len(rest); i++ {
		if rest[i] >= 0x80 {
			return Invite{}, invalidInvite("it contains characters that do not belong in an invite")
		}
	}

	// 3. Secret and host are separated by the first "@".
	secretPart, hostPart, ok := strings.Cut(rest, "@")
	if !ok {
		return Invite{}, invalidInvite("the @ before the host name is missing")
	}
	if hostPart == "" {
		return Invite{}, invalidInvite("the host name is missing")
	}

	// 4. The secret: exactly 26 characters of canonical base32.
	secret, err := parseInviteSecret(secretPart)
	if err != nil {
		return Invite{}, err
	}

	// 5 and 6. Host and port.
	host, port, err := parseInviteHostPort(asciiLower(hostPart))
	if err != nil {
		return Invite{}, err
	}
	return Invite{Secret: secret, Host: host, Port: port}, nil
}

// stripInvitePrefix checks for "bwf1:" (any case) and returns the rest. For
// "bwf<digits>:" with another number it returns *InviteVersionError.
func stripInvitePrefix(s string) (string, error) {
	if len(s) >= len(InvitePrefix) && asciiLower(s[:len(InvitePrefix)]) == InvitePrefix {
		return s[len(InvitePrefix):], nil
	}
	if len(s) < 3 || asciiLower(s[:3]) != "bwf" {
		return "", ErrNotInvite
	}
	digits, _, ok := strings.Cut(s[3:], ":")
	// A format number is 1 to 9 decimal digits with no leading zero, so
	// that it always fits in an int. Anything else is not an invite.
	if !ok || !isDecimal(digits) || len(digits) > 9 || (len(digits) > 1 && digits[0] == '0') {
		return "", ErrNotInvite
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return "", ErrNotInvite
	}
	return "", &InviteVersionError{Got: n}
}

// parseInviteSecret decodes the base32 secret and insists on the canonical
// encoding. Go's decoder ignores the 2 unused low bits of the last
// character, so without the re-encoding check four strings would decode to
// the same secret.
func parseInviteSecret(p string) (InviteSecret, error) {
	var s InviteSecret
	if len(p) != inviteSecretChars {
		return s, invalidInvite(fmt.Sprintf("the secret part must be %d characters long", inviteSecretChars))
	}
	upper := strings.ToUpper(p) // p is ASCII, checked by the caller
	b, err := inviteEncoding.DecodeString(upper)
	if err != nil || len(b) != InviteSecretSize || inviteEncoding.EncodeToString(b) != upper {
		return s, invalidInvite("the secret part is damaged")
	}
	copy(s[:], b)
	return s, nil
}

// parseInviteHostPort parses "host", "host:port", "[ipv6]" or "[ipv6]:port".
// hp is already lowercase ASCII.
func parseInviteHostPort(hp string) (string, uint16, error) {
	var host, portStr string
	hasPort := false
	if strings.HasPrefix(hp, "[") {
		end := strings.IndexByte(hp, ']')
		if end < 0 {
			return "", 0, invalidInvite("the closing ] of the IPv6 address is missing")
		}
		inner, after := hp[1:end], hp[end+1:]
		addr, err := netip.ParseAddr(inner)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", 0, invalidInvite("the host in brackets is not an IPv6 address")
		}
		if after != "" {
			if after[0] != ':' {
				return "", 0, invalidInvite("unexpected text after the IPv6 address")
			}
			portStr, hasPort = after[1:], true
		}
		h, err := normalizeHost(addr.String())
		if err != nil {
			return "", 0, err
		}
		host = h
	} else {
		switch strings.Count(hp, ":") {
		case 0:
			host = hp
		case 1:
			host, portStr, _ = strings.Cut(hp, ":")
			hasPort = true
		default:
			return "", 0, invalidInvite("an IPv6 address must be in brackets, like [2001:db8::1]")
		}
		if host == "" {
			return "", 0, invalidInvite("the host name is missing")
		}
		h, err := normalizeHost(host)
		if err != nil {
			return "", 0, err
		}
		host = h
	}

	port := uint16(DefaultRendezvousPort)
	if hasPort {
		p, err := parsePort(portStr)
		if err != nil {
			return "", 0, err
		}
		port = p
	}
	return host, port, nil
}

// parsePort accepts 1 to 65535 in decimal with no sign and no leading zero.
func parsePort(s string) (uint16, error) {
	if s == "" || len(s) > 5 || !isDecimal(s) || s[0] == '0' {
		return 0, invalidInvite("the port must be a number from 1 to 65535")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, invalidInvite("the port must be a number from 1 to 65535")
	}
	return uint16(n), nil
}

// normalizeHost validates a host (lowercase, no brackets) as an IP address
// or a DNS name (contracts §3.1) and returns its canonical form: the
// netip form for addresses, and the name without a trailing dot otherwise.
func normalizeHost(h string) (string, error) {
	if addr, err := netip.ParseAddr(h); err == nil {
		if addr.Zone() != "" {
			return "", invalidInvite("IPv6 zones are not allowed in the host")
		}
		if addr.IsUnspecified() || addr.IsMulticast() {
			return "", invalidInvite("the host address cannot be used as a meeting point")
		}
		return addr.String(), nil
	}
	h = strings.TrimSuffix(h, ".")
	// A name may become an IPv4 address once the trailing dot is gone.
	if addr, err := netip.ParseAddr(h); err == nil && addr.Is4() {
		return normalizeHost(h)
	}
	if !validDNSName(h) {
		return "", invalidInvite("the host is not a valid DNS name or IP address")
	}
	return h, nil
}

// validDNSName checks a lowercase name without a trailing dot: 1 to 253
// characters, labels of 1 to 63 characters from [a-z0-9-] that do not start
// or end with "-". A name whose last label is all digits (such as "1.2.3"
// or "10") is refused, because resolvers may read it as an IPv4 address.
func validDNSName(h string) bool {
	if len(h) < 1 || len(h) > 253 {
		return false
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if len(l) < 1 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return !isDecimal(labels[len(labels)-1])
}

// isDecimal reports whether s is non-empty and only ASCII digits.
func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// asciiLower lowercases ASCII letters only. strings.ToLower would also map
// some non-ASCII runes (for example the Kelvin sign) onto ASCII letters.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// HostPort returns "host[:port]" as written in invites: the port is
// omitted when it is 443, and IPv6 addresses are bracketed.
func (inv Invite) HostPort() string {
	h := inv.Host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if inv.Port != DefaultRendezvousPort {
		h += ":" + strconv.Itoa(int(inv.Port))
	}
	return h
}

// SecretString returns the canonical invite string: lowercase, ":443"
// omitted.
//
// WARNING: it contains the secret. Show it to the user; never log it.
func (inv Invite) SecretString() string {
	return InvitePrefix + strings.ToLower(inviteEncoding.EncodeToString(inv.Secret[:])) + "@" + inv.HostPort()
}

// IsZero reports whether inv is the zero Invite.
func (inv Invite) IsZero() bool { return inv == Invite{} }

// String returns the invite with the secret replaced by "(secret)".
func (inv Invite) String() string { return InvitePrefix + "(secret)@" + inv.HostPort() }

// Format implements fmt.Formatter so that every verb prints String.
func (inv Invite) Format(f fmt.State, verb rune) { io.WriteString(f, inv.String()) }

// LogValue implements slog.LogValuer with the redacted form.
func (inv Invite) LogValue() slog.Value { return slog.StringValue(inv.String()) }

// MarshalText implements encoding.TextMarshaler with the redacted form.
func (inv Invite) MarshalText() ([]byte, error) { return []byte(inv.String()), nil }
