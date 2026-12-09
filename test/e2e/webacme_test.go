package e2e

// End-to-end tests of Let's Encrypt for the web UI (contracts §21.12,
// §21.14 "ACME against the fake directory"): a box (daemon.New, as the
// other e2e boxes) or the real bwfd binary gets its web UI certificate
// from webtest.ACMECA, a fake ACME directory that validates the
// challenges against the box's web listener as a CA does. Nothing leaves
// the host. What cannot be tested without a public name (the real Let's
// Encrypt, public DNS, port forwards) is listed in DECISIONS.md.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/testnet"
	"github.com/backupwithfriends/bwf/internal/web"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// acmeE2EName is the box's "public" name in these tests. The fake CA
// never resolves it: it dials the web listener it is told about.
const acmeE2EName = "kitchen.bwf-e2e.example.org"

// startACMEBox starts a box serving the web UI on a free loopback port,
// with its ACME client pointed at ca (the test hooks behind bwfd's
// BWF_TEST_ACME_DIRECTORY and BWF_TEST_ACME_ROOTS), and tells ca where the
// listener is. Let's Encrypt itself stays off until the test turns it on,
// so that the first attempt already has a target.
func (w *world) startACMEBox(name string, ca *webtest.ACMECA) *box {
	w.t.Helper()
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		c.Timing = &tm
		c.WebUI = true
		c.WebAddr = "127.0.0.1:0"
		c.ACMEDirectoryURL = ca.Directory()
		c.ACMERoots = ca.DirectoryRoots()
	})
	ca.SetTarget(b.webAddr())
	return b
}

// webAddr is the web UI's listen address (host:port).
func (b *box) webAddr() string {
	b.w.t.Helper()
	base, _ := b.webInfo()
	return strings.TrimPrefix(base, "https://")
}

// acmeView is GET /v1/web's acme object (nil while off).
func (b *box) acmeView() map[string]any {
	b.w.t.Helper()
	code, m := b.call(http.MethodGet, "/v1/web", nil)
	if code != 200 {
		b.w.t.Fatalf("%s: GET /v1/web = %d %v", b.name, code, m)
	}
	a, _ := m["acme"].(map[string]any)
	return a
}

