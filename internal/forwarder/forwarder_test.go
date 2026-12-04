package forwarder

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var loopback = netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), 0)

// backend is a stand-in for the partner's storage service.
func backend(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Path", r.URL.Path)
		w.Write([]byte("got " + r.Method + " " + string(body)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func dialTo(addr string) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
}

func listen(t *testing.T, cfg Config) *Forwarder {
	t.Helper()
	if !cfg.Listen.IsValid() {
		cfg.Listen = loopback
	}
	f, err := Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func get(t *testing.T, client *http.Client, f *Forwarder, method, path string, body []byte) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://"+f.Addr().String()+path, bytes.NewReader(body))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestSplice(t *testing.T) {
	be := backend(t)
	f := listen(t, Config{Dial: dialTo(be.Listener.Addr().String()), Ready: func() bool { return true }})
	client := &http.Client{}
	defer client.CloseIdleConnections()

	resp, body := get(t, client, f, "GET", "/config", nil)
	if resp.StatusCode != 200 || body != "got GET " || resp.Header.Get("X-Path") != "/config" {
		t.Fatalf("GET: %d %q", resp.StatusCode, body)
	}
	// A larger upload, on the same keep-alive connection.
	big := bytes.Repeat([]byte("0123456789"), 300_000)
	resp, body = get(t, client, f, "POST", "/data/x", big)
	if resp.StatusCode != 200 || body != "got POST "+string(big) {
		t.Fatalf("POST: %d, %d bytes", resp.StatusCode, len(body))
	}
}

func TestRefusedWhenTunnelDown(t *testing.T) {
	var dials atomic.Int32
	f := listen(t, Config{
		Dial: func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("must not dial")
		},
		Ready: func() bool { return false },
	})
	start := time.Now()
	resp, body := get(t, http.DefaultClient, f, "HEAD", "/config", nil)
	if resp.StatusCode != 503 || resp.Status != "503 "+reasonDown {
		t.Fatalf("status %q", resp.Status)
	}
	_ = body
	resp, body = get(t, http.DefaultClient, f, "GET", "/config", nil)
	if resp.StatusCode != 503 || !strings.Contains(body, "tunnel to this partner is down") {
		t.Fatalf("GET: %q %q", resp.Status, body)
	}
	// An upload that is refused still gets the answer, not a reset.
	resp, _ = get(t, http.DefaultClient, f, "POST", "/data/x", bytes.Repeat([]byte("x"), 1<<20))
	if resp.StatusCode != 503 {
		t.Fatalf("POST: %q", resp.Status)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("refusing took %v", time.Since(start))
	}
	if dials.Load() != 0 {
		t.Fatal("dialled while the tunnel was down")
	}
}

func TestDialFailureAndTimeout(t *testing.T) {
	f := listen(t, Config{
		Dial: func(ctx context.Context) (net.Conn, error) { return nil, errors.New("no route") },
	})
	resp, body := get(t, http.DefaultClient, f, "GET", "/keys/", nil)
	if resp.StatusCode != 503 || resp.Status != "503 "+reasonUnreachable || !strings.Contains(body, "could not reach") {
		t.Fatalf("dial failure: %q %q", resp.Status, body)
	}

	// A dial that hangs (the tunnel looks up but the partner does not
	// answer) gives up after DialTimeout.
	f2 := listen(t, Config{
		Dial: func(ctx context.Context) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		DialTimeout: 300 * time.Millisecond,
	})
	start := time.Now()
	resp, _ = get(t, http.DefaultClient, f2, "GET", "/keys/", nil)
	if resp.StatusCode != 503 {
		t.Fatalf("dial timeout: %q", resp.Status)
	}
	if d := time.Since(start); d < 300*time.Millisecond || d > 5*time.Second {
		t.Fatalf("dial timeout answered after %v", d)
	}
}

func TestCloseEndsConnectionsAndFreesPort(t *testing.T) {
	// A backend that accepts and then never answers.
	be, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	go func() {
		for {
			c, err := be.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	f, err := Listen(Config{Listen: loopback, Dial: dialTo(be.Addr().String())})
	if err != nil {
		t.Fatal(err)
	}
	addr := f.Addr()
	c, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	time.Sleep(100 * time.Millisecond) // let the splice start

	closed := make(chan struct{})
	go func() { f.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on a connection in flight")
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 10)); err == nil {
		t.Fatal("the local connection is still open")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the local connection was not closed")
	}
	// The same port can be used again at once (a rebind after a
	// settings change, or the next start).
	f2, err := Listen(Config{Listen: addr, Dial: dialTo(be.Addr().String())})
	if err != nil {
		t.Fatalf("listen again on %s: %v", addr, err)
	}
	f2.Close()
	if err := f.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestListenErrors(t *testing.T) {
	if _, err := Listen(Config{Listen: loopback}); err == nil {
		t.Fatal("no dial function accepted")
	}
	f := listen(t, Config{Dial: dialTo("127.0.0.1:1")})
	if _, err := Listen(Config{Listen: f.Addr(), Dial: dialTo("127.0.0.1:1")}); err == nil {
		t.Fatal("a port in use accepted")
	}
}
