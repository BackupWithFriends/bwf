package rendezvous

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func mailboxURL(b byte, slot string) string { return "/v1/mailbox/" + id(b) + "/" + slot }
func endpointURL(b byte, slot string) string {
	return "/v1/endpoints/" + id(b) + "/" + slot
}

func TestMailboxWriteOnce(t *testing.T) {
	e := newEnv(t, Config{})
	p := mailboxURL(1, "a")

	r := e.do(t, "PUT", p, []byte("hello"))
	expect(t, "first PUT", r, 201, "")
	for _, h := range []string{"Cache-Control", "X-Content-Type-Options"} {
		if r.header.Get(h) == "" {
			t.Errorf("missing %s", h)
		}
	}
	expect(t, "identical PUT", e.do(t, "PUT", p, []byte("hello")), 200, "")
	expect(t, "different PUT", e.do(t, "PUT", p, []byte("other")), 409, "conflict")

	r = e.do(t, "GET", p, nil)
	expect(t, "GET", r, 200, "")
	if string(r.body) != "hello" || r.header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("GET: %q %q", r.body, r.header.Get("Content-Type"))
	}
	expect(t, "GET empty slot b", e.do(t, "GET", mailboxURL(1, "b"), nil), 404, "not_found")
	expect(t, "PUT slot b", e.do(t, "PUT", mailboxURL(1, "b"), []byte("x")), 201, "")
}

func TestMailboxSizes(t *testing.T) {
	e := newEnv(t, Config{})
	expect(t, "4096", e.do(t, "PUT", mailboxURL(1, "a"), make([]byte, 4096)), 201, "")
	expect(t, "4097", e.do(t, "PUT", mailboxURL(2, "a"), make([]byte, 4097)), 413, "too_large")
	expect(t, "empty", e.do(t, "PUT", mailboxURL(3, "a"), []byte{}), 400, "bad_request")
	expect(t, "nil body", e.do(t, "PUT", mailboxURL(3, "a"), nil), 400, "bad_request")
}

func TestBadPaths(t *testing.T) {
	e := newEnv(t, Config{})
	good := id(1)
	for _, c := range []struct {
		method, path string
		status       int
		code         string
	}{
		{"GET", "/v1/mailbox/" + good[:63] + "/a", 400, "bad_request"},
		{"GET", "/v1/mailbox/" + good + "0/a", 400, "bad_request"},
		{"GET", "/v1/mailbox/" + strings.ToUpper(id(0xab)) + "/a", 400, "bad_request"},
		{"GET", "/v1/mailbox/" + strings.Repeat("g", 64) + "/a", 400, "bad_request"},
		{"GET", "/v1/mailbox/" + good + "/c", 400, "bad_request"},
		{"GET", "/v1/mailbox/" + good + "/A", 400, "bad_request"},
		{"PUT", "/v1/endpoints/" + good + "/ab", 400, "bad_request"},
		{"DELETE", "/v1/mailbox/zz", 400, "bad_request"},
		{"GET", "/v2/info", 404, "unknown_api"},
		{"GET", "/v1/nothing", 404, "unknown_api"},
		{"GET", "/", 404, "unknown_api"},
		{"GET", "/v1/info/", 404, "unknown_api"},
		{"GET", "/v1/mailbox/" + good + "/a/x", 404, "unknown_api"},
		{"POST", "/v1/info", 405, "method_not_allowed"},
		{"DELETE", "/v1/mailbox/" + good + "/a", 405, "method_not_allowed"},
		{"GET", "/v1/mailbox/" + good, 405, "method_not_allowed"},
		{"DELETE", "/v1/endpoints/" + good + "/a", 405, "method_not_allowed"},
	} {
		r := e.do(t, c.method, c.path, nil)
		expect(t, c.method+" "+c.path, r, c.status, c.code)
		if r.header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s: content type %q", c.method, c.path, r.header.Get("Content-Type"))
		}
		if strings.Contains(string(r.body), good) {
			t.Errorf("%s %s: error repeats the ID", c.method, c.path)
		}
		if c.status == 405 && r.header.Get("Allow") == "" {
			t.Errorf("%s %s: 405 without Allow", c.method, c.path)
		}
	}
}