// waitACMEState waits until the acme state is want and returns the view.
func waitACMEState(t *testing.T, view func() map[string]any, want string, d time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		a := view()
		if a != nil && a["state"] == want {
			return a
		}
		if time.Now().After(deadline) {
			t.Fatalf("Let's Encrypt state is not %q after %v: %v", want, d, a)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// hasWarning reports whether the box shows the box warning code.
func hasWarning(s localapi.Status, code string) bool {
	for _, w := range s.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

// leafFor dials addr with SNI serverName (none for "") and returns the
// certificate the UI presents, without checking it.
func leafFor(t *testing.T, addr, serverName string) *x509.Certificate {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr,
		&tls.Config{ServerName: serverName, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("dial %s (SNI %q): %v", addr, serverName, err)
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0]
}

// verifiedGet fetches path from the UI at addr as a browser that trusts
// only roots and asks for name: the TLS chain and the name are verified
// as a browser does (no pinning, no InsecureSkipVerify). It returns the
// status, the certificate and the error.
func verifiedGet(addr, name string, roots *x509.CertPool, path string) (int, *x509.Certificate, error) {
	var leaf *x509.Certificate
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: name, MinVersion: tls.VersionTLS12,
			VerifyConnection: func(cs tls.ConnectionState) error {
				leaf = cs.PeerCertificates[0]
				return nil
			}},
	}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	_, port, _ := net.SplitHostPort(addr)
	resp, err := hc.Get("https://" + net.JoinHostPort(name, port) + path)
	if err != nil {
		return 0, leaf, err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, leaf, nil
}

// sameFP compares two "AA:BB:..." fingerprints.
func sameFP(a, b string) bool { return a != "" && strings.EqualFold(a, b) }

// checkACMEServed checks that the UI at addr serves the Let's Encrypt
// certificate a (from GET /v1/web) for the name, verified against the
// fake's issuing CA, and answers pages under that name (the name is in
// the Host allow-list); and that it still serves the self-signed
// certificate selfFP to clients that ask for no name or another one.
func checkACMEServed(t *testing.T, ca *webtest.ACMECA, addr string, a map[string]any, selfFP string) {
	t.Helper()
	code, leaf, err := verifiedGet(addr, acmeE2EName, ca.IssuerRoots(), "/login")
	if err != nil {
		t.Fatalf("a browser trusting the CA cannot open https://%s/login: %v", acmeE2EName, err)
	}
	// 200, or 303 to /setup before the admin password is set; never 421
	// (a name outside the Host allow-list).
	if code != 200 && code != http.StatusSeeOther {
		t.Errorf("GET /login under the Let's Encrypt name = %d, want 200 or 303", code)
	}
	if fp := web.Fingerprint(leaf.Raw); !sameFP(fp, fmt.Sprint(a["cert_sha256"])) {
		t.Errorf("served %s, /v1/web says %v", fp, a["cert_sha256"])
	}
	if sameFP(web.Fingerprint(leaf.Raw), selfFP) {
		t.Error("the Let's Encrypt name got the self-signed certificate")
	}
	if iss := fmt.Sprint(a["cert_issuer"]); !strings.Contains(iss, "Fake ACME") {
		t.Errorf("cert_issuer = %q", iss)
	}
	// Mixed case and a trailing dot are the same name (§21.12.2).
	if leaf2 := leafFor(t, addr, strings.ToUpper(acmeE2EName)+"."); !leaf2.Equal(leaf) {
		t.Error("the upper-case name with a trailing dot got another certificate")
	}
	for _, sni := range []string{"", "other.bwf-e2e.example.org"} {
		if fp := web.Fingerprint(leafFor(t, addr, sni).Raw); !sameFP(fp, selfFP) {
			t.Errorf("SNI %q got %s, want the self-signed %s", sni, fp, selfFP)
		}
	}
	// A browser that trusts the fake CA refuses the self-signed one for
	// another name: the CA chain above was really verified.
	if _, _, err := verifiedGet(addr, "other.bwf-e2e.example.org", ca.IssuerRoots(), "/login"); err == nil {
		t.Error("the self-signed certificate verified against the fake CA")
	}
}

// checkNoKeys: no private key material in the daemon log, and the ACME
// cache is the owner's only (0700 directory, 0600 files).
func checkNoKeys(t *testing.T, logs, dataDir string) {
	t.Helper()
	if strings.Contains(logs, "PRIVATE KEY") || strings.Contains(logs, "BEGIN EC") {
		t.Error("a private key appears in the daemon log")
	}
	dir := filepath.Join(dataDir, "web", "acme")
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("the ACME cache: %v", err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("%s is %v, want 0700", dir, fi.Mode().Perm())
	}
	n := 0
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			// The per-CA cache directories (<data>/web/acme/<hash>) too.
			if i, _ := e.Info(); i != nil && i.Mode().Perm() != 0o700 {
				t.Errorf("%s is %v, want 0700", p, i.Mode().Perm())
			}
		}
		if err == nil && !e.IsDir() {
			n++
			if i, _ := e.Info(); i != nil && i.Mode().Perm() != 0o600 {
				t.Errorf("%s is %v, want 0600", p, i.Mode().Perm())
			}
		}
		return nil
	})
	if n < 2 {
		t.Errorf("%d files in the ACME cache, want the account key and the certificate", n)
	}
}

