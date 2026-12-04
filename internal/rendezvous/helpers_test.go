package rendezvous

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// suiteLog collects every log line written by any server in this test
// suite: slog output and http.Server.ErrorLog. TestMain checks it for
// leaked IDs and client addresses (contracts §14.2, "Logging").
var suiteLog syncBuffer

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var (
	hex64Run      = regexp.MustCompile(`[0-9a-fA-F]{64}`)
	loopbackColon = regexp.MustCompile(`127\.0\.0\.1:\d+|\[::1\]:\d+`)
)

func TestMain(m *testing.M) {
	code := m.Run()
	out := suiteLog.String()
	if hex64Run.MatchString(out) {
		fmt.Fprintf(os.Stderr, "FAIL: logs contain a 64-hex-character run:\n%s\n", out)
		code = 1
	}
	if loopbackColon.MatchString(out) {
		fmt.Fprintf(os.Stderr, "FAIL: logs contain a client address:\n%s\n", out)
		code = 1
	}
	// When the whole suite ran, some lines must have been captured;
	// otherwise the checks above prove nothing.
	if f := flag.Lookup("test.run"); code == 0 && f != nil && f.Value.String() == "" && !strings.Contains(out, "hourly stats") {
		fmt.Fprintf(os.Stderr, "FAIL: the log check saw no log lines at all; is the capture wired up?\n")
		code = 1
	}
	os.Exit(code)
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&suiteLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// fakeClock is a manually advanced clock for Config.Now.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// testEnv is a Server behind an httptest.Server.
type testEnv struct {
	srv   *Server
	hs    *httptest.Server
	clock *fakeClock
}

// newEnv starts a Server with HTTP only (no echo), rate limits off and a
// fake clock, unless cfg says otherwise.
func newEnv(t *testing.T, cfg Config) *testEnv {
	t.Helper()
	clock := newFakeClock()
	if cfg.Now == nil {
		cfg.Now = clock.Now
	}
	if cfg.EchoAddrs == nil {
		cfg.EchoAddrs = []string{}
	}
	if cfg.RatePerSecond == 0 {
		cfg.RatePerSecond = -1
	}
	if cfg.EchoRatePerSecond == 0 {
		cfg.EchoRatePerSecond = -1
	}
	if cfg.Logger == nil {
		cfg.Logger = testLogger()
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewUnstartedServer(srv)
	hs.Config = srv.HTTPServer()
	hs.Config.Handler = srv
	hs.Start()
	t.Cleanup(func() {
		hs.Close()
		srv.Close()
	})
	return &testEnv{srv: srv, hs: hs, clock: clock}
}

// result is a finished HTTP exchange.
type result struct {
	status int
	header http.Header
	body   []byte
	close  bool // the server asked to close the connection (Connection: close)
}

// do sends one request. hdr may set extra headers (pairs of name, value).
func (e *testEnv) do(t *testing.T, method, path string, body []byte, hdr ...string) result {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.hs.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := e.hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return result{resp.StatusCode, resp.Header, b, resp.Close}
}

// expect fails unless r has the given status (and, for errors, code).
func expect(t *testing.T, what string, r result, status int, code string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("%s: status %d, want %d (body %q)", what, r.status, status, r.body)
	}
	if code != "" && !strings.Contains(string(r.body), `"error":"`+code+`"`) {
		t.Fatalf("%s: body %q, want error code %q", what, r.body, code)
	}
}

// id returns a test ID whose bytes are all b, as a path component.
func id(b byte) string {
	return strings.Repeat(fmt.Sprintf("%02x", b), 32)
}

// idBytes returns the [32]byte form of id(b).
func idBytes(b byte) [32]byte {
	var a [32]byte
	for i := range a {
		a[i] = b
	}
	return a
}

// waitFor polls cond until it is true or a few seconds pass.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *Server) parkedWaiters() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiterCount
}
