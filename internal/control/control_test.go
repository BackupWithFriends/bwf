package control

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/tunnel"
)

// newTestServer serves the control API with httptest. Every caller from
// 127.0.0.1 is the pairing "p1" unless identify is given.
func newTestServer(t *testing.T, cfg ServerConfig) *httptest.Server {
	t.Helper()
	if cfg.Identify == nil {
		cfg.Identify = func(a netip.Addr) (string, bool) {
			return "p1", a == netip.MustParseAddr("127.0.0.1")
		}
	}
	if cfg.Software == "" {
		cfg.Software = "bwf/server"
	}
	srv := httptest.NewServer(NewServer(cfg))
	t.Cleanup(srv.Close)
	return srv
}

// clientFor returns a Client whose dialer ignores the target and connects
// to the httptest server.
func clientFor(t *testing.T, srv *httptest.Server, versions []int) *Client {
	t.Helper()
	addr := srv.Listener.Addr().String()
	return NewClient(ClientConfig{
		Software: "bwf/client",
		Versions: versions,
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
	})
}

var partnerAddr = netip.MustParseAddr("fd00::1")

func TestHelloAgrees(t *testing.T) {
	var (
		mu     sync.Mutex
		gotID  string
		gotReq HelloRequest
		gotVer int
	)
	srv := newTestServer(t, ServerConfig{
		Versions: []int{1, 2, 3},
		OnHello: func(id string, req HelloRequest, agreed int) {
			mu.Lock()
			defer mu.Unlock()
			gotID, gotReq, gotVer = id, req, agreed
		},
	})
	c := clientFor(t, srv, []int{1, 2, 7})
	resp, err := c.Hello(context.Background(), partnerAddr)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ControlVersion != 2 || resp.Software != "bwf/server" {
		t.Fatalf("response = %+v, want version 2 and bwf/server", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotID != "p1" || gotVer != 2 || gotReq.Software != "bwf/client" {
		t.Fatalf("OnHello got id=%q version=%d req=%+v", gotID, gotVer, gotReq)
	}
}

func TestHelloNoCommonVersion(t *testing.T) {
	srv := newTestServer(t, ServerConfig{Versions: []int{2}})

	// Raw response: 409 with the server's list.
	resp, err := http.Post(srv.URL+"/v1/hello", "application/json",
		strings.NewReader(`{"control_versions":[1],"software":"bwf/x"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), `"control_versions":[2]`) ||
		!strings.Contains(string(body), `"no_common_version"`) {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}

	// Client: a VersionError naming both lists from this box's view.
	c := clientFor(t, srv, []int{1})
	_, err = c.Hello(context.Background(), partnerAddr)
	var ve *VersionError
	if !errors.As(err, &ve) {
		t.Fatalf("error = %v, want *VersionError", err)
	}
	want := "no common control API version: this server supports [1], the friend's server supports [2]; update the older server"
	if err.Error() != want {
		t.Fatalf("error = %q\nwant    %q", err, want)
	}
}

func TestHelloErrors(t *testing.T) {
	srv := newTestServer(t, ServerConfig{})
	cases := []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"malformed JSON", "POST", "/v1/hello", `{"control_versions":`, 400, "bad_request"},
		{"empty versions", "POST", "/v1/hello", `{"control_versions":[],"software":"bwf/x"}`, 400, "bad_request"},
		{"17 versions", "POST", "/v1/hello", `{"control_versions":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17],"software":"bwf/x"}`, 400, "bad_request"},
		{"version 0", "POST", "/v1/hello", `{"control_versions":[0],"software":"bwf/x"}`, 400, "bad_request"},
		{"no software", "POST", "/v1/hello", `{"control_versions":[1]}`, 400, "bad_request"},
		{"control char in software", "POST", "/v1/hello", `{"control_versions":[1],"software":"bwf\u001b[31m"}`, 400, "bad_request"},
		{"too large", "POST", "/v1/hello", `{"control_versions":[1],"software":"bwf/x","pad":"` + strings.Repeat("x", 5000) + `"}`, 413, "too_large"},
		{"GET hello", "GET", "/v1/hello", "", 405, "method_not_allowed"},
		{"status without a report", "GET", "/v1/status", "", 503, "unavailable"},
		{"POST status", "POST", "/v1/status", "", 405, "method_not_allowed"},
		{"unpair", "POST", "/v1/unpair", "", 501, "not_implemented"},
		{"unknown path", "GET", "/v2/hello", "", 404, "unknown_api"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.status || !strings.Contains(string(body), `"error":"`+tc.code+`"`) {
				t.Fatalf("got %d %s, want %d %s", resp.StatusCode, body, tc.status, tc.code)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q", ct)
			}
		})
	}
}

func TestHelloUnknownPeer(t *testing.T) {
	srv := newTestServer(t, ServerConfig{
		Identify: func(netip.Addr) (string, bool) { return "", false },
	})
	for _, path := range []string{"/v1/hello", "/v1/status", "/nope"} {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "unknown_peer") {
			t.Fatalf("%s: got %d %s", path, resp.StatusCode, body)
		}
	}
	_, err := clientFor(t, srv, nil).Hello(context.Background(), partnerAddr)
	if err == nil || !strings.Contains(err.Error(), "HTTP 403 (unknown_peer)") {
		t.Fatalf("client error = %v", err)
	}
}

// TestClientRejectsBadResponses checks that a partner cannot make us accept
// a version we never offered or store a hostile software string.
func TestClientRejectsBadResponses(t *testing.T) {
	for _, body := range []string{
		`{"control_version":9,"control_versions":[9],"software":"bwf/x"}`,
		`{"control_version":1,"control_versions":[1],"software":"bad\u0007"}`,
		`not json`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		}))
		_, err := clientFor(t, srv, []int{1}).Hello(context.Background(), partnerAddr)
		srv.Close()
		if err == nil {
			t.Fatalf("body %s: no error", body)
		}
	}
}

// TestClientIgnoresProxy sets HTTPS_PROXY and HTTP_PROXY to a dead address;
// the hello must still go through the configured dialer.
func TestClientIgnoresProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	srv := newTestServer(t, ServerConfig{})
	if _, err := clientFor(t, srv, nil).Hello(context.Background(), partnerAddr); err != nil {
		t.Fatal(err)
	}
}

// TestHelloOverTunnel runs hello across a real WireGuard tunnel pair on
// loopback: Identify sees the partner's tunnel address.
func TestHelloOverTunnel(t *testing.T) {
	a, b, pubA, _ := tunnelPair(t)

	var (
		mu       sync.Mutex
		seen     netip.Addr
		helloIDs []string
	)
	srv := &http.Server{
		Handler: NewServer(ServerConfig{
			Software: "bwf/b",
			Identify: func(remote netip.Addr) (string, bool) {
				mu.Lock()
				defer mu.Unlock()
				seen = remote
				return "pairing-a", remote == tunnel.DeriveAddress(pubA)
			},
			OnHello: func(id string, _ HelloRequest, _ int) {
				mu.Lock()
				defer mu.Unlock()
				helloIDs = append(helloIDs, id)
			},
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ln, err := b.Net().ListenTCPAddrPort(netip.AddrPortFrom(b.Address(), Port))
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	c := NewClient(ClientConfig{
		Software: "bwf/a",
		Dial: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			conn, err := a.Net().DialContextTCPAddrPort(ctx, ap)
			if err != nil {
				return nil, err
			}
			return conn, nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, err := c.Hello(ctx, b.Address())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Software != "bwf/b" || resp.ControlVersion != 1 {
		t.Fatalf("response = %+v", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen != a.Address() {
		t.Fatalf("Identify saw %v, want A's tunnel address %v", seen, a.Address())
	}
	if len(helloIDs) != 1 || helloIDs[0] != "pairing-a" {
		t.Fatalf("OnHello calls = %v", helloIDs)
	}
}

// tunnelPair starts two tunnels on 127.0.0.1 that know each other (the
// same pattern as internal/tunnel's connectPair: B stays silent so that
// the handshakes do not cross).
func tunnelPair(t *testing.T) (a, b *tunnel.Tunnel, pubA, pubB tunnel.PublicKey) {
	t.Helper()
	newTun := func() (*tunnel.Tunnel, tunnel.PublicKey) {
		priv, err := tunnel.GeneratePrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		tun, err := tunnel.New(tunnel.Config{PrivateKey: priv})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tun.Close() })
		return tun, priv.PublicKey()
	}
	a, pubA = newTun()
	b, pubB = newTun()
	psk, err := tunnel.GeneratePresharedKey()
	if err != nil {
		t.Fatal(err)
	}
	lo := netip.MustParseAddr("127.0.0.1")
	if err := b.AddPeer(tunnel.PeerConfig{PublicKey: pubA, PresharedKey: psk,
		Endpoint: netip.AddrPortFrom(lo, a.LocalPort()), PersistentKeepalive: -1}); err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(tunnel.PeerConfig{PublicKey: pubB, PresharedKey: psk,
		Endpoint: netip.AddrPortFrom(lo, b.LocalPort())}); err != nil {
		t.Fatal(err)
	}
	return a, b, pubA, pubB
}
