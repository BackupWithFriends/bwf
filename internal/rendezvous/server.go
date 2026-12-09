package rendezvous

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/backupwithfriends/bwf/internal/echo"
)

// Config configures a Server. The zero value of every field means its default.
type Config struct {
	Version            string           // reported by /v1/info; "" means "unknown"
	EchoAddrs          []string         // exactly 0 or 2 UDP listen addresses, default [":41821", ":41822"]; ":0" picks a port (tests)
	AdvertiseEchoPorts []uint16         // override for /v1/info echo_ports (0 or 2 entries)
	MaxMemoryBytes     int64            // default 256 << 20
	MaxBytesPerClient  int64            // stored bytes per IPv4 address or IPv6 /48; default 4 << 20
	MaxWaitersPerIP    int              // per IPv4 address or IPv6 /64; default 16
	MaxWaitersPerNet   int              // per IPv6 /48; default 64
	MaxWaitersTotal    int              // default 10000
	MaxConnsPerClient  int              // LimitListener, per IPv4 address or IPv6 /64; default 64
	MaxConns           int              // LimitListener, in total; default 20000
	RatePerSecond      float64          // HTTP; default 5; < 0 disables
	RateBurst          int              // default 60
	EchoRatePerSecond  float64          // UDP; default 10; < 0 disables
	EchoRateBurst      int              // default 20
	MaxTrackedClients  int              // per limiter; default 100000
	TrustedProxies     []netip.Prefix   // contracts §6.6
	Now                func() time.Time // default time.Now; tests use a fake clock
	Logger             *slog.Logger     // nil discards
}

// withDefaults returns cfg with every zero field set to its default.
func (cfg Config) withDefaults() Config {
	if cfg.Version == "" {
		cfg.Version = "unknown"
	}
	if cfg.EchoAddrs == nil {
		cfg.EchoAddrs = []string{
			":" + strconv.Itoa(int(DefaultEchoPorts[0])),
			":" + strconv.Itoa(int(DefaultEchoPorts[1])),
		}
	}
	if cfg.MaxMemoryBytes == 0 {
		cfg.MaxMemoryBytes = 256 << 20
	}
	if cfg.MaxBytesPerClient == 0 {
		cfg.MaxBytesPerClient = 4 << 20
	}
	if cfg.MaxWaitersPerIP == 0 {
		cfg.MaxWaitersPerIP = 16
	}
	if cfg.MaxWaitersPerNet == 0 {
		cfg.MaxWaitersPerNet = 64
	}
	if cfg.MaxConnsPerClient == 0 {
		cfg.MaxConnsPerClient = 64
	}
	if cfg.MaxConns == 0 {
		cfg.MaxConns = 20000
	}
	if cfg.MaxWaitersTotal == 0 {
		cfg.MaxWaitersTotal = 10000
	}
	if cfg.RatePerSecond == 0 {
		cfg.RatePerSecond = 5
	}
	if cfg.RateBurst == 0 {
		cfg.RateBurst = 60
	}
	if cfg.EchoRatePerSecond == 0 {
		cfg.EchoRatePerSecond = 10
	}
	if cfg.EchoRateBurst == 0 {
		cfg.EchoRateBurst = 20
	}
	if cfg.MaxTrackedClients == 0 {
		cfg.MaxTrackedClients = 100000
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return cfg
}

// Server is the rendezvous service: the HTTP API (as an http.Handler) and
// the UDP echo. Everything is held in memory; nothing is persisted. Plan
// §5.2: a restart loses only data that boxes publish again.
type Server struct {
	cfg    Config
	logger *slog.Logger

	httpLimiter *limiter
	echoLimiter *limiter

	echoConns []*net.UDPConn // every echo socket, for Close
	echoPorts []uint16       // actual ports, in EchoAddrs order

	// mu guards everything below it.
	mu             sync.Mutex
	mailboxes      map[[32]byte]*mailbox
	endpoints      map[slotKey]*endpoint
	waiters        map[slotKey]*waitSet
	waitersByIP    map[netip.Addr]int   // parked long polls per clientKey
	waitersByNet   map[netip.Addr]int   // parked long polls per quotaKey
	waiterCount    int                  // parked long polls in total
	memory         int64                // accounted bytes (contracts §6.5)
	endpointMemory int64                // the part of memory held by endpoint entries
	usage          map[netip.Addr]int64 // stored bytes per quotaKey (tombstones and waiters excluded)

	stats stats

	done      chan struct{} // closed by Close
	closeOnce sync.Once
	wg        sync.WaitGroup // echo goroutines and the sweeper
}

// stats counts refusals for the hourly log line. Only counts: no IDs, no
// addresses.
type stats struct {
	httpRate   atomic.Int64 // HTTP requests refused by the rate limiter
	httpWait   atomic.Int64 // long polls refused by the waiter caps
	httpMemory atomic.Int64 // writes and long polls refused by the memory cap
	httpQuota  atomic.Int64 // writes refused by the per-client quota
	httpConns  atomic.Int64 // connections closed at once by LimitListener
	udpRate    atomic.Int64 // echo requests dropped by the rate limiter
}

// NewServer opens the echo sockets (for each EchoAddr: a udp4 and a udp6
// socket on the same port, like tunnel.SharedBind; a family missing on the
// host is skipped; a taken port is an error), starts the echo goroutines and
// the sweeper, and returns a Server ready to serve HTTP.
// If EchoAddrs is non-nil and empty, no echo is started (HTTP-only tests).
//
// An EchoAddr with an explicit host ("127.0.0.1:0") opens only that one
// socket.
func NewServer(cfg Config) (*Server, error) {
	cfg = cfg.withDefaults()
	if n := len(cfg.EchoAddrs); n != 0 && n != 2 {
		return nil, fmt.Errorf("meeting point: need 0 or 2 echo addresses, got %d", n)
	}
	if n := len(cfg.AdvertiseEchoPorts); n != 0 && n != 2 {
		return nil, fmt.Errorf("meeting point: need 0 or 2 advertised echo ports, got %d", n)
	}
	s := &Server{
		cfg:          cfg,
		logger:       cfg.Logger,
		httpLimiter:  newLimiter(cfg.RatePerSecond, cfg.RateBurst, cfg.MaxTrackedClients, cfg.Now),
		echoLimiter:  newLimiter(cfg.EchoRatePerSecond, cfg.EchoRateBurst, cfg.MaxTrackedClients, cfg.Now),
		mailboxes:    make(map[[32]byte]*mailbox),
		endpoints:    make(map[slotKey]*endpoint),
		waiters:      make(map[slotKey]*waitSet),
		waitersByIP:  make(map[netip.Addr]int),
		waitersByNet: make(map[netip.Addr]int),
		usage:        make(map[netip.Addr]int64),
		done:         make(chan struct{}),
	}

	for _, addr := range cfg.EchoAddrs {
		conns, port, err := openEcho(addr)
		if err != nil {
			s.closeEcho()
			return nil, err
		}
		s.echoConns = append(s.echoConns, conns...)
		s.echoPorts = append(s.echoPorts, port)
	}
	if len(s.echoPorts) == 2 && s.echoPorts[0] == s.echoPorts[1] {
		s.closeEcho()
		return nil, errors.New("meeting point: the two echo ports must differ")
	}

	es := &echo.Server{Allow: s.allowEcho}
	for _, c := range s.echoConns {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			if err := es.Serve(c); err != nil {
				// The error may name our own listening address, which is
				// not a client's; log only the port to stay simple.
				s.logger.Error("echo socket failed", "port", localPort(c), "err", err)
			}
		}()
	}

	s.wg.Add(1)
	go s.housekeeping()
	return s, nil
}