func TestParseWait(t *testing.T) {
	for _, c := range []struct {
		q    string
		want time.Duration
		ok   bool
	}{
		{"", 0, true},
		{"wait=0", 0, true},
		{"wait=2", 2 * time.Second, true},
		{"wait=60", 60 * time.Second, true},
		{"wait=600", 60 * time.Second, true},
		{"wait=99999999999999999999", 0, false},
		{"wait=-1", 0, false},
		{"wait=x", 0, false},
		{"wait=1.5", 0, false},
		{"wait=", 0, false},
		{"wait=+3", 0, false},
		{"wait=1&wait=2", 0, false},
	} {
		v, _ := url.ParseQuery(c.q)
		got, err := parseWait(v)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("%q: got %v, %v", c.q, got, err)
		}
	}
}

func TestLongPoll(t *testing.T) {
	e := newEnv(t, Config{})
	expect(t, "wait=-1", e.do(t, "GET", mailboxURL(1, "a")+"?wait=-1", nil), 400, "bad_request")
	expect(t, "wait=x", e.do(t, "GET", mailboxURL(1, "a")+"?wait=x", nil), 400, "bad_request")

	t.Run("no mailbox: no wait", func(t *testing.T) {
		// Long polls are held only on mailboxes that exist (contracts
		// §6.2), so waiting on an unknown ID answers at once.
		start := time.Now()
		expect(t, "wait=30", e.do(t, "GET", mailboxURL(1, "b")+"?wait=30", nil), 404, "not_found")
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("waited %v on a mailbox that does not exist", d)
		}
		if len(e.srv.mailboxes) != 0 {
			t.Fatal("waiting created a mailbox")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		expect(t, "PUT a", e.do(t, "PUT", mailboxURL(1, "a"), []byte("A")), 201, "")
		start := time.Now()
		expect(t, "wait=2", e.do(t, "GET", mailboxURL(1, "b")+"?wait=2", nil), 404, "not_found")
		if d := time.Since(start); d < 1900*time.Millisecond || d > 5*time.Second {
			t.Fatalf("waited %v, want about 2 s", d)
		}
	})

	t.Run("woken by PUT", func(t *testing.T) {
		expect(t, "PUT a", e.do(t, "PUT", mailboxURL(2, "a"), []byte("A")), 201, "")
		got := make(chan result, 1)
		start := time.Now()
		go func() { got <- e.do(t, "GET", mailboxURL(2, "b")+"?wait=30", nil) }()
		waitFor(t, "parked waiter", func() bool { return e.srv.parkedWaiters() == 1 })
		// A rewrite of the other slot does not wake it.
		expect(t, "PUT a again", e.do(t, "PUT", mailboxURL(2, "a"), []byte("A")), 200, "")
		expect(t, "PUT b", e.do(t, "PUT", mailboxURL(2, "b"), []byte("B")), 201, "")
		r := <-got
		expect(t, "woken GET", r, 200, "")
		if string(r.body) != "B" || time.Since(start) > 10*time.Second {
			t.Fatalf("got %q after %v", r.body, time.Since(start))
		}
	})

	t.Run("woken by DELETE", func(t *testing.T) {
		expect(t, "PUT a", e.do(t, "PUT", mailboxURL(3, "a"), []byte("A")), 201, "")
		got := make(chan result, 1)
		go func() { got <- e.do(t, "GET", mailboxURL(3, "b")+"?wait=30", nil) }()
		waitFor(t, "parked waiter", func() bool { return e.srv.parkedWaiters() == 1 })
		expect(t, "DELETE", e.do(t, "DELETE", "/v1/mailbox/"+id(3), nil), 204, "")
		expect(t, "woken GET", <-got, 410, "gone")
	})

	if n, m := e.srv.parkedWaiters(), e.srv.memoryBytes(); n != 0 || m != 3*(1+costPerEntry)+costPerTombstone {
		t.Fatalf("after the waits: %d waiters, %d bytes accounted", n, m)
	}
}

