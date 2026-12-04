package rendezvous

import (
	"net"
	"net/netip"
	"sync"
)

// LimitListener wraps ln so that at most Config.MaxConns connections are
// open at once in total, and at most Config.MaxConnsPerClient from one
// client key (an IPv4 address or an IPv6 /64). A connection over either
// limit is closed as soon as it is accepted.
//
// The rate limiter only sees requests, after their headers have arrived;
// without this, one client could hold tens of thousands of idle or
// half-sent connections, each costing memory and a file descriptor
// (contracts §7.4).
//
// Connections from a TrustedProxies peer count towards the total only: a
// reverse proxy carries many clients on its connections, and the rate
// limiter already tells those clients apart by X-Forwarded-For.
func (s *Server) LimitListener(ln net.Listener) net.Listener {
	return &limitListener{
		Listener: ln,
		s:        s,
		perKey:   make(map[netip.Addr]int),
	}
}

type limitListener struct {
	net.Listener
	s *Server

	mu     sync.Mutex
	total  int
	perKey map[netip.Addr]int
}

// Accept returns the next connection that is within the limits.
func (l *limitListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		key, perClient := l.keyFor(c)
		if !l.acquire(key, perClient) {
			l.s.stats.httpConns.Add(1)
			c.Close()
			continue
		}
		return &limitConn{Conn: c, release: func() { l.release(key, perClient) }}, nil
	}
}

// keyFor returns the client key of a connection's peer, and whether the
// per-client limit applies to it.
func (l *limitListener) keyFor(c net.Conn) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil {
		return netip.Addr{}, false // not TCP/IP (a test pipe): total only
	}
	peer := ap.Addr().Unmap()
	for _, p := range l.s.cfg.TrustedProxies {
		if p.Contains(peer) {
			return netip.Addr{}, false
		}
	}
	return clientKey(peer), true
}

func (l *limitListener) acquire(key netip.Addr, perClient bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.s.cfg.MaxConns {
		return false
	}
	if perClient && l.perKey[key] >= l.s.cfg.MaxConnsPerClient {
		return false
	}
	l.total++
	if perClient {
		l.perKey[key]++
	}
	return true
}

func (l *limitListener) release(key netip.Addr, perClient bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if perClient {
		if l.perKey[key]--; l.perKey[key] <= 0 {
			delete(l.perKey, key)
		}
	}
}

// open returns the number of open connections (for tests).
func (l *limitListener) open() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total
}

// limitConn releases its slot in the listener exactly once, on Close.
type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
