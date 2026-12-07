package web

import (
	"crypto/tls"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A device's pages over plain HTTP on loopback (contracts §25.1).

func plainEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, envOpts{configure: func(c *Config) {
		c.Role = RoleDevice
		c.PlainHTTP = true
	}})
}

// TestPlainNew: plain HTTP only for a device on a loopback address; no
// certificate is made.
func TestPlainNew(t *testing.T) {
	e := plainEnv(t)
	if !e.srv.PlainHTTP() || e.srv.Certificate() != nil || e.srv.TLSConfig() != nil {
		t.Fatal("a plain server has a certificate")
	}
	if _, err := os.Stat(e.certDir); err == nil {
		if es, _ := os.ReadDir(e.certDir); len(es) > 0 {
			t.Fatalf("a plain server wrote %d files under its certificate directory", len(es))
		}
	}
	in := e.srv.Info()
	for deadline := time.Now().Add(5 * time.Second); len(in.URLs) == 0 && time.Now().Before(deadline); in = e.srv.Info() {
		time.Sleep(20 * time.Millisecond)
	}
	if in.Scheme != "http" || in.CertSHA256 != "" || len(in.URLs) != 1 || !strings.HasPrefix(in.URLs[0], "http://127.0.0.1:") {
		t.Fatalf("Info = %+v", in)
	}
	if hosts := in.AllowedHosts; len(hosts) != 1 || hosts[0] != "localhost" {
		t.Fatalf("allowed hosts %v", hosts)
	}
	for _, c := range []Config{
		{Role: RoleBox, PlainHTTP: true, Listen: "127.0.0.1:8420"},
		{Role: RoleDevice, PlainHTTP: true, Listen: ":8420"},
		{Role: RoleDevice, PlainHTTP: true, Listen: "192.168.1.5:8420"},
	} {
		c.CertDir, c.Admin = t.TempDir(), &memAdmin{}
		if _, err := New(c); err == nil {
			t.Errorf("New(%s, plain, %q) succeeded", c.Role, c.Listen)
		}
	}
}

// TestPlainCookieHostOrigin: the session cookie is bwf_session, HttpOnly,
// SameSite=Strict, Path=/, without Secure; only localhost and loopback
// IP literals pass the Host check; an unsafe request's Origin must be
// http://<Host> (contracts §25.1.2).
func TestPlainCookieHostOrigin(t *testing.T) {
	e := plainEnv(t)
	b := e.browser()
	resp := e.raw(b, "GET", "/login", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET /login over plain HTTP: %d", resp.StatusCode)
	}
	re := regexp.MustCompile(`^bwf_session=a\.[A-Za-z0-9_-]{32}\.[A-Za-z0-9_-]{43}; Path=/; HttpOnly; SameSite=Strict$`)
	if sc := resp.Header.Get("Set-Cookie"); !re.MatchString(sc) {
		t.Errorf("Set-Cookie %q", sc)
	}
	// A cookie of the HTTPS form is not read.
	if len(b.HTTPClient().Jar.Cookies(mustURL(t, e.base))) != 1 {
		t.Fatal("no cookie in the jar")
	}

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(e.base, "http://"))
	for host, ok := range map[string]bool{
		"localhost:" + port:         true,
		"127.0.0.1:" + port:         true,
		"[::1]:" + port:             true,
		"127.0.0.1":                 true,
		"192.168.1.5:" + port:       false, // fine for a box, not here
		"testbox:" + port:           false, // the host name: a box's, not here
		"rebind.example:" + port:    false,
		"localhost.example:" + port: false,
	} {
		resp := e.raw(b, "GET", "/login", nil, map[string]string{"Host": host})
		if got := resp.StatusCode != 421; got != ok {
			t.Errorf("Host %q: %d", host, resp.StatusCode)
		}
	}

	// The login form: an Origin of https:// is refused, http:// passes.
	csrf := csrfOf(t, b.Get("/login"), "login-form")
	form := url.Values{"csrf": {csrf}, "password": {testPassword}}
	if r := e.raw(b, "POST", "/login", form, map[string]string{"Origin": "https://" + strings.TrimPrefix(e.base, "http://")}); r.StatusCode != 403 {
		t.Errorf("an https Origin on a plain server: %d", r.StatusCode)
	}
	if r := e.raw(b, "POST", "/login", form, map[string]string{"Origin": "http://evil.example"}); r.StatusCode != 403 {
		t.Errorf("a foreign Origin: %d", r.StatusCode)
	}
	r := e.raw(b, "POST", "/login", form, map[string]string{"Origin": e.base})
	if r.StatusCode != 303 && r.StatusCode != 302 {
		t.Fatalf("login with the right Origin: %d %s", r.StatusCode, bodyOf(r))
	}
	sc := r.Header.Get("Set-Cookie")
	if !regexp.MustCompile(`^bwf_session=[A-Za-z0-9_-]{43}; Path=/; HttpOnly; SameSite=Strict$`).MatchString(sc) {
		t.Errorf("signed-in Set-Cookie %q", sc)
	}
}

// TestPlainNoTLS: the plain server does not speak TLS.
func TestPlainNoTLS(t *testing.T) {
	e := plainEnv(t)
	addr := strings.TrimPrefix(e.base, "http://")
	d := &net.Dialer{Timeout: 5 * time.Second}
	c, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err == nil {
		c.Close()
		t.Fatal("a TLS handshake with the plain server succeeded")
	}
}