func TestCloseWakesWaiters(t *testing.T) {
	e := newEnv(t, Config{})
	expect(t, "PUT a", e.do(t, "PUT", mailboxURL(1, "a"), []byte("A")), 201, "")
	got := make(chan result, 1)
	go func() { got <- e.do(t, "GET", mailboxURL(1, "b")+"?wait=30", nil) }()
	waitFor(t, "parked waiter", func() bool { return e.srv.parkedWaiters() == 1 })
	e.srv.Close()
	r := <-got
	expect(t, "after Close", r, 503, "unavailable")
	if r.header.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After %q", r.header.Get("Retry-After"))
	}
	e.srv.Close() // twice is fine
}

func TestDeleteTombstone(t *testing.T) {
	e := newEnv(t, Config{})
	p := mailboxURL(1, "a")
	expect(t, "PUT", e.do(t, "PUT", p, []byte("x")), 201, "")
	e.clock.Advance(time.Hour)
	expect(t, "DELETE", e.do(t, "DELETE", "/v1/mailbox/"+id(1), nil), 204, "")
	expect(t, "DELETE again", e.do(t, "DELETE", "/v1/mailbox/"+id(1), nil), 204, "")
	expect(t, "GET a", e.do(t, "GET", p, nil), 410, "gone")
	expect(t, "GET b", e.do(t, "GET", mailboxURL(1, "b"), nil), 410, "gone")
	expect(t, "GET a wait", e.do(t, "GET", p+"?wait=5", nil), 410, "gone")
	expect(t, "PUT b", e.do(t, "PUT", mailboxURL(1, "b"), []byte("y")), 410, "gone")
	if m := e.srv.memoryBytes(); m != costPerTombstone {
		t.Fatalf("tombstone accounted as %d", m)
	}

	// The tombstone lives until the mailbox's original expiry (24 h after
	// the first PUT), not 24 h after the DELETE.
	e.clock.Advance(MailboxTTL - time.Hour - time.Second)
	expect(t, "GET just before expiry", e.do(t, "GET", p, nil), 410, "gone")
	e.clock.Advance(time.Second)
	expect(t, "GET after expiry", e.do(t, "GET", p, nil), 404, "not_found")
	expect(t, "PUT after expiry", e.do(t, "PUT", p, []byte("z")), 201, "")
}

func TestDeleteUnknownCreatesNothing(t *testing.T) {
	e := newEnv(t, Config{})
	before := e.srv.memoryBytes()
	expect(t, "DELETE", e.do(t, "DELETE", "/v1/mailbox/"+id(9), nil), 204, "")
	if m := e.srv.memoryBytes(); m != before || len(e.srv.mailboxes) != 0 {
		t.Fatalf("memory %d -> %d, %d mailboxes", before, m, len(e.srv.mailboxes))
	}
	expect(t, "PUT", e.do(t, "PUT", mailboxURL(9, "a"), []byte("x")), 201, "")
}

func TestMailboxExpiry(t *testing.T) {
	e := newEnv(t, Config{})
	expect(t, "PUT a", e.do(t, "PUT", mailboxURL(1, "a"), []byte("x")), 201, "")
	e.clock.Advance(23 * time.Hour)
	// A later write does not extend the mailbox.
	expect(t, "PUT b", e.do(t, "PUT", mailboxURL(1, "b"), []byte("y")), 201, "")
	e.clock.Advance(time.Hour)
	expect(t, "GET a", e.do(t, "GET", mailboxURL(1, "a"), nil), 404, "not_found")
	expect(t, "GET b", e.do(t, "GET", mailboxURL(1, "b"), nil), 404, "not_found")
	if m := e.srv.memoryBytes(); m != 0 {
		t.Fatalf("memory %d after expiry", m)
	}
}

