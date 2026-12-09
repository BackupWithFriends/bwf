package rendezvous

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Address is where a rendezvous is reached.
type Address struct {
	Host      string // DNS name, IPv4 or IPv6 literal (no brackets)
	Port      uint16 // never 0 after ParseAddress
	PlainHTTP bool   // http:// instead of https:// (tests and self-hosting only, contracts §3.3)
}

// ParseAddress accepts "host", "host:port", "[v6]:port", "https://host[:port]"
// and "http://host[:port]" (a trailing "/" is allowed; any other path is an
// error). Default port: 443 for https, 80 for http. Host rules are those of
// the invite grammar (contracts §3.1): a DNS name made of [a-z0-9-] labels,
// an IPv4 address, or a bracketed IPv6 address without a zone. The host is
// lowercased and one trailing dot is removed.
//
// Errors may name the input: a rendezvous address is not secret.
func ParseAddress(s string) (Address, error) {
	var a Address
	rest := s
	port := uint16(443)
	lower := strings.ToLower(rest)
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = rest[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		rest = rest[len("http://"):]
		a.PlainHTTP = true
		port = 80
	case strings.Contains(rest, "://"):
		return Address{}, fmt.Errorf("meeting point address %q: only https:// and http:// are supported", s)
	}
	rest = strings.TrimSuffix(rest, "/")
	if strings.ContainsAny(rest, "/?#@ \t") {
		return Address{}, fmt.Errorf("meeting point address %q: must be host[:port] with no path", s)
	}

	host, portStr, err := splitHostPort(rest)
	if err != nil {
		return Address{}, fmt.Errorf("meeting point address %q: %w", s, err)
	}
	if portStr != "" {
		port, err = parsePort(portStr)
		if err != nil {
			return Address{}, fmt.Errorf("meeting point address %q: %w", s, err)
		}
	}
	a.Host = host
	a.Port = port
	return a, nil
}

// splitHostPort splits "host", "host:port", "[v6]" and "[v6]:port". It
// validates and normalizes the host; the port is returned unparsed ("" if
// absent).
func splitHostPort(s string) (host, port string, err error) {
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return "", "", errors.New("missing ] after IPv6 address")
		}
		inside, after := s[1:end], s[end+1:]
		ip, perr := netip.ParseAddr(inside)
		if perr != nil || !ip.Is6() || ip.Zone() != "" || ip.Is4In6() {
			return "", "", errors.New("invalid IPv6 address in brackets")
		}
		switch {
		case after == "":
		case strings.HasPrefix(after, ":"):
			port = after[1:]
			if port == "" {
				return "", "", errors.New("empty port")
			}
		default:
			return "", "", errors.New("unexpected text after ]")
		}
		return ip.String(), port, nil
	}

	switch strings.Count(s, ":") {
	case 0:
		host = s
	case 1:
		i := strings.IndexByte(s, ':')
		host, port = s[:i], s[i+1:]
		if port == "" {
			return "", "", errors.New("empty port")
		}
	default:
		return "", "", errors.New("IPv6 addresses must be in brackets, for example [2001:db8::1]:443")
	}
	host, err = normalizeHost(host)
	return host, port, err
}

// normalizeHost lowercases a DNS name or IPv4 address, strips one trailing
// dot and checks it against the grammar in contracts §3.1.
func normalizeHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" {
		return "", errors.New("empty host")
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if !ip.Is4() {
			return "", errors.New("IPv6 addresses must be in brackets")
		}
		return ip.String(), nil
	}
	if !validDNSName(h) {
		return "", fmt.Errorf("invalid host name %q (use letters, digits, '-' and '.', punycode for non-ASCII names)", h)
	}
	return h, nil
}

// validDNSName reports whether h (already lowercased, without a trailing
// dot) is 1 to 253 characters of dot-separated labels, each 1 to 63
// characters from [a-z0-9-] that neither starts nor ends with '-'.
func validDNSName(h string) bool {
	if len(h) == 0 || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// parsePort parses a decimal port 1..65535 with no sign and no leading zero.
func parsePort(s string) (uint16, error) {
	if s == "" || len(s) > 5 || s[0] == '0' {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("invalid port %q", s)
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	return uint16(n), nil
}

// String returns the canonical stored form: "host" or "host:port" for https
// (port omitted when 443), "http://host:port" for plain HTTP. IPv6 is
// bracketed. ParseAddress(a.String()) returns a.
func (a Address) String() string {
	if a.PlainHTTP {
		return "http://" + net.JoinHostPort(a.Host, strconv.Itoa(int(a.Port)))
	}
	return a.HostPort()
}

// HostPort returns "host[:port]" as written in invites (port omitted when
// 443). IPv6 is bracketed.
func (a Address) HostPort() string {
	if a.Port == 443 {
		if strings.Contains(a.Host, ":") {
			return "[" + a.Host + "]"
		}
		return a.Host
	}
	return net.JoinHostPort(a.Host, strconv.Itoa(int(a.Port)))
}

// BaseURL returns "https://host:port" or "http://host:port".
func (a Address) BaseURL() string {
	scheme := "https"
	if a.PlainHTTP {
		scheme = "http"
	}
	return scheme + "://" + net.JoinHostPort(a.Host, strconv.Itoa(int(a.Port)))
}
