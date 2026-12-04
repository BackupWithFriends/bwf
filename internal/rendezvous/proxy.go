package rendezvous

import (
	"net/http"
	"net/netip"
	"strings"
)

// clientAddr returns the address of the client behind r (contracts §6.6).
//
// If the TCP peer is inside one of trusted (a reverse proxy we were told to
// trust), the client is the right-most address in X-Forwarded-For that is
// not itself trusted. Entries to the left of that one were written by the
// client and could be forged, so they are never used. If the header is
// missing, holds only trusted addresses, or holds something unparseable at
// the position we need, the TCP peer is used.
//
// Otherwise the header is ignored and the TCP peer is the client. The
// result is used only as a rate-limiting key and is never logged.
func clientAddr(r *http.Request, trusted []netip.Prefix) netip.Addr {
	peer := remoteAddr(r)
	if len(trusted) == 0 || !isTrusted(peer, trusted) {
		return peer
	}
	// Several X-Forwarded-For headers count as one comma-separated list,
	// in order.
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseForwarded(strings.TrimSpace(hops[i]))
		if !ok {
			return peer
		}
		if !isTrusted(a, trusted) {
			return a
		}
	}
	return peer
}

// remoteAddr parses r.RemoteAddr ("ip:port"). It returns the zero Addr if
// that fails, which then acts as one shared rate-limiting key.
func remoteAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// parseForwarded parses one X-Forwarded-For entry: an IP address, or an
// "ip:port" / "[ipv6]:port" as some proxies write it.
func parseForwarded(s string) (netip.Addr, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap().WithZone(""), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	return netip.Addr{}, false
}

// isTrusted reports whether a is inside one of the trusted prefixes.
func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	if !a.IsValid() {
		return false
	}
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
