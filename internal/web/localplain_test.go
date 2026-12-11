package web

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// plainClient is an HTTP client that does not follow redirects and makes
// one connection per request.
func plainClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func rawGet(t *testing.T, rawURL, host string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := plainClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// TestLocalPlainHTTP: a box with LocalPlainHTTP serves its pages over plain
// HTTP to a loopback connection (DECISIONS.md "Plain HTTP on loopback for
// servers"): the plain cookie without Secure, sign-in and pages work, a
// Host other than localhost or a loopback literal is redirected to https
// (or refused), a session of one mode is not accepted in the other, and a
// sign-in link names http.
func TestLocalPlainHTTP(t *testing.T) {
	e := newEnv(t, envOpts{configure: func(c *Config) { c.LocalPlainHTTP = true }})
	if e.srv.PlainHTTP() || !strings.HasPrefix(e.base, "https://") {
		t.Fatalf("the box is not an HTTPS server: %s", e.base)
	}
	hostport := strings.TrimPrefix(e.base, "https://")
	plainBase := "http://" + hostport
	_, port, _ := net.SplitHostPort(hostport)

	// The page and its cookie.
	resp := rawGet(t, plainBase+"/login", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/login over loopback plain HTTP: %d", resp.StatusCode)
	}
	cs := resp.Cookies()
	if len(cs) != 1 || cs[0].Name != plainCookieName || cs[0].Secure {
		t.Fatalf("cookies over plain HTTP: %+v", cs)
	}
	if resp := rawGet(t, plainBase+"/login", "localhost:"+port); resp.StatusCode != http.StatusOK {
		t.Errorf("Host localhost: %d", resp.StatusCode)
	}

	// A name, even an allowed one, goes to https as before; another is
	// refused.
	if resp := rawGet(t, plainBase+"/", "testbox:"+port); resp.StatusCode != http.StatusFound ||
		resp.Header.Get("Location") != "https://testbox:"+port+"/" {
		t.Errorf("Host testbox: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := rawGet(t, plainBase+"/", "evil.example:"+port); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("Host evil.example: %d", resp.StatusCode)
	}

	// Signing in over plain HTTP.
	plain := webtest.NewBrowser(t, plainBase, "")
	e.login(plain)
	if p := plain.Get("/"); p.Status != http.StatusOK || strings.Contains(p.URL, "/login") {
		t.Fatalf("signed in over plain HTTP: %d %s", p.Status, p.URL)
	}
	pu, _ := url.Parse(plainBase)
	var plainSess string
	for _, c := range plain.HTTPClient().Jar.Cookies(pu) {
		if c.Name == plainCookieName {
			plainSess = c.Value
		}
	}
	if plainSess == "" {
		t.Fatal("no plain session cookie")
	}

	// The plain session's value is no HTTPS session.
	tlsB := e.browser()
	tu, _ := url.Parse(e.base)
	tlsB.HTTPClient().Jar.SetCookies(tu, []*http.Cookie{{Name: cookieName, Value: plainSess, Path: "/", Secure: true}})
	if p := tlsB.Get("/"); !strings.Contains(p.URL, "/login") {
		t.Errorf("a plain session signed in over HTTPS: %s", p.URL)
	}

	// Nor is an HTTPS session a plain one.
	tlsB2 := e.browser()
	e.login(tlsB2)
	var tlsSess string
	for _, c := range tlsB2.HTTPClient().Jar.Cookies(tu) {
		if c.Name == cookieName {
			tlsSess = c.Value
		}
	}
	if tlsSess == "" {
		t.Fatal("no HTTPS session cookie")
	}
	plain2 := webtest.NewBrowser(t, plainBase, "")
	plain2.HTTPClient().Jar.SetCookies(pu, []*http.Cookie{{Name: plainCookieName, Value: tlsSess, Path: "/"}})
	if p := plain2.Get("/"); !strings.Contains(p.URL, "/login") {
		t.Errorf("an HTTPS session signed in over plain HTTP: %s", p.URL)
	}

	// A link names http and the loopback address.
	if link := mint(t, e); !strings.HasPrefix(link, plainBase+"/signin?token=") {
		t.Errorf("link %q, want it on %s", link, plainBase)
	}
	// What the UI reports stays https.
	if in := e.srv.Info(); in.Scheme != "https" {
		t.Errorf("Info().Scheme %q", in.Scheme)
	}
}

// TestLocalPlainHTTPOff: without LocalPlainHTTP a box answers plain HTTP
// on loopback with the redirect to https, as before, and its links name
// https.
func TestLocalPlainHTTPOff(t *testing.T) {
	e := newEnv(t, envOpts{})
	hostport := strings.TrimPrefix(e.base, "https://")
	resp := rawGet(t, "http://"+hostport+"/login", "")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://"+hostport+"/" {
		t.Errorf("plain HTTP without LocalPlainHTTP: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if link := mint(t, e); !strings.HasPrefix(link, "https://"+hostport+"/signin?token=") {
		t.Errorf("link %q", link)
	}
}

// addrConn is a net.Conn with chosen addresses.
type addrConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// TestLoopbackConn: only a TCP connection whose both ends are loopback
// (IPv4-mapped unmapped) counts; anything else is the network.
func TestLoopbackConn(t *testing.T) {
	tcp := func(s string) net.Addr {
		a, err := net.ResolveTCPAddr("tcp", s)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	p1, p2 := net.Pipe()
	defer p1.Close()
	defer p2.Close()
	for _, tc := range []struct {
		name          string
		local, remote net.Addr
		want          bool
	}{
		{"IPv4 loopback", tcp("127.0.0.1:8420"), tcp("127.0.0.1:40000"), true},
		{"other 127/8", tcp("127.0.0.1:8420"), tcp("127.0.0.2:40000"), true},
		{"IPv6 loopback", tcp("[::1]:8420"), tcp("[::1]:40000"), true},
		{"IPv4-mapped", tcp("[::ffff:127.0.0.1]:8420"), tcp("[::ffff:127.0.0.1]:40000"), true},
		{"LAN peer", tcp("127.0.0.1:8420"), tcp("192.168.1.5:40000"), false},
		{"LAN local address", tcp("192.168.1.2:8420"), tcp("127.0.0.1:40000"), false},
		{"mapped LAN peer", tcp("[::ffff:127.0.0.1]:8420"), tcp("[::ffff:192.168.1.5]:40000"), false},
		{"not TCP", p1.LocalAddr(), p1.RemoteAddr(), false},
		{"nil", nil, nil, false},
	} {
		if got := loopbackConn(addrConn{Conn: p1, local: tc.local, remote: tc.remote}); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// TestReqPlainMarked: on an HTTPS server a request is plain only when its
// connection was accepted by the local plain-HTTP server (marked), never
// because it lacks TLS.
func TestReqPlainMarked(t *testing.T) {
	e := newEnv(t, envOpts{configure: func(c *Config) { c.LocalPlainHTTP = true }})
	r, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	if e.srv.reqPlain(r) {
		t.Error("an unmarked request without TLS is plain")
	}
	r.TLS = &tls.ConnectionState{}
	if e.srv.reqPlain(r) || e.srv.reqScheme(r) != "https" {
		t.Error("a TLS request is plain")
	}
}