func TestSweeper(t *testing.T) {
	e := newEnv(t, Config{})
	expect(t, "PUT", e.do(t, "PUT", mailboxURL(1, "a"), []byte("x")), 201, "")
	expect(t, "PUT", e.do(t, "PUT", mailboxURL(2, "a"), []byte("x")), 201, "")
	expect(t, "DELETE", e.do(t, "DELETE", "/v1/mailbox/"+id(2), nil), 204, "")
	expect(t, "PUT ep", e.do(t, "PUT", endpointURL(1, "a"), []byte("e")), 204, "")
	e.clock.Advance(MailboxTTL)
	e.srv.sweep()
	if len(e.srv.mailboxes) != 0 || len(e.srv.endpoints) != 1 {
		t.Fatalf("after 24 h: %d mailboxes, %d endpoints", len(e.srv.mailboxes), len(e.srv.endpoints))
	}
	e.clock.Advance(EndpointTTL)
	e.srv.sweep()
	if len(e.srv.endpoints) != 0 || e.srv.memoryBytes() != 0 {
		t.Fatalf("after 30 days: %d endpoints, %d bytes", len(e.srv.endpoints), e.srv.memoryBytes())
	}
	e.srv.logStats() // exercises the hourly line for the log check in TestMain
}

func TestEndpoints(t *testing.T) {
	e := newEnv(t, Config{})
	p := endpointURL(1, "a")
	expect(t, "GET missing", e.do(t, "GET", p, nil), 404, "not_found")
	expect(t, "PUT", e.do(t, "PUT", p, []byte("one")), 204, "")
	expect(t, "overwrite", e.do(t, "PUT", p, []byte("second")), 204, "")
	r := e.do(t, "GET", p+"?wait=10", nil) // wait is ignored
	expect(t, "GET", r, 200, "")
	if string(r.body) != "second" {
		t.Fatalf("GET %q", r.body)
	}
	if m := e.srv.memoryBytes(); m != 6+costPerEntry {
		t.Fatalf("overwrite accounted as %d", m)
	}
	expect(t, "1024", e.do(t, "PUT", endpointURL(2, "b"), make([]byte, 1024)), 204, "")
	expect(t, "1025", e.do(t, "PUT", endpointURL(3, "b"), make([]byte, 1025)), 413, "too_large")
	expect(t, "empty", e.do(t, "PUT", endpointURL(3, "b"), []byte{}), 400, "bad_request")

	// Expiry: 30 days after the last write. A re-PUT extends it.
	e.clock.Advance(20 * 24 * time.Hour)
	expect(t, "re-PUT", e.do(t, "PUT", p, []byte("third")), 204, "")
	e.clock.Advance(20 * 24 * time.Hour)
	expect(t, "GET extended", e.do(t, "GET", p, nil), 200, "")
	expect(t, "GET not extended", e.do(t, "GET", endpointURL(2, "b"), nil), 404, "not_found")
	e.clock.Advance(10 * 24 * time.Hour)
	expect(t, "GET expired", e.do(t, "GET", p, nil), 404, "not_found")
	if m := e.srv.memoryBytes(); m != 0 {
		t.Fatalf("memory %d after expiry", m)
	}
}

