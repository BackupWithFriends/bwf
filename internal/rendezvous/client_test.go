package rendezvous

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// clientFor returns a Client for a testEnv's plain-HTTP server.
func clientFor(t *testing.T, e *testEnv) *Client {
	t.Helper()
	a, err := ParseAddress(e.hs.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !a.PlainHTTP {
		t.Fatalf("%s parsed as https", e.hs.URL)
	}
	return NewClient(a, ClientOptions{UserAgent: "bwf/test"})
}

func TestClientIntegration(t *testing.T) {
	e := newEnv(t, Config{Version: "9.9.9"})
	c := clientFor(t, e)
	ctx := context.Background()
	mb, pair := idBytes(1), idBytes(2)

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Software != "bwf-rendezvous" || info.Version != "9.9.9" || info.Limits.MailboxBytes != 4096 {
		t.Fatalf("info %+v", info)
	}
	if err := info.CheckVersion("x"); err != nil {
		t.Fatal(err)
	}

	// Mailbox: write-once, idempotent re-PUT, conflict.
	if err := c.PutMailbox(ctx, mb, SlotA, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.PutMailbox(ctx, mb, SlotA, []byte("hello")); err != nil {
		t.Fatalf("identical re-PUT: %v", err)
	}
	if err := c.PutMailbox(ctx, mb, SlotA, []byte("other")); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if b, err := c.GetMailbox(ctx, mb, SlotA, 0); err != nil || string(b) != "hello" {
		t.Fatalf("get: %q %v", b, err)
	}
	if _, err := c.GetMailbox(ctx, mb, SlotB, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty slot: %v", err)
	}
	if err := c.PutMailbox(ctx, mb, SlotB, make([]byte, MaxMailboxBody+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if err := c.PutMailbox(ctx, mb, Slot('c'), []byte("x")); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad slot: %v", err)
	}

	// Long poll woken by a write.
	got := make(chan []byte, 1)
	go func() {
		b, err := c.GetMailbox(ctx, mb, SlotB, 30*time.Second)
		if err != nil {
			t.Error(err)
		}
		got <- b
	}()
	waitFor(t, "parked waiter", func() bool { return e.srv.parkedWaiters() == 1 })
	if err := c.PutMailbox(ctx, mb, SlotB, []byte("reply")); err != nil {
		t.Fatal(err)
	}
	if b := <-got; string(b) != "reply" {
		t.Fatalf("long poll got %q", b)
	}

	// Delete, twice, then gone.
	for range 2 {
		if err := c.DeleteMailbox(ctx, mb); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.GetMailbox(ctx, mb, SlotA, 0); !errors.Is(err, ErrGone) {
		t.Fatalf("after delete: %v", err)
	}
	if err := c.PutMailbox(ctx, mb, SlotA, []byte("hello")); !errors.Is(err, ErrGone) {
		t.Fatalf("PUT after delete: %v", err)
	}

	// Endpoints.
	if _, err := c.GetEndpoint(ctx, pair, SlotA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing endpoint: %v", err)
	}
	for _, body := range []string{"one", "two"} {
		if err := c.PutEndpoint(ctx, pair, SlotA, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := c.GetEndpoint(ctx, pair, SlotA); err != nil || string(b) != "two" {
		t.Fatalf("endpoint: %q %v", b, err)
	}
	if err := c.PutEndpoint(ctx, pair, SlotB, make([]byte, MaxEndpointBody+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("endpoint too large: %v", err)
	}
}

func TestClientRateLimited(t *testing.T) {
	e := newEnv(t, Config{RatePerSecond: 1, RateBurst: 1})
	c := clientFor(t, e)
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := c.Info(context.Background())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("got %v", err)
	}
	if d, ok := RetryAfter(err); !ok || d != time.Second {
		t.Fatalf("RetryAfter %v %v", d, ok)
	}
	if _, ok := RetryAfter(ErrNotFound); ok {
		t.Fatal("RetryAfter on a plain error")
	}
}

// TestClientStatusMapping checks every status against a fake server.
func TestClientStatusMapping(t *testing.T) {
	var status int
	var code string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		if status >= 300 && status < 400 {
			w.Header().Set("Location", "http://elsewhere.invalid/")
		}
		writeError(w, status, code, "a message the client should not show")
	}))
	defer hs.Close()
	a, _ := ParseAddress(hs.URL)
	c := NewClient(a, ClientOptions{HTTPClient: hs.Client()})

	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{400, "bad_request", ErrBadRequest},
		{404, "not_found", ErrNotFound},
		{404, "unknown_api", ErrUnknownAPI},
		{404, "", ErrNotFound},
		{405, "method_not_allowed", ErrUnknownAPI},
		{409, "conflict", ErrConflict},
		{410, "gone", ErrGone},
		{413, "too_large", ErrTooLarge},
		{429, "rate_limited", ErrRateLimited},
		{503, "unavailable", ErrUnavailable},
		{500, "internal", ErrUnavailable},
		{502, "", ErrUnavailable},
		{403, "", ErrBadRequest},
		{302, "", ErrUnknownAPI}, // redirects are not followed
	} {
		status, code = tc.status, tc.code
		_, err := c.GetMailbox(context.Background(), idBytes(5), SlotA, 0)
		if !errors.Is(err, tc.want) {
			t.Errorf("%d %q: got %v, want %v", tc.status, tc.code, err, tc.want)
			continue
		}
		if d, ok := RetryAfter(err); !ok || d != 7*time.Second {
			t.Errorf("%d: RetryAfter %v %v", tc.status, d, ok)
		}
		msg := err.Error()
		if hex64Run.MatchString(msg) || strings.Contains(msg, "should not show") || !strings.Contains(msg, "get mailbox") {
			t.Errorf("%d: error %q", tc.status, msg)
		}
	}
}

// TestClientErrorsHaveNoIDs checks contracts §0.4: transport errors carry
// no URL, so no ID.
func TestClientErrorsHaveNoIDs(t *testing.T) {
	// A port with nothing listening: connection refused.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().(*net.TCPAddr).AddrPort()
	l.Close()
	c := NewClient(Address{Host: "127.0.0.1", Port: addr.Port(), PlainHTTP: true}, ClientOptions{})
	ctx := context.Background()
	mb := idBytes(0xab)

	errs := []error{
		c.PutMailbox(ctx, mb, SlotA, []byte("x")),
		c.DeleteMailbox(ctx, mb),
		c.PutEndpoint(ctx, mb, SlotB, []byte("x")),
	}
	_, e1 := c.GetMailbox(ctx, mb, SlotA, time.Second)
	_, e2 := c.GetEndpoint(ctx, mb, SlotA)
	errs = append(errs, e1, e2)
	for _, err := range errs {
		if err == nil {
			t.Fatal("no error from a refused connection")
		}
		if hex64Run.MatchString(err.Error()) || strings.Contains(err.Error(), "/v1/") {
			t.Fatalf("error leaks the URL: %q", err)
		}
		if !strings.HasPrefix(err.Error(), "meeting point 127.0.0.1:") {
			t.Fatalf("error %q does not name the host", err)
		}
	}

	// A deadline: the inner error still matches errors.Is.
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer hang.Close()
	a, _ := ParseAddress(hang.URL)
	c = NewClient(a, ClientOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = c.GetMailbox(ctx, mb, SlotA, 0)
	if !errors.Is(err, context.DeadlineExceeded) || hex64Run.MatchString(err.Error()) {
		t.Fatalf("deadline error %q", err)
	}
}

// TestClientOversizedResponse: a hostile server cannot make the client
// read an unbounded body.
func TestClientOversizedResponse(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, MaxEndpointBody+1))
	}))
	defer hs.Close()
	a, _ := ParseAddress(hs.URL)
	c := NewClient(a, ClientOptions{})
	if _, err := c.GetEndpoint(context.Background(), idBytes(1), SlotA); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestCheckVersion(t *testing.T) {
	err := Info{APIVersions: []int{2, 3}}.CheckVersion("rv.example.org")
	var ve *VersionError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v", err)
	}
	want := "no common meeting point API version: this server supports [1], the meeting point at rv.example.org supports [2 3]"
	if err.Error() != want {
		t.Fatalf("got  %q\nwant %q", err, want)
	}
	if (Info{APIVersions: []int{2, 1}}).CheckVersion("x") != nil {
		t.Fatal("version 1 not found")
	}
}

