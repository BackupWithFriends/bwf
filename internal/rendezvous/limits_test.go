package rendezvous

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

// putFrom PUTs body to path as if from addr (behind the trusted proxy
// 127.0.0.1) and returns the status.
func putFrom(t *testing.T, e *testEnv, path, addr string, body []byte) int {
	t.Helper()
	return e.do(t, "PUT", path, body, "X-Forwarded-For", addr).status
}

func trustLoopback() []netip.Prefix {
	return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
}

// endpointPath returns a distinct endpoint URL for each n.
func epPath(n int) string {
	return fmt.Sprintf("/v1/endpoints/%064x/a", n)
}

// TestPerClientQuota: one IPv4 address, or one IPv6 /48, can store at most
// MaxBytesPerClient; an entry belongs to its last writer (contracts §6.5).
func TestPerClientQuota(t *testing.T) {
	per := int64(costPerEntry + 100)
	e := newEnv(t, Config{MaxBytesPerClient: 3 * per, TrustedProxies: trustLoopback()})
	body := make([]byte, 100)

	for n := range 3 {
		if s := putFrom(t, e, epPath(n), "192.0.2.1", body); s != 204 {
			t.Fatalf("entry %d: %d", n, s)
		}
	}
	r := e.do(t, "PUT", epPath(3), body, "X-Forwarded-For", "192.0.2.1")
	expect(t, "fourth entry", r, 429, "rate_limited")
	if r.header.Get("Retry-After") != quotaRetry || !r.close {
		t.Fatalf("quota refusal: Retry-After %q, close %v", r.header.Get("Retry-After"), r.close)
	}
	// Mailboxes count too.
	if s := putFrom(t, e, mailboxURL(1, "a"), "192.0.2.1", body); s != 429 {
		t.Fatalf("mailbox over quota: %d", s)
	}
	// Overwriting one's own entry is not counted twice.
	if s := putFrom(t, e, epPath(0), "192.0.2.1", body); s != 204 {
		t.Fatalf("overwrite of own entry: %d", s)
	}
	// Another address has its own quota.
	if s := putFrom(t, e, epPath(3), "192.0.2.2", body); s != 204 {
		t.Fatalf("other client: %d", s)
	}
	// A box that moves to a new address takes its entry along: the old
	// address's quota is freed.
	if s := putFrom(t, e, epPath(1), "192.0.2.2", body); s != 204 {
		t.Fatalf("overwrite from the new address: %d", s)
	}
	if s := putFrom(t, e, epPath(4), "192.0.2.1", body); s != 204 {
		t.Fatalf("old address after its entry moved: %d", s)
	}

	// The /64s of one IPv6 /48 share one quota.
	for i := range 3 {
		if s := putFrom(t, e, epPath(10+i), fmt.Sprintf("2001:db8:7:%x::1", i), body); s != 204 {
			t.Fatalf("IPv6 entry %d: %d", i, s)
		}
	}
	if s := putFrom(t, e, epPath(13), "2001:db8:7:ff::1", body); s != 429 {
		t.Fatalf("fourth /64 of the same /48: %d", s)
	}
	if s := putFrom(t, e, epPath(13), "2001:db8:8::1", body); s != 204 {
		t.Fatalf("another /48: %d", s)
	}

	// Expiry releases the quota.
	e.clock.Advance(EndpointTTL)
	e.srv.sweep()
	e.srv.mu.Lock()
	n := len(e.srv.usage)
	e.srv.mu.Unlock()
	if n != 0 || e.srv.memoryBytes() != 0 {
		t.Fatalf("after expiry: %d quota entries, %d bytes", n, e.srv.memoryBytes())
	}
}

