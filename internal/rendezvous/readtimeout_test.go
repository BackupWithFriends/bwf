package rendezvous

import (
	"net/http/httptest"
	"testing"
	"time"
)

// TestLongPollOutlivesReadTimeout checks that a long poll is not cut short
// by http.Server.ReadTimeout (30 s in production, shorter than the 60 s
// maximum wait).
func TestLongPollOutlivesReadTimeout(t *testing.T) {
	srv, err := NewServer(Config{EchoAddrs: []string{}, RatePerSecond: -1, Logger: testLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	hs := httptest.NewUnstartedServer(srv)
	hs.Config = srv.HTTPServer()
	hs.Config.ReadTimeout = time.Second
	hs.Start()
	defer hs.Close()

	e := &testEnv{srv: srv, hs: hs}
	expect(t, "PUT a", e.do(t, "PUT", mailboxURL(1, "a"), []byte("A")), 201, "")
	start := time.Now()
	expect(t, "wait=3", e.do(t, "GET", mailboxURL(1, "b")+"?wait=3", nil), 404, "not_found")
	if d := time.Since(start); d < 2900*time.Millisecond {
		t.Fatalf("long poll ended after %v, want about 3 s", d)
	}
}