// allowEcho is the echo server's rate-limit hook.
func (s *Server) allowEcho(src netip.Addr) bool {
	ok, _ := s.echoLimiter.allow(clientKey(src))
	if !ok {
		s.stats.udpRate.Add(1)
	}
	return ok
}

// EchoPorts returns the UDP ports actually bound, in EchoAddrs order.
func (s *Server) EchoPorts() []uint16 {
	return append([]uint16(nil), s.echoPorts...)
}

// advertisedEchoPorts returns the echo ports for /v1/info.
func (s *Server) advertisedEchoPorts() []uint16 {
	if len(s.cfg.AdvertiseEchoPorts) > 0 {
		return append([]uint16{}, s.cfg.AdvertiseEchoPorts...)
	}
	return append([]uint16{}, s.echoPorts...)
}

// Close closes the echo sockets, stops the sweeper and wakes every parked
// long poll with 503. It does not stop an http.Server that uses s; call
// http.Server.Shutdown first, then Close. Safe to call more than once.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		s.closeEcho()
		s.wg.Wait()
	})
	return nil
}

// closing reports whether Close has been called.
func (s *Server) closing() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *Server) closeEcho() {
	for _, c := range s.echoConns {
		c.Close()
	}
}

// housekeeping runs the sweeper every minute and logs aggregate counts
// every hour, until Close.
func (s *Server) housekeeping() {
	defer s.wg.Done()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	minutes := 0
	for {
		select {
		case <-s.done:
			return
		case <-tick.C:
			s.sweep()
			minutes++
			if minutes%60 == 0 {
				s.logStats()
			}
		}
	}
}

// logStats writes the hourly aggregate line (contracts §6.8). Refusal
// counters are reset after each line.
func (s *Server) logStats() {
	s.mu.Lock()
	var mailboxes, tombstones int
	for _, mb := range s.mailboxes {
		if mb.tombstone {
			tombstones++
		} else {
			mailboxes++
		}
	}
	endpoints, waiters, memory := len(s.endpoints), s.waiterCount, s.memory
	s.mu.Unlock()
	s.logger.Info("hourly stats",
		"mailboxes", mailboxes,
		"tombstones", tombstones,
		"endpoints", endpoints,
		"waiters", waiters,
		"memory_bytes", memory,
		"refused_http_rate", s.stats.httpRate.Swap(0),
		"refused_http_waiters", s.stats.httpWait.Swap(0),
		"refused_http_memory", s.stats.httpMemory.Swap(0),
		"refused_http_quota", s.stats.httpQuota.Swap(0),
		"refused_connections", s.stats.httpConns.Swap(0),
		"dropped_udp_rate", s.stats.udpRate.Swap(0),
	)
}