// TestEndpointShare: endpoint entries can use at most 3/4 of the memory
// cap, so pairing (mailboxes and long polls) always has room.
func TestEndpointShare(t *testing.T) {
	per := int64(costPerEntry + 100)
	e := newEnv(t, Config{MaxMemoryBytes: 8 * per, MaxBytesPerClient: 100 * per, TrustedProxies: trustLoopback()})
	body := make([]byte, 100)
	n := 0
	for ; ; n++ {
		s := putFrom(t, e, epPath(n), fmt.Sprintf("192.0.2.%d", n+1), body)
		if s == 503 {
			break
		}
		if s != 204 || n > 10 {
			t.Fatalf("endpoint %d: %d", n, s)
		}
	}
	if n != 6 {
		t.Fatalf("%d endpoint entries fit, want 6 (3/4 of 8)", n)
	}
	// Mailboxes still fit.
	if s := putFrom(t, e, mailboxURL(1, "a"), "198.51.100.1", body); s != 201 {
		t.Fatalf("mailbox with the endpoint share full: %d", s)
	}
	if s := putFrom(t, e, mailboxURL(1, "b"), "198.51.100.2", body); s != 201 {
		t.Fatalf("second mailbox slot: %d", s)
	}
	// An overwrite that does not grow is still allowed.
	if s := putFrom(t, e, epPath(0), "192.0.2.1", body); s != 204 {
		t.Fatalf("overwrite with the share full: %d", s)
	}
}

// TestStoredBodyIsExact: a stored body keeps no larger backing array than
// its own length (io.ReadAll's buffer would be at least 512 bytes).
func TestStoredBodyIsExact(t *testing.T) {
	e := newEnv(t, Config{})
	expect(t, "PUT mailbox", e.do(t, "PUT", mailboxURL(1, "a"), []byte("x")), 201, "")
	expect(t, "PUT endpoint", e.do(t, "PUT", endpointURL(1, "a"), []byte("y")), 204, "")
	e.srv.mu.Lock()
	defer e.srv.mu.Unlock()
	if b := e.srv.mailboxes[idBytes(1)].slots[0]; cap(b) != 1 {
		t.Errorf("mailbox body: len %d cap %d", len(b), cap(b))
	}
	if b := e.srv.endpoints[slotKey{idBytes(1), SlotA}].body; cap(b) != 1 {
		t.Errorf("endpoint body: len %d cap %d", len(b), cap(b))
	}
	if e.srv.memory != 2*(1+costPerEntry) {
		t.Errorf("accounted %d", e.srv.memory)
	}
}