// TestWebACMEIssueTLSALPN: the owner turns Let's Encrypt on from the
// Settings page (TLS-ALPN-01, the default); the box gets a certificate
// from the fake CA without a restart, serves it for the name to a browser
// that verifies the chain, keeps the self-signed certificate for every
// other name, shows state ok and no web_certificate warning; a restart
// reuses the cached certificate (no new order); "Turn off" goes back to
// the self-signed certificate at once.
func TestWebACMEIssueTLSALPN(t *testing.T) {
	t.Parallel()
	ca := webtest.NewACMECA(t, webtest.ChallengeTLSALPN) // before the box: stops after it
	w := newWorld(t)
	b := w.startACMEBox("Kitchen", ca)
	_, selfFP := b.webInfo()
	if b.acmeView() != nil {
		t.Fatal("Let's Encrypt is on by default")
	}

	br, _ := w.uiSetup(b)
	p := br.get("/settings")
	if p.Status != 200 {
		t.Fatalf("GET /settings = %d", p.Status)
	}
	// Without the terms, nothing changes.
	p = p.submit("acme-form", url.Values{"acme_domain": {acmeE2EName}, "acme_email": {"owner@example.org"},
		"acme_challenge": {webtest.ChallengeTLSALPN}, "action": {"save"}})
	if p.Status != 400 || b.acmeView() != nil {
		t.Fatalf("save without the terms: %d %v", p.Status, b.acmeView())
	}
	p = br.get("/settings")
	p = p.submit("acme-form", url.Values{"acme_domain": {acmeE2EName}, "acme_email": {"owner@example.org"},
		"acme_challenge": {webtest.ChallengeTLSALPN}, "accept_terms": {"1"}, "action": {"save"}})
	if p.Status != 200 || !strings.HasSuffix(strings.Split(p.URL, "#")[0], "/settings") {
		t.Fatalf("save: %d %s %s", p.Status, p.URL, p.notice())
	}

	a := waitACMEState(t, b.acmeView, localapi.ACMEStateOK, 30*time.Second)
	if a["domain"] != acmeE2EName || a["challenge"] != webtest.ChallengeTLSALPN || a["directory"] != ca.Directory() {
		t.Errorf("acme view %v", a)
	}
	addr := b.webAddr()
	checkACMEServed(t, ca, addr, a, selfFP)
	if v := ca.Validations(); len(v) == 0 || !strings.HasPrefix(v[len(v)-1], webtest.ChallengeTLSALPN+" "+acmeE2EName+" ok") {
		t.Errorf("validations %v", v)
	}
	if hasWarning(b.status(), localapi.WarnWebCertificate) {
		t.Error("web_certificate warning with a current certificate")
	}
	// The browser still opens the UI by its IP address with the pinned
	// self-signed certificate.
	if p := br.get("/settings"); p.Status != 200 || !strings.Contains(p.Body, acmeE2EName) {
		t.Errorf("settings page after issuance: %d", p.Status)
	}
	orders, issued := ca.Counts()
	if issued != 1 {
		t.Errorf("%d certificates issued, want 1", issued)
	}

	// A restart (on a new port) serves the cached certificate: no new
	// order reaches the CA.
	b.restart2()
	_, selfFP2 := b.webInfo()
	if !sameFP(selfFP2, selfFP) {
		t.Errorf("the self-signed certificate changed across the restart")
	}
	a2 := waitACMEState(t, b.acmeView, localapi.ACMEStateOK, 30*time.Second)
	if a2["cert_sha256"] != a["cert_sha256"] {
		t.Errorf("after the restart %v, before %v", a2["cert_sha256"], a["cert_sha256"])
	}
	addr = b.webAddr()
	checkACMEServed(t, ca, addr, a2, selfFP)
	if o2, i2 := ca.Counts(); o2 != orders || i2 != issued {
		t.Errorf("the restart asked the CA again: orders %d -> %d, issued %d -> %d", orders, o2, issued, i2)
	}

	// Turn off from the Settings page: the self-signed certificate for
	// the name at once.
	br = newWBrowser(t, "https://"+addr, selfFP)
	p = br.get("/login")
	p = p.submit("login-form", url.Values{"password": {webTestPassword}})
	if p.Status != 200 {
		t.Fatalf("login after the restart: %d %s", p.Status, p.notice())
	}
	p = br.get("/settings")
	p = p.submit("acme-form", url.Values{"action": {"off"}})
	if p.Status != 200 {
		t.Fatalf("turn off: %d %s", p.Status, p.notice())
	}
	if fp := web.Fingerprint(leafFor(t, addr, acmeE2EName).Raw); !sameFP(fp, selfFP) {
		t.Errorf("after off the name gets %s, want the self-signed %s", fp, selfFP)
	}
	if hasWarning(b.status(), localapi.WarnWebCertificate) {
		t.Error("web_certificate warning after off")
	}
	checkNoKeys(t, w.logs.String(), b.dataDir)
}