func TestParseAddress(t *testing.T) {
	for _, c := range []struct {
		in, want, hostPort, base string
	}{
		{"backupwithfriends.com", "backupwithfriends.com", "backupwithfriends.com", "https://backupwithfriends.com:443"},
		{"BackupWithFriends.COM.", "backupwithfriends.com", "backupwithfriends.com", "https://backupwithfriends.com:443"},
		{"rv.example.org:8443", "rv.example.org:8443", "rv.example.org:8443", "https://rv.example.org:8443"},
		{"https://rv.example.org/", "rv.example.org", "rv.example.org", "https://rv.example.org:443"},
		{"https://rv.example.org:443", "rv.example.org", "rv.example.org", "https://rv.example.org:443"},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080", "127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http://localhost", "http://localhost:80", "localhost:80", "http://localhost:80"},
		{"[2001:db8::1]", "[2001:db8::1]", "[2001:db8::1]", "https://[2001:db8::1]:443"},
		{"[2001:DB8::1]:9000", "[2001:db8::1]:9000", "[2001:db8::1]:9000", "https://[2001:db8::1]:9000"},
		{"http://[::1]:8080/", "http://[::1]:8080", "[::1]:8080", "http://[::1]:8080"},
		{"192.0.2.1", "192.0.2.1", "192.0.2.1", "https://192.0.2.1:443"},
		{"localhost", "localhost", "localhost", "https://localhost:443"},
	} {
		a, err := ParseAddress(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if a.String() != c.want || a.HostPort() != c.hostPort || a.BaseURL() != c.base {
			t.Errorf("%q: String %q HostPort %q BaseURL %q", c.in, a.String(), a.HostPort(), a.BaseURL())
		}
		if a.Port == 0 {
			t.Errorf("%q: port 0", c.in)
		}
		// The stored form parses back to the same Address.
		if b, err := ParseAddress(a.String()); err != nil || b != a {
			t.Errorf("%q: round trip %+v %v", c.in, b, err)
		}
	}
	for _, bad := range []string{
		"", "ftp://x", "https://x/path", "x/y", "x?y", "user@x", "x:", "x:0", "x:65536", "x:08",
		"x:+1", "2001:db8::1", "[2001:db8::1", "[2001:db8::1]x", "[fe80::1%eth0]:1", "[192.0.2.1]",
		"-x.com", "x-.com", "a..b", "ex_ample.com", "exämple.com", strings.Repeat("a", 64) + ".com",
		"https://", ".",
	} {
		if a, err := ParseAddress(bad); err == nil {
			t.Errorf("%q accepted as %+v", bad, a)
		}
	}
}

func TestSlotString(t *testing.T) {
	if SlotA.String() != "a" || SlotB.String() != "b" || Slot('c').String() == "c" {
		t.Fatal("Slot.String")
	}
	// The listing is in the contract as these exact values.
	if SlotA != 'a' || SlotB != 'b' {
		t.Fatal("slot values")
	}
}