// memoryBytes returns the accounted memory (for tests).
func (s *Server) memoryBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.memory
}

// openEcho opens the echo sockets for one configured address and returns
// them with the bound port. With an empty host it opens a udp4 and a udp6
// socket on the same port, like tunnel.SharedBind: a family that does not
// exist on the host is skipped, but a taken port is an error.
func openEcho(addr string) ([]*net.UDPConn, uint16, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, 0, fmt.Errorf("meeting point: echo address %q: %w", addr, err)
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return nil, 0, fmt.Errorf("meeting point: echo address %q: bad port", addr)
	}
	if host != "" {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			return nil, 0, fmt.Errorf("meeting point: echo: %w", err)
		}
		c := pc.(*net.UDPConn)
		return []*net.UDPConn{c}, localPort(c), nil
	}
	v4, v6, p, err := openDualStack(uint16(port))
	if err != nil {
		return nil, 0, err
	}
	var conns []*net.UDPConn
	for _, c := range []*net.UDPConn{v4, v6} {
		if c != nil {
			conns = append(conns, c)
		}
	}
	return conns, p, nil
}

// maxPortTries bounds the retries when a random IPv4 port is taken for IPv6.
const maxPortTries = 100

// openDualStack opens a udp4 and a udp6 socket on the same port. It is a
// copy of the logic in tunnel.openSockets (this package may not import
// internal/tunnel, contracts §0.2).
func openDualStack(port uint16) (v4, v6 *net.UDPConn, actual uint16, err error) {
	for try := 0; ; try++ {
		var err4, err6 error
		v4, err4 = listenUDP("udp4", port)
		p := port
		if v4 != nil {
			p = localPort(v4)
		}
		// IPv6 tries the IPv4 port so both families share one port. Go
		// sets IPV6_V6ONLY on "udp6" sockets, so the two do not collide.
		v6, err6 = listenUDP("udp6", p)
		if v6 != nil && v4 == nil {
			p = localPort(v6)
		}

		switch {
		case err4 == nil && err6 == nil:
			return v4, v6, p, nil

		case err4 != nil && err6 != nil:
			return nil, nil, 0, fmt.Errorf("meeting point: cannot open UDP echo port %d: %w", port, errors.Join(err4, err6))

		case err6 != nil: // IPv4 open, IPv6 failed.
			if !familyAvailable("udp6") {
				return v4, nil, p, nil
			}
			v4.Close()
			if port == 0 && try < maxPortTries {
				continue // the random port is taken for IPv6; pick another
			}
			return nil, nil, 0, fmt.Errorf("meeting point: cannot open UDP echo port %d for IPv6: %w", p, err6)

		default: // IPv6 open, IPv4 failed.
			if !familyAvailable("udp4") {
				return nil, v6, p, nil
			}
			v6.Close()
			return nil, nil, 0, fmt.Errorf("meeting point: cannot open UDP echo port %d for IPv4: %w", port, err4)
		}
	}
}

// listenUDP listens on all addresses of one family ("udp4" or "udp6").
func listenUDP(network string, port uint16) (*net.UDPConn, error) {
	pc, err := net.ListenPacket(network, ":"+strconv.Itoa(int(port)))
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

// localPort returns the local port of an open UDP socket.
func localPort(c *net.UDPConn) uint16 {
	return c.LocalAddr().(*net.UDPAddr).AddrPort().Port()
}

// familyAvailable reports whether this host can open any socket of the
// given network. It tells "this family does not exist here" (tolerated)
// from "this port is taken" (an error).
func familyAvailable(network string) bool {
	c, err := net.ListenPacket(network, ":0")
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// HTTPServer returns an http.Server that serves s with the timeouts of
// contracts §7.4. The caller sets TLSConfig if needed and serves it on a
// listener wrapped with LimitListener.
//
// Its ErrorLog never passes the standard library's text on: lines such as
// "http: TLS handshake error from 203.0.113.9:51234" contain client
// addresses (contracts §6.8). Each line is reduced to a fixed category and
// logged at debug level.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      75 * time.Second, // longer than the 60 s long poll
		IdleTimeout:       30 * time.Second, // idle keep-alive connections cost memory (contracts §7.4)
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          log.New(errorLogWriter{s.logger}, "", 0),
	}
}

// errorLogWriter turns http.Server error-log lines into fixed categories.
// The line itself is never logged.
type errorLogWriter struct{ logger *slog.Logger }

func (w errorLogWriter) Write(p []byte) (int, error) {
	category := "other"
	switch {
	case bytes.Contains(p, []byte("TLS handshake error")):
		category = "tls_handshake"
	case bytes.Contains(p, []byte("Accept error")):
		category = "accept"
	case bytes.Contains(p, []byte("panic serving")):
		category = "panic"
	}
	w.logger.Debug("http server error", "category", category)
	return len(p), nil
}