// TestWebACMEHTTP01Fallback: over the local API with HTTP-01 (answered on
// the UI port's plain-HTTP path). A CA that refuses leaves the box on its
// self-signed certificate with state failed and the web_certificate box
// warning, the UI keeps answering; once the CA works, a changed setting
// (before any certificate) is tried at once and the certificate arrives;
// the warning clears.
func TestWebACMEHTTP01Fallback(t *testing.T) {
	t.Parallel()
	ca := webtest.NewACMECA(t, webtest.ChallengeHTTP)
	ca.SetMode(webtest.ACMEModeRefuse)
	w := newWorld(t)
	b := w.startACMEBox("Kitchen", ca)
	base, selfFP := b.webInfo()
	addr := strings.TrimPrefix(base, "https://")

	b.putSettings(map[string]any{"web": map[string]any{"acme": map[string]any{
		"domain": acmeE2EName, "challenge": webtest.ChallengeHTTP, "accept_terms": true}}})
	a := waitACMEState(t, b.acmeView, localapi.ACMEStateFailed, 30*time.Second)
	if e := fmt.Sprint(a["error"]); !strings.Contains(e, "refuses") {
		t.Errorf("error %q does not carry the CA's reason", e)
	}
	if a["next_attempt_at"] == nil {
		t.Errorf("no next attempt: %v", a)
	}
	if !hasWarning(b.status(), localapi.WarnWebCertificate) {
		t.Errorf("no web_certificate warning: %+v", b.status().Warnings)
	}
	for _, sni := range []string{acmeE2EName, ""} {
		if fp := web.Fingerprint(leafFor(t, addr, sni).Raw); !sameFP(fp, selfFP) {
			t.Errorf("SNI %q got %s during the failure, want the self-signed %s", sni, fp, selfFP)
		}
	}
	if p := newWBrowser(t, base, selfFP).get("/login"); p.Status != 200 {
		t.Errorf("the UI does not answer during the failure: %d", p.Status)
	}

	// The CA works again; a changed e-mail is a new setting, tried at
	// once (the retry would be 30 min away).
	ca.SetMode(webtest.ACMEModeOK)
	b.putSettings(map[string]any{"web": map[string]any{"acme": map[string]any{"email": "owner@example.org"}}})
	a = waitACMEState(t, b.acmeView, localapi.ACMEStateOK, 30*time.Second)
	if a["challenge"] != webtest.ChallengeHTTP || a["email"] != "owner@example.org" {
		t.Errorf("acme view %v", a)
	}
	checkACMEServed(t, ca, addr, a, selfFP)
	v := ca.Validations()
	if len(v) == 0 || v[len(v)-1] != webtest.ChallengeHTTP+" "+acmeE2EName+" ok" {
		t.Errorf("validations %v", v)
	}
	if hasWarning(b.status(), localapi.WarnWebCertificate) {
		t.Error("the web_certificate warning stays after issuance")
	}
	// Any other plain-HTTP request on the UI port still gets the usual
	// redirect to HTTPS, not a challenge answer.
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /.well-known/acme-challenge/nothing HTTP/1.1\r\nHost: other.bwf-e2e.example.org\r\nConnection: close\r\n\r\n")
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	raw, _ := io.ReadAll(conn)
	conn.Close()
	if bytes.Contains(raw, []byte("200 OK")) {
		t.Errorf("a challenge path for another host answered 200: %q", raw)
	}
	checkNoKeys(t, w.logs.String(), b.dataDir)
}

// syncWriter is an io.Writer safe for the exec package's copy goroutine
// and the test's reads.
type syncWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// acmeBwfd is a real bwfd process started with --web-acme NAME and the
// fake CA's test hooks (acmeBwfdStart).
type acmeBwfd struct {
	api     *localapi.Client
	addr    string // the web UI
	data    string
	logs    *syncWriter
	started time.Time
	stop    func()
}

// acmeBwfdStart builds bwfd and starts it with --web-acme NAME,
// BWF_TEST_ACME_DIRECTORY and BWF_TEST_ACME_ROOTS pointing at ca.
func acmeBwfdStart(t *testing.T, ca *webtest.ACMECA) *acmeBwfd {
	t.Helper()
	w := newWorld(t)

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "bwfd")
	build := exec.Command("go", "build", "-o", bin, "./cmd/bwfd")
	build.Dir = filepath.Join("..", "..")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/bwfd: %v\n%s", err, out)
	}
	// The directory's own HTTPS certificate, as a PEM file.
	roots := filepath.Join(tmp, "roots.pem")
	if err := os.WriteFile(roots, ca.DirectoryCertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	// The UI's address is fixed before bwfd starts, so that the fake knows
	// its target before bwfd's first attempt: a free port on a loopback
	// address of the test's own (testnet.Port). (A port taken from a
	// 127.0.0.1:0 listener and closed again could be taken by a parallel
	// test before bwfd binds it; on the test's own address it cannot. A
	// fixed 8420 fails where a real bwfd on the host holds it.)
	ip := testnet.Addr(t)
	addr := net.JoinHostPort(ip, testnet.Port(t, ip))
	ca.SetTarget(addr)

	sockDir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "s.sock")
	data := filepath.Join(tmp, "data")
	cmd := exec.Command(bin, "--data", data, "--socket", socket, "--udp-port", "0",
		"--rendezvous", w.rvAddr, "--web", addr, "--web-acme", strings.ToUpper(acmeE2EName))
	cmd.Env = append(os.Environ(), "BWF_TEST_ACME_DIRECTORY="+ca.Directory(), "BWF_TEST_ACME_ROOTS="+roots,
		"BWF_DATA=", "BWF_SOCKET=", "BWF_WEB=", "BWF_WEB_ACME=", "BWF_WEB_ACME_EMAIL=", "BWF_WEB_ACME_CHALLENGE=")
	logs := &syncWriter{}
	cmd.Stdout, cmd.Stderr = logs, logs
	started := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("bwfd exited with %v\n%s", err, logs.String())
			}
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
			<-done
			t.Errorf("bwfd did not stop on SIGTERM")
		}
	}
	t.Cleanup(stop)

	return &acmeBwfd{api: localapi.NewClient(socket), addr: addr, data: data, logs: logs, started: started, stop: stop}
}

