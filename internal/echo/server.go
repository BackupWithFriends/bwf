package echo

import (
	"errors"
	"net"
	"net/netip"
	"time"
)

// maxReadErrors is how many consecutive failed reads Serve tolerates before
// it returns. readErrorBackoff is the pause after each failed read.
const (
	maxReadErrors    = 100
	readErrorBackoff = 10 * time.Millisecond
)

// Server answers echo requests on a UDP socket.
type Server struct{}

// Serve reads datagrams from conn until it is closed. Every valid request is
// answered with the request's observed source address; everything else is
// silently dropped. Responses are never larger than the request. Source
// addresses are not logged.
//
// Serve returns nil when conn is closed. Other read errors (for example a
// transient ICMP-related error, or on Windows WSAEMSGSIZE for a datagram
// that did not fit) only drop the datagram in hand: the server keeps
// answering. Only after maxReadErrors consecutive failures does Serve give
// up and return the last error, so a broken socket cannot spin forever.
//
// TODO(M1): per-source rate limiting, see plan §5.2.
func (s *Server) Serve(conn *net.UDPConn) error {
	// The largest possible UDP payload, so no datagram is ever too big for
	// the buffer. On Linux an oversized datagram would just be truncated,
	// but on Windows the read fails with WSAEMSGSIZE instead.
	buf := make([]byte, 65535)
	failures := 0
	for {
		n, src, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			failures++
			if failures >= maxReadErrors {
				return err
			}
			time.Sleep(readErrorBackoff)
			continue
		}
		failures = 0
		nonce, err := ParseRequest(buf[:n])
		if err != nil {
			continue // not ours or malformed: stay silent
		}
		resp := NewResponse(nonce, src)
		if resp == nil || len(resp) > n {
			continue // defense in depth; cannot happen with RequestSize padding
		}
		_, _ = conn.WriteToUDPAddrPort(resp, netip.AddrPort(src))
	}
}

// Serve is a convenience wrapper around (&Server{}).Serve.
func Serve(conn *net.UDPConn) error { return (&Server{}).Serve(conn) }