// heapAfterGC returns the live heap after two collections.
func heapAfterGC() uint64 {
	var ms runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// TestMemoryChargesCoverHeap measures the real heap cost of stored items
// and checks that each costs no more than it is charged, so that
// MaxMemoryBytes really bounds memory (contracts §6.5). Parked long polls
// are charged costPerWaiter (24 KiB); a review measured about 22 KB for
// one over real TCP, including both goroutines and the connection's
// buffers.
func TestMemoryChargesCoverHeap(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation sizes")
	}
	if testing.Short() {
		t.Skip("slow")
	}
	const n = 20000
	clock := newFakeClock()
	srv, err := NewServer(Config{EchoAddrs: []string{}, Now: clock.Now, MaxBytesPerClient: 1 << 40, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	owner := netip.MustParseAddr("192.0.2.1")
	idFor := func(i int) (id [32]byte) {
		id[0], id[1], id[2] = byte(i), byte(i>>8), byte(i>>16)
		return id
	}
	measure := func(name string, charged int64, add func(i int)) {
		t.Helper()
		before := heapAfterGC()
		srv.mu.Lock()
		for i := range n {
			add(i)
		}
		srv.mu.Unlock()
		after := heapAfterGC()
		per := (float64(after) - float64(before)) / n
		t.Logf("%s: %.0f bytes on the heap each, charged %d", name, per, charged)
		if per > float64(charged) {
			t.Errorf("%s costs %.0f bytes but is charged only %d", name, per, charged)
		}
	}
	now := clock.Now()
	measure("1-byte endpoint entry", 1+costPerEntry, func(i int) {
		srv.putEndpointLocked(slotKey{idFor(i), SlotA}, []byte{1}, owner, now)
	})
	measure("1-byte mailbox", 1+costPerEntry, func(i int) {
		id := idFor(i)
		id[31] = 1
		srv.putMailboxLocked(id, SlotA, []byte{1}, owner, now)
	})
	// A tombstone is what deleteMailboxLocked leaves: a mailbox with no
	// slots. Built directly, because a delete also frees the slot.
	measure("tombstone", costPerTombstone, func(i int) {
		id := idFor(i)
		id[31] = 2
		srv.mailboxes[id] = &mailbox{tombstone: true, expires: now.Add(MailboxTTL)}
	})
	runtime.KeepAlive(srv)
}

// startLimited serves a LimitListener over a fresh loopback listener with
// cfg, accepting into a channel. It returns the listener and a dial func.
func startLimited(t *testing.T, cfg Config) (*Server, *limitListener, chan net.Conn, func() net.Conn) {
	t.Helper()
	cfg.EchoAddrs = []string{}
	cfg.Logger = testLogger()
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := srv.LimitListener(raw).(*limitListener)
	t.Cleanup(func() { ln.Close() })
	accepted := make(chan net.Conn, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	dial := func() net.Conn {
		c, err := net.Dial("tcp", raw.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	return srv, ln, accepted, dial
}

// closedByServer reports whether the server closed c at once.
func closedByServer(c net.Conn) bool {
	c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	_, err := c.Read(make([]byte, 1))
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return false
	}
	return true
}

// TestLimitListener: total and per-client connection caps, with trusted
// proxies counted in the total only (contracts §7.4).
func TestLimitListener(t *testing.T) {
	srv, ln, accepted, dial := startLimited(t, Config{MaxConnsPerClient: 2, MaxConns: 3})
	dial()
	dial()
	waitFor(t, "two connections", func() bool { return ln.open() == 2 })
	if c := dial(); !closedByServer(c) {
		t.Fatal("a third connection from one client was kept")
	}
	if ln.open() != 2 || srv.stats.httpConns.Load() != 1 {
		t.Fatalf("open %d, refused %d", ln.open(), srv.stats.httpConns.Load())
	}
	// Closing one frees its slot.
	(<-accepted).Close()
	waitFor(t, "slot released", func() bool { return ln.open() == 1 })
	dial()
	waitFor(t, "two again", func() bool { return ln.open() == 2 })

	t.Run("trusted proxy", func(t *testing.T) {
		// A trusted proxy is not held to the per-client cap, only to the
		// total.
		_, ln, _, dial := startLimited(t, Config{MaxConnsPerClient: 1, MaxConns: 3,
			TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
		dial()
		dial()
		dial()
		waitFor(t, "three", func() bool { return ln.open() == 3 })
		if c := dial(); !closedByServer(c) {
			t.Fatal("a connection over the total cap was kept")
		}
	})
}

// TestLimitListenerHTTP: the listener works under http.Server, and a
// connection's slot is released when the server closes it.
func TestLimitListenerHTTP(t *testing.T) {
	srv, err := NewServer(Config{EchoAddrs: []string{}, RatePerSecond: -1, MaxConnsPerClient: 1, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := srv.LimitListener(raw).(*limitListener)
	hs := srv.HTTPServer()
	go hs.Serve(ln)
	defer hs.Close()
	for i := range 3 {
		// A new client (and connection) each time: the previous one must
		// have been released by the time the next one arrives.
		c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := c.Get("http://" + raw.Addr().String() + "/v1/info")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		resp.Body.Close()
		waitFor(t, "connection released", func() bool { return ln.open() == 0 })
	}
}

// TestEchoTrackerFullFailsOpen: spoofed sources that fill the echo
// limiter's table cannot stop a new, legitimate box from being answered
// (contracts §6.7).
func TestEchoTrackerFullFailsOpen(t *testing.T) {
	clock := newFakeClock()
	srv, err := NewServer(Config{EchoAddrs: []string{}, Now: clock.Now, MaxTrackedClients: 1000, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for i := range 1000 {
		src := netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)})
		srv.allowEcho(src)
	}
	if n := srv.echoLimiter.size(); n != 1000 {
		t.Fatalf("%d tracked", n)
	}
	legit := netip.MustParseAddr("203.0.113.5")
	if !srv.allowEcho(legit) {
		t.Fatal("a new source was refused while the table was full")
	}
	// Two seconds later every spoofed bucket has refilled, so the next
	// new source evicts them and gets a bucket of its own.
	clock.Advance(2 * time.Second)
	if !srv.allowEcho(netip.MustParseAddr("203.0.113.6")) {
		t.Fatal("refused after the spoofed buckets refilled")
	}
	if n := srv.echoLimiter.size(); n != 1 {
		t.Fatalf("%d tracked after eviction, want 1", n)
	}
}