// TestWebACMEThroughBwfd: the real bwfd binary with --web-acme NAME (which
// accepts the terms for this run) and the test hooks BWF_TEST_ACME_DIRECTORY
// and BWF_TEST_ACME_ROOTS (a PEM file) gets a certificate from the fake CA
// over TLS-ALPN-01 at start, warns that a test CA is in use, serves the
// certificate for the name, and never writes the flag into state.json.
func TestWebACMEThroughBwfd(t *testing.T) {
	t.Parallel()
	ca := webtest.NewACMECA(t, webtest.ChallengeTLSALPN)
	bd := acmeBwfdStart(t, ca)
	api, addr, data, logs, stop := bd.api, bd.addr, bd.data, bd.logs, bd.stop
	view := func() map[string]any {
		ws, err := api.Web(context.Background())
		if err != nil || ws.ACME == nil {
			return nil
		}
		return map[string]any{"state": ws.ACME.State, "cert_sha256": ws.ACME.CertSHA256,
			"cert_issuer": ws.ACME.CertIssuer, "domain": ws.ACME.Domain, "directory": ws.ACME.Directory,
			"error": ws.ACME.Error}
	}
	a := waitACMEState(t, view, localapi.ACMEStateOK, 60*time.Second)
	if a["domain"] != acmeE2EName || a["directory"] != ca.Directory() {
		t.Errorf("acme view %v", a)
	}
	ws, err := api.Web(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkACMEServed(t, ca, addr, a, ws.CertSHA256)
	set, err := api.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if set.Web == nil || set.Web.ACME == nil || len(set.Web.ACME.Overridden) == 0 || set.Web.ACME.Overridden[0] != "domain" {
		t.Errorf("settings do not show the flag as in force: %+v", set.Web)
	}
	stop()
	raw, err := os.ReadFile(filepath.Join(data, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(acmeE2EName)) {
		t.Error("the --web-acme flag reached state.json")
	}
	out := logs.String()
	if !strings.Contains(out, "BWF_TEST_ACME_DIRECTORY or BWF_TEST_ACME_ROOTS is set") {
		t.Errorf("no test-CA warning in bwfd's log:\n%s", out)
	}
	checkNoKeys(t, out, data)
}

// TestWebACMEBwfdStartsWithFailingCA: bwfd started with --web-acme while
// the CA refuses every order does not wait for it: the local API answers
// within seconds of the start, the UI serves the self-signed certificate,
// and the status shows the failure and the web_certificate warning
// (contracts §21.12.5 "never block startup"; review finding: only the web
// package tested it).
func TestWebACMEBwfdStartsWithFailingCA(t *testing.T) {
	t.Parallel()
	ca := webtest.NewACMECA(t, webtest.ChallengeTLSALPN)
	ca.SetMode(webtest.ACMEModeRefuse)
	bd := acmeBwfdStart(t, ca)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := bd.api.Status(ctx)
		cancel()
		if err == nil {
			break
		}
		// bwfd normally answers within a second; 20 s leaves room for a
		// loaded machine and still fails a start that waits for the CA.
		if time.Since(bd.started) > 20*time.Second {
			t.Fatalf("the local API did not answer within 20 s of the start: %v\n%s", err, bd.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	ws, err := bd.api.Web(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	leaf := leafFor(t, bd.addr, acmeE2EName)
	if fp := web.Fingerprint(leaf.Raw); !sameFP(fp, ws.CertSHA256) {
		t.Errorf("the UI serves %s for the name, want the self-signed %s", fp, ws.CertSHA256)
	}
	view := func() map[string]any {
		ws, err := bd.api.Web(context.Background())
		if err != nil || ws.ACME == nil {
			return nil
		}
		return map[string]any{"state": ws.ACME.State, "error": ws.ACME.Error}
	}
	a := waitACMEState(t, view, localapi.ACMEStateFailed, 60*time.Second)
	if fmt.Sprint(a["error"]) == "" {
		t.Errorf("failed without a reason: %v", a)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, err := bd.api.Status(context.Background())
		if err == nil && hasWarning(st, "web_certificate") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no web_certificate warning: %+v %v", st.Warnings, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	bd.stop()
	if out := bd.logs.String(); strings.Contains(out, "PRIVATE KEY") || strings.Contains(out, "BEGIN EC") {
		t.Error("a private key appears in the daemon log")
	}
}