func TestInfo(t *testing.T) {
	srv, err := NewServer(Config{
		EchoAddrs: []string{":0", ":0"}, Version: "1.2.3", Logger: testLogger(),
		RatePerSecond: -1, EchoRatePerSecond: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	hs := httptest.NewServer(srv)
	defer hs.Close()

	get := func(h http.Handler) map[string]any {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/info", nil))
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("info: %d %q", rec.Code, rec.Header().Get("Content-Type"))
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := get(srv)
	ports := srv.EchoPorts()
	if len(ports) != 2 || ports[0] == 0 || ports[1] == 0 || ports[0] == ports[1] {
		t.Fatalf("EchoPorts %v", ports)
	}
	want := map[string]any{
		"software":     "bwf-rendezvous",
		"version":      "1.2.3",
		"api_versions": []any{1.0},
		"echo_ports":   []any{float64(ports[0]), float64(ports[1])},
		"limits": map[string]any{
			"mailbox_bytes":        4096.0,
			"endpoint_bytes":       1024.0,
			"max_wait_seconds":     60.0,
			"mailbox_ttl_seconds":  86400.0,
			"endpoint_ttl_seconds": 2592000.0,
		},
	}
	if a, b := mustJSON(t, m), mustJSON(t, want); a != b {
		t.Fatalf("info\n got %s\nwant %s", a, b)
	}

	adv, err := NewServer(Config{EchoAddrs: []string{}, AdvertiseEchoPorts: []uint16{3478, 3479}, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer adv.Close()
	m = get(adv)
	if mustJSON(t, m["echo_ports"]) != "[3478,3479]" || m["version"] != "unknown" {
		t.Fatalf("advertised: %v", m)
	}

	none, err := NewServer(Config{EchoAddrs: []string{}, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer none.Close()
	if s := mustJSON(t, get(none)["echo_ports"]); s != "[]" {
		t.Fatalf("no echo: echo_ports %s", s)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConfigErrors(t *testing.T) {
	if _, err := NewServer(Config{EchoAddrs: []string{":0"}}); err == nil {
		t.Error("one echo address accepted")
	}
	if _, err := NewServer(Config{EchoAddrs: []string{}, AdvertiseEchoPorts: []uint16{1}}); err == nil {
		t.Error("one advertised port accepted")
	}
	// A taken port is an error, never a silent fallback.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	taken := pc.LocalAddr().(*net.UDPAddr).Port
	if _, err := NewServer(Config{EchoAddrs: []string{":0", net.JoinHostPort("127.0.0.1", strconv.Itoa(taken))}}); err == nil {
		t.Error("taken echo port accepted")
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, Config{RatePerSecond: 1, RateBurst: 3})
	for range 3 {
		expect(t, "within burst", e.do(t, "GET", "/v1/info", nil), 200, "")
	}
	r := e.do(t, "GET", "/v1/info", nil)
	expect(t, "over burst", r, 429, "rate_limited")
	if r.header.Get("Retry-After") != "1" {
		t.Fatalf("Retry-After %q", r.header.Get("Retry-After"))
	}
	e.clock.Advance(time.Second)
	expect(t, "refilled", e.do(t, "GET", "/v1/info", nil), 200, "")
	expect(t, "empty again", e.do(t, "GET", "/v1/info", nil), 429, "rate_limited")

	// Slower rate: Retry-After rounds up.
	e2 := newEnv(t, Config{RatePerSecond: 0.3, RateBurst: 1})
	expect(t, "first", e2.do(t, "GET", "/v1/info", nil), 200, "")
	if r := e2.do(t, "GET", "/v1/info", nil); r.header.Get("Retry-After") != "4" {
		t.Fatalf("Retry-After %q, want 4 (ceil 1/0.3)", r.header.Get("Retry-After"))
	}
}

// xff sends a GET /v1/info as if from addr behind the trusted proxy
// 127.0.0.1.
func xff(t *testing.T, e *testEnv, addr string) int {
	return e.do(t, "GET", "/v1/info", nil, "X-Forwarded-For", addr).status
}

func TestRateLimitPerKey(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
	e := newEnv(t, Config{RatePerSecond: 1, RateBurst: 2, TrustedProxies: trusted})

	// Each IPv4 address has its own bucket: 192.0.2.1 uses up its burst
	// of 2, and 192.0.2.2 is unaffected.
	for _, a := range []string{"192.0.2.1", "192.0.2.1"} {
		if s := xff(t, e, a); s != 200 {
			t.Fatalf("%s: %d", a, s)
		}
	}
	if s := xff(t, e, "192.0.2.1"); s != 429 {
		t.Fatalf("192.0.2.1 third request: %d", s)
	}
	if s := xff(t, e, "192.0.2.2"); s != 200 {
		t.Fatalf("192.0.2.2: %d", s)
	}

	// An IPv6 /64 is one client.
	if s := xff(t, e, "2001:db8::1"); s != 200 {
		t.Fatal(s)
	}
	if s := xff(t, e, "2001:db8::ffff:2"); s != 200 {
		t.Fatal(s)
	}
	if s := xff(t, e, "2001:db8::3"); s != 429 {
		t.Fatalf("same /64 third request: %d", s)
	}
	if s := xff(t, e, "2001:db8:0:1::1"); s != 200 {
		t.Fatalf("other /64: %d", s)
	}
}

func TestUntrustedProxyIgnored(t *testing.T) {
	e := newEnv(t, Config{RatePerSecond: 1, RateBurst: 2})
	xff(t, e, "192.0.2.1")
	xff(t, e, "192.0.2.2")
	// Without trusted proxies the header is ignored: all three requests
	// come from 127.0.0.1 and share its bucket.
	if s := xff(t, e, "192.0.2.3"); s != 429 {
		t.Fatalf("X-Forwarded-For from an untrusted peer was used: %d", s)
	}
}

// TestTrackerFull: a full client table fails open, but bounded (contracts
// §6.7): a new client is served from one shared overflow bucket, so that
// whoever fills the table cannot lock new clients out, and refilled
// buckets are evicted to make room.
func TestTrackerFull(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	e := newEnv(t, Config{RatePerSecond: 1, RateBurst: 2, MaxTrackedClients: 2, TrustedProxies: trusted})
	if xff(t, e, "192.0.2.1") != 200 || xff(t, e, "192.0.2.2") != 200 {
		t.Fatal("first two clients refused")
	}
	// The table is full and neither bucket has refilled: a third client
	// shares the overflow bucket (burst 2 x overflowFactor).
	for i := range 2 * overflowFactor {
		if s := xff(t, e, fmt.Sprintf("198.51.100.%d", i%250)); s != 200 {
			t.Fatalf("overflow request %d: %d", i, s)
		}
	}
	r := e.do(t, "GET", "/v1/info", nil, "X-Forwarded-For", "192.0.2.3")
	expect(t, "overflow bucket empty", r, 429, "rate_limited")
	if !r.close {
		t.Fatal("a 429 does not close the connection")
	}
	if n := e.srv.httpLimiter.size(); n != 2 {
		t.Fatalf("%d buckets tracked, want 2", n)
	}
	// Known clients are still served from their own buckets.
	if s := xff(t, e, "192.0.2.1"); s != 200 {
		t.Fatalf("known client: %d", s)
	}
	// Once a bucket has refilled, a new client evicts it and gets its own.
	e.clock.Advance(10 * time.Second)
	if s := xff(t, e, "192.0.2.4"); s != 200 {
		t.Fatalf("new client after the buckets refilled: %d", s)
	}
	if n := e.srv.httpLimiter.size(); n != 1 {
		t.Fatalf("%d buckets after eviction, want 1 (the new client)", n)
	}
	// The sweeper frees the rest.
	e.clock.Advance(10 * time.Second)
	e.srv.sweep()
	if n := e.srv.httpLimiter.size(); n != 0 {
		t.Fatalf("%d buckets after sweep", n)
	}
}

func TestClientAddr(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	for _, c := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"203.0.113.5:1234", nil, "203.0.113.5"},
		{"203.0.113.5:1234", []string{"192.0.2.1"}, "203.0.113.5"}, // untrusted peer
		{"10.0.0.1:1234", nil, "10.0.0.1"},
		{"10.0.0.1:1234", []string{"192.0.2.1"}, "192.0.2.1"},
		{"10.0.0.1:1234", []string{"6.6.6.6, 192.0.2.1"}, "192.0.2.1"},   // forged left entry ignored
		{"10.0.0.1:1234", []string{"192.0.2.1, 10.0.0.2"}, "192.0.2.1"},  // chain of trusted proxies
		{"10.0.0.1:1234", []string{"6.6.6.6", "192.0.2.1"}, "192.0.2.1"}, // several headers
		{"10.0.0.1:1234", []string{"10.0.0.3, 10.0.0.2"}, "10.0.0.1"},    // only trusted: the peer
		{"10.0.0.1:1234", []string{"192.0.2.1, garbage"}, "10.0.0.1"},    // unparseable: the peer
		{"10.0.0.1:1234", []string{"[2001:db8::1]:5555"}, "2001:db8::1"}, // with a port
		{"[fd00::1]:1234", []string{"::ffff:192.0.2.9"}, "192.0.2.9"},    // mapped is unmapped
		{"[::ffff:10.0.0.1]:1234", []string{"192.0.2.1"}, "192.0.2.1"},   // mapped peer
		{"bogus", []string{"192.0.2.1"}, "invalid IP"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := clientAddr(r, trusted).String(); got != c.want {
			t.Errorf("%s %v: got %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestClientKey(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1":               "192.0.2.1",
		"::ffff:192.0.2.1":        "192.0.2.1",
		"2001:db8:1:2:3:4:5:6":    "2001:db8:1:2::",
		"fe80::1%eth0":            "fe80::",
		"2001:db8:1:2:ffff::ffff": "2001:db8:1:2::",
	} {
		if got := clientKey(netip.MustParseAddr(in)).String(); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestWaiterCaps(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	e := newEnv(t, Config{MaxWaitersPerIP: 2, MaxWaitersTotal: 3, TrustedProxies: trusted})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for b := byte(1); b <= 5; b++ {
		expect(t, "PUT a", e.do(t, "PUT", mailboxURL(b, "a"), []byte("A")), 201, "")
	}
	park := func(b byte, from string) {
		req, _ := http.NewRequestWithContext(ctx, "GET", e.hs.URL+mailboxURL(b, "b")+"?wait=30", nil)
		req.Header.Set("X-Forwarded-For", from)
		go func() {
			if resp, err := e.hs.Client().Do(req); err == nil {
				resp.Body.Close()
			}
		}()
	}
	park(1, "192.0.2.1")
	park(2, "192.0.2.1")
	waitFor(t, "two waiters", func() bool { return e.srv.parkedWaiters() == 2 })

	r := e.do(t, "GET", mailboxURL(3, "b")+"?wait=30", nil, "X-Forwarded-For", "192.0.2.1")
	expect(t, "per-IP cap", r, 429, "rate_limited")
	if r.header.Get("Retry-After") != "5" {
		t.Fatalf("Retry-After %q", r.header.Get("Retry-After"))
	}
	// A non-waiting GET is still fine.
	expect(t, "plain GET", e.do(t, "GET", mailboxURL(3, "b"), nil, "X-Forwarded-For", "192.0.2.1"), 404, "not_found")

	park(4, "192.0.2.2")
	waitFor(t, "three waiters", func() bool { return e.srv.parkedWaiters() == 3 })
	expect(t, "total cap", e.do(t, "GET", mailboxURL(5, "b")+"?wait=30", nil, "X-Forwarded-For", "192.0.2.3"), 429, "rate_limited")

	// Clients that go away release their slots and memory.
	cancel()
	waitFor(t, "waiters released", func() bool { return e.srv.parkedWaiters() == 0 })
	if m := e.srv.memoryBytes(); m != 5*(1+costPerEntry) {
		t.Fatalf("memory %d after waiters left, want only the five slots", m)
	}
	e.srv.mu.Lock()
	defer e.srv.mu.Unlock()
	if len(e.srv.waiters) != 0 || len(e.srv.waitersByIP) != 0 || len(e.srv.waitersByNet) != 0 {
		t.Fatalf("leftover registry entries: %d %d %d", len(e.srv.waiters), len(e.srv.waitersByIP), len(e.srv.waitersByNet))
	}
}

// TestWaiterCapPerNet: the /64s of one IPv6 /48 share a waiter cap, so a
// single network cannot take all the long-poll slots.
func TestWaiterCapPerNet(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	e := newEnv(t, Config{MaxWaitersPerIP: 2, MaxWaitersPerNet: 3, TrustedProxies: trusted})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for b := byte(1); b <= 5; b++ {
		expect(t, "PUT a", e.do(t, "PUT", mailboxURL(b, "a"), []byte("A")), 201, "")
	}
	park := func(b byte, from string) {
		req, _ := http.NewRequestWithContext(ctx, "GET", e.hs.URL+mailboxURL(b, "b")+"?wait=30", nil)
		req.Header.Set("X-Forwarded-For", from)
		go func() {
			if resp, err := e.hs.Client().Do(req); err == nil {
				resp.Body.Close()
			}
		}()
	}
	park(1, "2001:db8:1:1::1")
	park(2, "2001:db8:1:2::1")
	park(3, "2001:db8:1:3::1")
	waitFor(t, "three waiters", func() bool { return e.srv.parkedWaiters() == 3 })
	expect(t, "same /48", e.do(t, "GET", mailboxURL(4, "b")+"?wait=30", nil, "X-Forwarded-For", "2001:db8:1:4::1"), 429, "rate_limited")
	// Another /48 is not affected.
	park(5, "2001:db8:2::1")
	waitFor(t, "four waiters", func() bool { return e.srv.parkedWaiters() == 4 })
}

func TestMemoryCap(t *testing.T) {
	// Room for two 100-byte slots plus one tombstone.
	limit := int64(2*(100+costPerEntry) + costPerTombstone)
	e := newEnv(t, Config{MaxMemoryBytes: limit})
	body := bytes.Repeat([]byte("x"), 100)
	expect(t, "first", e.do(t, "PUT", mailboxURL(1, "a"), body), 201, "")
	expect(t, "second", e.do(t, "PUT", mailboxURL(2, "a"), body), 201, "")
	r := e.do(t, "PUT", mailboxURL(3, "a"), body)
	expect(t, "over the cap", r, 503, "unavailable")
	if r.header.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After %q", r.header.Get("Retry-After"))
	}
	expect(t, "endpoint over the cap", e.do(t, "PUT", endpointURL(1, "a"), []byte("e")), 503, "unavailable")
	expect(t, "long poll over the cap", e.do(t, "GET", mailboxURL(1, "b")+"?wait=5", nil), 503, "unavailable")

	// Reads and identical re-PUTs still work.
	expect(t, "read", e.do(t, "GET", mailboxURL(1, "a"), nil), 200, "")
	expect(t, "identical re-PUT", e.do(t, "PUT", mailboxURL(1, "a"), body), 200, "")
	expect(t, "read missing", e.do(t, "GET", mailboxURL(3, "a"), nil), 404, "not_found")

	// DELETE is always served and frees memory.
	expect(t, "DELETE", e.do(t, "DELETE", "/v1/mailbox/"+id(1), nil), 204, "")
	expect(t, "fits again", e.do(t, "PUT", mailboxURL(3, "a"), body), 201, "")
}

func TestShutdownRefusesNewRequests(t *testing.T) {
	e := newEnv(t, Config{})
	e.srv.Close()
	expect(t, "after Close", e.do(t, "GET", "/v1/info", nil), 503, "unavailable")
}

// boom panics in a function whose argument is a secret-looking ID, to show
// that the recovery log does not print argument values.
func boom(id [32]byte) { panic(id) }

func TestPanicRecovery(t *testing.T) {
	srv, err := NewServer(Config{EchoAddrs: []string{}, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	rec := httptest.NewRecorder()
	func() {
		defer srv.recoverPanic(rec)
		boom(idBytes(0xcd))
	}()
	if rec.Code != 500 {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(suiteLog.String(), "panic in HTTP handler") {
		t.Fatal("panic not logged")
	}
}

// TestErrorLogRedacted provokes the standard library's "TLS handshake
// error from IP:port" line and checks that only a category reaches the log.
func TestErrorLogRedacted(t *testing.T) {
	srv, err := NewServer(Config{EchoAddrs: []string{}, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	hs := httptest.NewUnstartedServer(srv)
	hs.Config = srv.HTTPServer()
	hs.StartTLS()
	defer hs.Close()

	c, err := net.Dial("tcp", hs.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("this is not TLS\r\n\r\n"))
	c.Close()
	waitFor(t, "error log line", func() bool {
		return strings.Contains(suiteLog.String(), "category=tls_handshake")
	})

	// A real TLS client still works.
	cl := hs.Client()
	cl.Transport.(*http.Transport).TLSClientConfig.MinVersion = tls.VersionTLS12
	resp, err := cl.Get(hs.URL + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}
