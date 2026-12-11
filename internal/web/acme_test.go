package web

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Tests of the web UI's Let's Encrypt part (contracts §21.12.7) against
// the fake ACME directory of acmefake_test.go. Nothing here reaches the
// network: the CA, its validation and the web UI all run on loopback.

const acmeName = "box.example.org"

// acmeEnv is a web server with ACME test hooks and an event log.
type acmeEnv struct {
	*env
	fake   *fakeACME
	evMu   sync.Mutex
	events []string
}

func (a *acmeEnv) eventLog() string {
	a.evMu.Lock()
	defer a.evMu.Unlock()
	return strings.Join(a.events, "\n")
}

// newACMEEnv starts a fake CA and a web server with Let's Encrypt off;
// the caller turns it on with on() once the fake knows the target.
func newACMEEnv(t *testing.T, fake *fakeACME, o envOpts, hooks func(*Config)) *acmeEnv {
	t.Helper()
	a := &acmeEnv{fake: fake}
	o.configure = func(c *Config) {
		c.ACMEHTTPClient = fake.client()
		c.Event = func(msg string) {
			a.evMu.Lock()
			a.events = append(a.events, msg)
			a.evMu.Unlock()
		}
		if hooks != nil {
			hooks(c)
		}
	}
	a.env = newEnv(t, o)
	fake.setTarget(a.srv.cfg.Listener.Addr().String())
	return a
}

func (a *acmeEnv) cfg(challenge string) ACMEConfig {
	return ACMEConfig{Domain: acmeName, Challenge: challenge, DirectoryURL: a.fake.directory(), TermsAccepted: true,
		Email: "owner@example.org"}
}

func (a *acmeEnv) waitState(t *testing.T, want string) *localapi.ACMEStatus {
	t.Helper()
	var st *localapi.ACMEStatus
	waitFor(t, 20*time.Second, "ACME state "+want, func() bool {
		st = a.srv.Info().ACME
		return st != nil && st.State == want
	})
	return st
}

// dial makes a TLS connection to the web UI with the given SNI (and ALPN).
func (a *acmeEnv) dial(sni string, protos ...string) (*tls.Conn, error) {
	return tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", a.srv.cfg.Listener.Addr().String(),
		&tls.Config{ServerName: sni, InsecureSkipVerify: true, NextProtos: protos})
}

// servedCert returns the certificate the UI shows for an SNI.
func (a *acmeEnv) servedCert(t *testing.T, sni string) *x509.Certificate {
	t.Helper()
	c, err := a.dial(sni)
	if err != nil {
		t.Fatalf("dial with SNI %q: %v", sni, err)
	}
	defer c.Close()
	return c.ConnectionState().PeerCertificates[0]
}

func (a *acmeEnv) isACME(c *x509.Certificate) bool {
	_, err := c.Verify(x509.VerifyOptions{Roots: a.fake.roots, DNSName: acmeName})
	return err == nil
}

// TestACMEIssueTLSALPN: turning it on obtains a certificate over
// TLS-ALPN-01 through the web UI's own listener, without a restart; it is
// served for the name only; the name joins the allow-list; the cache is
// private; no key reaches the logs, the events or the status.
func TestACMEIssueTLSALPN(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeTLSALPN)
	a := newACMEEnv(t, fake, envOpts{}, nil)
	if st := a.srv.Info().ACME; st != nil {
		t.Fatalf("ACME status while off = %+v, want nil", st)
	}
	if c := a.servedCert(t, acmeName); a.isACME(c) || !isSelfSigned(c) {
		t.Fatal("a Let's Encrypt certificate before it was turned on")
	}
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	st := a.waitState(t, ACMEStateOK)
	if v := fake.validations(); len(v) != 1 || v[0] != "tls-alpn-01 "+acmeName+" ok" {
		t.Fatalf("validations = %q", v)
	}
	if st.CertSHA256 == "" || st.CertNotAfter.IsZero() || st.CertIssuer != "Fake ACME Fake ACME Root" ||
		st.Challenge != ACMEChallengeTLSALPN || st.Directory != fake.directory() || st.Error != "" {
		t.Fatalf("status = %+v", st)
	}

	// Served for the name in any case; the self-signed one for others.
	for _, sni := range []string{acmeName, "BOX.Example.ORG"} {
		if c := a.servedCert(t, sni); !a.isACME(c) || Fingerprint(c.Raw) != st.CertSHA256 {
			t.Errorf("SNI %q: not the Let's Encrypt certificate", sni)
		}
	}
	for _, sni := range []string{"", "localhost", "other.example.org", "testbox"} {
		if c := a.servedCert(t, sni); a.isACME(c) || !isSelfSigned(c) {
			t.Errorf("SNI %q: got the Let's Encrypt certificate, want the self-signed one", sni)
		}
	}
	// One trailing dot (a TLS client strips it from SNI; the hook must
	// accept it anyway).
	pair, err := a.srv.getCertificate(&tls.ClientHelloInfo{ServerName: "Box.Example.Org."})
	if err != nil || Fingerprint(pair.Certificate[0]) != st.CertSHA256 {
		t.Error("a trailing dot does not get the Let's Encrypt certificate")
	}
	// Browsers verifying against the CA see a complete chain.
	c, err := tls.Dial("tcp", a.srv.cfg.Listener.Addr().String(), &tls.Config{ServerName: acmeName, RootCAs: fake.roots})
	if err != nil {
		t.Fatalf("verified dial: %v", err)
	}
	c.Close()

	// The name is in the allow-list (Host check).
	found := false
	for _, h := range a.srv.Info().AllowedHosts {
		found = found || h == acmeName
	}
	if !found {
		t.Errorf("allowed hosts %v lack %s", a.srv.Info().AllowedHosts, acmeName)
	}
	if _, ok := a.srv.hostAllowed(acmeName+":8420", false); !ok {
		t.Error("the Host check refuses the Let's Encrypt name")
	}
	if w := a.srv.ACMEWarning(); w != "" {
		t.Errorf("warning while ok: %q", w)
	}

	// The cache: 0700, files 0600, holding the account and certificate
	// keys; none of them in the logs, the events or the status.
	dir := ACMECacheDir(a.certDir, a.fake.directory())
	for _, d := range []string{filepath.Dir(dir), dir} {
		fi, err := os.Stat(d)
		if err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700) {
			t.Fatalf("cache dir mode of %s: %v %v", d, fi, err)
		}
	}
	ents, _ := os.ReadDir(dir)
	var secrets []string
	for _, e := range ents {
		fi, _ := e.Info()
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", e.Name(), fi.Mode().Perm())
		}
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		for rest := b; ; {
			var blk *pem.Block
			blk, rest = pem.Decode(rest)
			if blk == nil {
				break
			}
			if strings.Contains(blk.Type, "PRIVATE KEY") {
				enc := pem.EncodeToMemory(blk)
				lines := strings.Split(string(enc), "\n")
				secrets = append(secrets, lines[1]) // a base64 line of the key
			}
		}
	}
	if len(secrets) < 2 {
		t.Fatalf("expected the account key and a certificate key in the cache, found %d keys", len(secrets))
	}
	status, _ := json.Marshal(a.srv.Info())
	for _, sec := range secrets {
		for where, text := range map[string]string{"logs": a.logs.String(), "events": a.eventLog(), "status": string(status)} {
			if strings.Contains(text, sec) {
				t.Errorf("a private key appears in the %s", where)
			}
		}
	}
	if !strings.Contains(a.logs.String(), "Let's Encrypt certificate obtained") ||
		!strings.Contains(a.eventLog(), "was obtained; its fingerprint is "+st.CertSHA256) {
		t.Errorf("no log line or event for the new certificate:\n%s\n%s", a.logs.String(), a.eventLog())
	}

	// The Settings page shows the certificate.
	b := a.browser()
	a.login(b)
	p := b.Get("/settings")
	if txt, _ := p.ByID("acme-state"); !strings.Contains(txt, "certificate for "+acmeName) {
		t.Errorf("Settings acme-state = %q", txt)
	}
	if fp, _ := p.ByID("acme-fingerprint"); fp != st.CertSHA256 {
		t.Errorf("Settings fingerprint %q, want %s", fp, st.CertSHA256)
	}

	// With challenge tls-alpn-01 the plain-HTTP challenge path is not
	// answered: the usual redirect.
	if code, _ := plainGet(t, a.srv.cfg.Listener.Addr().String(), acmeName, "/.well-known/acme-challenge/x"); code != http.StatusFound {
		t.Errorf("plain challenge path with tls-alpn-01: status %d, want 302", code)
	}

	// An expired certificate is never served.
	a.clock.Advance(91 * 24 * time.Hour)
	if c := a.servedCert(t, acmeName); a.isACME(c) {
		t.Error("an expired Let's Encrypt certificate is served")
	}
}

// TestACMEIssueHTTP01: with challenge http-01 the validation is answered
// on the plain-HTTP path of the TLS port; other plain requests are
// answered as before.
func TestACMEIssueHTTP01(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeHTTP)
	a := newACMEEnv(t, fake, envOpts{}, nil)
	a.srv.SetACME(a.cfg(ACMEChallengeHTTP))
	st := a.waitState(t, ACMEStateOK)
	if v := fake.validations(); len(v) != 1 || v[0] != "http-01 "+acmeName+" ok" {
		t.Fatalf("validations = %q", v)
	}
	if c := a.servedCert(t, acmeName); !a.isACME(c) || Fingerprint(c.Raw) != st.CertSHA256 {
		t.Error("not the Let's Encrypt certificate")
	}
	// The challenge path for the name is still autocert's (the setting is
	// http-01): an unknown token is a 404.
	code, _ := plainGet(t, a.srv.cfg.Listener.Addr().String(), acmeName, "/.well-known/acme-challenge/unknown")
	if code != http.StatusNotFound {
		t.Errorf("unknown token: status %d, want 404", code)
	}
	// Another Host: answered as before (421 for a name not allowed).
	code, _ = plainGet(t, a.srv.cfg.Listener.Addr().String(), "evil.example", "/.well-known/acme-challenge/unknown")
	if code != http.StatusMisdirectedRequest {
		t.Errorf("other host: status %d, want 421", code)
	}
	// Any other path for the name: the redirect to https.
	code, _ = plainGet(t, a.srv.cfg.Listener.Addr().String(), acmeName, "/")
	if code != http.StatusFound {
		t.Errorf("plain / for the name: status %d, want 302", code)
	}
}

// plainGet sends one plain-HTTP GET to the TLS port.
func plainGet(t *testing.T, addr, host, path string) (int, string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, host)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestACMEChallengeOffWhenOff: while Let's Encrypt is off, a plain-HTTP
// challenge request is answered as any other (redirect or 421), and an
// "acme-tls/1" hello fails.
func TestACMEChallengeOffWhenOff(t *testing.T) {
	fake := newFakeACME(t)
	a := newACMEEnv(t, fake, envOpts{}, nil)
	code, _ := plainGet(t, a.srv.cfg.Listener.Addr().String(), "testbox", "/.well-known/acme-challenge/x")
	if code != http.StatusFound {
		t.Errorf("status %d, want the usual 302", code)
	}
	if c, err := a.dial(acmeName, "acme-tls/1"); err == nil {
		c.Close()
		t.Error("an acme-tls/1 handshake succeeded while Let's Encrypt is off")
	}
}

// TestACMENeverBlocks: New and the pages answer at once while the CA
// hangs; the self-signed certificate is served meanwhile; stopping the
// server does not wait for the CA.
func TestACMENeverBlocks(t *testing.T) {
	fake := newFakeACME(t)
	fake.setMode("hang")
	var a *acmeEnv
	start := time.Now()
	a = newACMEEnv(t, fake, envOpts{}, func(c *Config) {
		c.ACME = func() ACMEConfig {
			return ACMEConfig{Domain: acmeName, DirectoryURL: fake.directory(), TermsAccepted: true}
		}
	})
	a.waitState(t, ACMEStateObtaining)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("start took %v", d)
	}
	b := a.browser()
	resp := a.raw(b, http.MethodGet, "/login", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login while the CA hangs: %d", resp.StatusCode)
	}
	resp.Body.Close()
	if c := a.servedCert(t, acmeName); a.isACME(c) || !isSelfSigned(c) {
		t.Error("not the self-signed certificate while obtaining")
	}
}

// TestACMEFailure: a refusing CA gives state failed, the warning, the
// self-signed fallback, attempts again on the back-off, and one log line
// and one event for the repeated error.
func TestACMEFailure(t *testing.T) {
	fake := newFakeACME(t)
	fake.setMode("refuse")
	// From the third failure on the next attempt is an hour away, so the
	// state stays failed while the checks below run (with the short retry
	// a loaded runner could be in the fourth attempt, state obtaining).
	var hold atomic.Bool
	hold.Store(true)
	var failures atomic.Int32
	old := jitter
	jitter = func(d time.Duration) time.Duration {
		if failures.Add(1) >= 3 && hold.Load() {
			return time.Hour
		}
		return d
	}
	t.Cleanup(func() { jitter = old })
	a := newACMEEnv(t, fake, envOpts{}, func(c *Config) {
		c.ACMERetry, c.ACMERetryMax = 50*time.Millisecond, 200*time.Millisecond
	})
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	waitFor(t, 20*time.Second, "three refused attempts", func() bool {
		return a.srv.acme.failuresSoFar() >= 3
	})
	if n, _ := fake.counts(); n < 3 {
		t.Errorf("%d orders for three attempts: an attempt did not reach the CA", n)
	}
	st := a.srv.Info().ACME
	if st.State != ACMEStateFailed || !strings.Contains(st.Error, "the fake CA refuses this name (rejectedIdentifier)") {
		t.Fatalf("status = %+v", st)
	}
	if st.NextAttemptAt.Sub(st.LastAttemptAt) <= 0 {
		t.Errorf("next attempt %v not after the last %v", st.NextAttemptAt, st.LastAttemptAt)
	}
	w := a.srv.ACMEWarning()
	if !strings.Contains(w, "could not get a certificate for "+acmeName+" from Let's Encrypt") ||
		!strings.Contains(w, "self-signed certificate meanwhile") {
		t.Errorf("warning = %q", w)
	}
	if c := a.servedCert(t, acmeName); a.isACME(c) || !isSelfSigned(c) {
		t.Error("no self-signed fallback")
	}
	b := a.browser()
	a.login(b)
	if txt, _ := b.Get("/settings").ByID("acme-state"); !strings.Contains(txt, "could not get a certificate for "+acmeName) ||
		!strings.Contains(txt, "the fake CA refuses this name") || !strings.Contains(txt, "self-signed certificate is used meanwhile") {
		t.Errorf("Settings acme-state = %q", txt)
	}
	if n := strings.Count(a.logs.String(), "could not get a Let's Encrypt certificate"); n != 1 {
		t.Errorf("%d log lines for one repeated error, want 1", n)
	}
	if n := strings.Count(a.eventLog(), "could not get a certificate"); n != 1 {
		t.Errorf("%d events for one repeated error, want 1", n)
	}
	// A different error is logged once more.
	fake.setMode("ok")
	fake.setTarget("") // the validation now fails differently
	hold.Store(false)
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN)) // wakes the obtainer
	waitFor(t, 20*time.Second, "a second distinct error", func() bool {
		return strings.Count(a.logs.String(), "could not get a Let's Encrypt certificate") == 2
	})
}

// rawState is the obtainer's own state (status() may override it).
func (r *acmeRunner) rawState() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// failuresSoFar is a test accessor.
func (r *acmeRunner) failuresSoFar() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failures
}

// TestACMEDirectoryConstant: localapi's copy of Let's Encrypt's
// directory URL is autocert's.
func TestACMEDirectoryConstant(t *testing.T) {
	if LetsEncryptDirectory != autocert.DefaultACMEDirectory {
		t.Errorf("%s != %s", LetsEncryptDirectory, autocert.DefaultACMEDirectory)
	}
}

// TestACMERetrySchedule: 30 min doubling to 24 h, ±10 % jitter, on a fake
// clock.
func TestACMERetrySchedule(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)}
	s := &Server{now: clock.Now, log: slog.New(slog.DiscardHandler)}
	s.acme = &acmeRunner{s: s, wake: make(chan struct{}, 1)}
	r := s.acme
	r.want = ACMEConfig{Domain: acmeName, TermsAccepted: true}.normalized()
	old := jitter
	jitter = func(d time.Duration) time.Duration { return d }
	defer func() { jitter = old }()
	want := []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	for i, w := range want {
		r.failed(errors.New("x"), acmeRetry, acmeRetryMax)
		if got := r.nextAttempt.Sub(clock.Now()); got != w {
			t.Errorf("failure %d: next attempt in %v, want %v", i+1, got, w)
		}
	}
	jitter = old
	for range 200 {
		d := jitter(time.Hour)
		if d < 54*time.Minute || d > 66*time.Minute {
			t.Fatalf("jitter(1h) = %v, outside ±10 %%", d)
		}
	}
	// The error text is one line of at most 500 bytes.
	long := strings.Repeat("é", 400) + "\nsecond line"
	if m := acmeErrorText(errors.New(long)); len(m) > maxACMEError || strings.Contains(m, "\n") {
		t.Errorf("error text %d bytes or multi-line", len(m))
	}
}

// TestACMERenewal: autocert renews a short-lived certificate by itself
// (RenewBefore); the recheck picks the new one up and serves it.
func TestACMERenewal(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeTLSALPN)
	fake.setLifetime(20 * time.Second)
	a := newACMEEnv(t, fake, envOpts{}, func(c *Config) {
		c.ACMERenewBefore = 17 * time.Second
		c.ACMERecheck = 200 * time.Millisecond
	})
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	first := a.waitState(t, ACMEStateOK).CertSHA256
	waitFor(t, 30*time.Second, "a renewed certificate", func() bool {
		st := a.srv.Info().ACME
		return st != nil && st.CertSHA256 != "" && st.CertSHA256 != first
	})
	if c := a.servedCert(t, acmeName); Fingerprint(c.Raw) == first {
		t.Error("still serving the old certificate")
	}
	if !strings.Contains(a.eventLog(), "was renewed") {
		t.Errorf("no renewal event: %s", a.eventLog())
	}
	if _, issued := fake.counts(); issued < 2 {
		t.Errorf("issued %d, want at least 2", issued)
	}
	// Ending within 14 days: the warning.
	if w := a.srv.ACMEWarning(); !strings.Contains(w, "has not been renewed yet") {
		t.Errorf("warning for a certificate ending soon = %q", w)
	}
}

// TestACMERestartReusesCache: a restart serves the cached certificate
// without a new order.
func TestACMERestartReusesCache(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeTLSALPN)
	certDir := filepath.Join(shortDir(t), "web")
	a := newACMEEnv(t, fake, envOpts{certDir: certDir}, nil)
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	fp := a.waitState(t, ACMEStateOK).CertSHA256
	orders, _ := fake.counts()

	cfg := a.cfg(ACMEChallengeTLSALPN)
	b := newACMEEnv(t, fake, envOpts{certDir: certDir}, func(c *Config) {
		c.ACME = func() ACMEConfig { return cfg }
	})
	st := b.waitState(t, ACMEStateOK)
	if st.CertSHA256 != fp {
		t.Errorf("fingerprint after restart %s, want %s", st.CertSHA256, fp)
	}
	if n, _ := fake.counts(); n != orders {
		t.Errorf("orders %d after restart, want %d", n, orders)
	}
	if c := b.servedCert(t, acmeName); Fingerprint(c.Raw) != fp {
		t.Error("the restarted server does not serve the cached certificate")
	}
}

// TestACMECacheIsPerCA: a restart with another ACME directory (staging,
// then production, as the docs advise) does not serve the first CA's
// cached certificate: it orders from the new CA and serves a certificate
// that chains to it (review finding: autocert names a cached certificate
// by domain only, so one shared cache served the staging certificate).
func TestACMECacheIsPerCA(t *testing.T) {
	staging := newFakeACME(t, ACMEChallengeTLSALPN)
	certDir := filepath.Join(shortDir(t), "web")
	a := newACMEEnv(t, staging, envOpts{certDir: certDir}, nil)
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	fpStaging := a.waitState(t, ACMEStateOK).CertSHA256

	prod := newFakeACME(t, ACMEChallengeTLSALPN)
	var cfg ACMEConfig
	b := newACMEEnv(t, prod, envOpts{certDir: certDir}, func(c *Config) {
		c.ACME = func() ACMEConfig { return cfg }
	})
	cfg = b.cfg(ACMEChallengeTLSALPN)
	b.srv.SetACME(cfg)
	st := b.waitState(t, ACMEStateOK)
	if st.CertSHA256 == fpStaging || st.Directory != prod.directory() {
		t.Fatalf("after the switch: status %+v, the staging certificate was %s", st, fpStaging)
	}
	if n, _ := prod.counts(); n == 0 {
		t.Error("no order reached the new CA")
	}
	c := b.servedCert(t, acmeName)
	if _, err := c.Verify(x509.VerifyOptions{Roots: prod.roots, DNSName: acmeName}); err != nil {
		t.Errorf("the served certificate does not chain to the new CA: %v", err)
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: staging.roots, DNSName: acmeName}); err == nil {
		t.Error("the served certificate is the first CA's")
	}
	if ACMECacheDir(certDir, staging.directory()) == ACMECacheDir(certDir, prod.directory()) ||
		ACMECacheDir(certDir, "") != ACMECacheDir(certDir, LetsEncryptDirectory) {
		t.Error("cache directories are not one per directory URL")
	}
}

// TestACMEChangeAfterIssue: turning it off or changing the name stops
// serving the certificate at once and asks for a restart; turning the
// same setting back on serves it again.
func TestACMEChangeAfterIssue(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeTLSALPN)
	a := newACMEEnv(t, fake, envOpts{}, nil)
	on := a.cfg(ACMEChallengeTLSALPN)
	a.srv.SetACME(on)
	fp := a.waitState(t, ACMEStateOK).CertSHA256

	a.srv.SetACME(ACMEConfig{})
	if c := a.servedCert(t, acmeName); a.isACME(c) {
		t.Error("still served after turning it off")
	}
	st := a.srv.Info().ACME
	if st == nil || st.State != ACMEStateRestartNeeded || st.Domain != "" || st.CertSHA256 != "" {
		t.Errorf("status after off = %+v", st)
	}
	if w := a.srv.ACMEWarning(); w != "" {
		t.Errorf("warning after off: %q", w)
	}
	for _, h := range a.srv.Info().AllowedHosts {
		if h == acmeName {
			t.Error("the name stays in the allow-list after off")
		}
	}

	other := on
	other.Domain = "other.example.org"
	a.srv.SetACME(other)
	if c := a.servedCert(t, acmeName); a.isACME(c) {
		t.Error("the old name's certificate is served under a new name setting")
	}
	if st := a.waitState(t, ACMEStateRestartNeeded); st.Domain != "other.example.org" {
		t.Errorf("status = %+v", st)
	}
	// The obtainer itself waits for the restart: no attempt with the
	// certificate's Manager under the new name.
	waitFor(t, 5*time.Second, "the obtainer to park", func() bool { return a.srv.acme.rawState() == ACMEStateRestartNeeded })
	if strings.Contains(a.logs.String(), "could not get") {
		t.Errorf("an attempt was made under the new name:\n%s", a.logs.String())
	}

	// A new e-mail address keeps serving the same name's certificate, but
	// is used for issuance from the next start.
	mail := on
	mail.Email = "new@example.org"
	a.srv.SetACME(mail)
	if c := a.servedCert(t, acmeName); Fingerprint(c.Raw) != fp {
		t.Error("a new e-mail address stopped serving the certificate")
	}
	a.waitState(t, ACMEStateRestartNeeded)

	a.srv.SetACME(on)
	if st := a.waitState(t, ACMEStateOK); st.CertSHA256 != fp {
		t.Errorf("back on: %+v", st)
	}
	if c := a.servedCert(t, acmeName); Fingerprint(c.Raw) != fp {
		t.Error("back on: not served")
	}
}

// TestACMEChangeBeforeIssue: before the first certificate, a new setting
// is used at once (no restart).
func TestACMEChangeBeforeIssue(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeHTTP)
	fake.setMode("refuse")
	a := newACMEEnv(t, fake, envOpts{}, func(c *Config) { c.ACMERetry = time.Hour })
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	a.waitState(t, ACMEStateFailed)
	fake.setMode("ok")
	a.srv.SetACME(a.cfg(ACMEChallengeHTTP)) // no wait for the hour of back-off
	a.waitState(t, ACMEStateOK)
}

// TestACMETokenConnections: an "acme-tls/1" hello gets the token
// certificate only for the name being validated, and such a connection
// never reaches the HTTP handlers.
func TestACMETokenConnections(t *testing.T) {
	fake := newFakeACME(t, ACMEChallengeTLSALPN)
	fake.setMode("hang") // keeps the Manager current without issuing
	a := newACMEEnv(t, fake, envOpts{}, nil)
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	a.waitState(t, ACMEStateObtaining)

	// Plant a token certificate in autocert's cache, as a running
	// TLS-ALPN-01 challenge does.
	writeTokenCert(t, filepath.Join(ACMECacheDir(a.certDir, fake.directory()), acmeName+"+token"), acmeName)

	c, err := a.dial(acmeName, "acme-tls/1")
	if err != nil {
		t.Fatalf("acme-tls/1 handshake: %v", err)
	}
	if p := c.ConnectionState().NegotiatedProtocol; p != "acme-tls/1" {
		t.Errorf("negotiated %q", p)
	}
	if n := c.ConnectionState().PeerCertificates[0].DNSNames; len(n) != 1 || n[0] != acmeName {
		t.Errorf("token certificate for %v", n)
	}
	// HTTP over it gets no answer: net/http closes a connection with an
	// ALPN protocol it does not serve.
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "GET /login HTTP/1.1\r\nHost: %s\r\n\r\n", acmeName)
	b, _ := io.ReadAll(c)
	c.Close()
	if len(b) != 0 {
		t.Errorf("an acme-tls/1 connection was answered: %q", b)
	}

	// Another name: no token certificate, the handshake fails.
	if c, err := a.dial("other.example.org", "acme-tls/1"); err == nil {
		c.Close()
		t.Error("a token handshake for another name succeeded")
	}
	// A normal client offering acme-tls/1 among others gets the normal
	// configuration.
	c2, err := a.dial(acmeName, "h2", "http/1.1", "acme-tls/1")
	if err != nil {
		t.Fatal(err)
	}
	if p := c2.ConnectionState().NegotiatedProtocol; p == "acme-tls/1" {
		t.Error("a normal client negotiated acme-tls/1")
	}
	c2.Close()
}

// writeTokenCert writes a PEM key and certificate as autocert's cache
// holds a token certificate.
func writeTokenCert(t *testing.T, path, name string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(key)
	out := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestACMEStopsWithRun: Run returns promptly while an attempt hangs at
// the CA (autocert's own five-minute limit is not waited for).
func TestACMEStopsWithRun(t *testing.T) {
	fake := newFakeACME(t)
	fake.setMode("hang")
	a := newACMEEnv(t, fake, envOpts{}, nil)
	a.srv.SetACME(a.cfg(ACMEChallengeTLSALPN))
	a.waitState(t, ACMEStateObtaining)
	time.Sleep(200 * time.Millisecond) // let the order reach the CA
	start := time.Now()
	a.stop()
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Run took %v to stop while the CA hangs", d)
	}
}

// TestACMESettingsForm: the Settings page's Let's Encrypt form sends the
// fields it shows (not those fixed by a flag), the terms checkbox only
// until accepted, and "Turn off" sends an empty name.
func TestACMESettingsForm(t *testing.T) {
	e := newEnv(t, envOpts{})
	b := e.browser()
	e.login(b)
	p := b.Get("/settings")
	form, ok := p.Forms()["acme-form"]
	if !ok {
		t.Fatal("no acme-form")
	}
	if form.Fields.Get("acme_challenge") != ACMEChallengeTLSALPN {
		t.Errorf("default challenge %q", form.Fields.Get("acme_challenge"))
	}
	if !strings.Contains(p.Body, `href="https://letsencrypt.org/repository/"`) || !strings.Contains(p.Body, `id="accept_terms"`) {
		t.Error("no subscriber agreement link or checkbox")
	}
	b.Submit(p, "acme-form", url.Values{"acme_domain": {" Box.Example.org "}, "acme_email": {"me@example.org"},
		"acme_challenge": {ACMEChallengeHTTP}, "accept_terms": {"1"}, "action": {"save"}})
	var put localapi.Settings
	if err := json.Unmarshal([]byte(e.api.lastSettingsPut), &put); err != nil || put.Web == nil || put.Web.ACME == nil {
		t.Fatalf("PUT body %q", e.api.lastSettingsPut)
	}
	a := put.Web.ACME
	if deref(a.Domain) != "Box.Example.org" || deref(a.Email) != "me@example.org" || deref(a.Challenge) != ACMEChallengeHTTP ||
		a.AcceptTerms == nil || !*a.AcceptTerms || put.Web.Listen != nil || put.Web.AllowedHosts != nil {
		t.Errorf("PUT body %s", e.api.lastSettingsPut)
	}

	// Accepted before, the name fixed by a flag: no checkbox, no name sent.
	e.api.mu.Lock()
	e.api.settings.Web.ACME = &localapi.ACMESettings{Domain: ptr(acmeName), Email: ptr(""), Challenge: ptr(ACMEChallengeTLSALPN),
		DirectoryURL: ptr(""), TermsAcceptedAt: time.Now(), Overridden: []string{"domain"}}
	e.api.mu.Unlock()
	p = b.Get("/settings")
	form = p.Forms()["acme-form"]
	if form.Fields.Has("acme_domain") || strings.Contains(p.Body, `id="accept_terms"`) || !strings.Contains(p.Body, "(set for this run)") {
		t.Errorf("fixed name or accepted terms shown as editable")
	}
	b.Submit(p, "acme-form", url.Values{"action": {"save"}})
	put = localapi.Settings{}
	json.Unmarshal([]byte(e.api.lastSettingsPut), &put)
	if a := put.Web.ACME; a.Domain != nil || a.AcceptTerms != nil {
		t.Errorf("PUT body %s", e.api.lastSettingsPut)
	}

	// Turn off (offered only when the name is not fixed).
	e.api.mu.Lock()
	e.api.settings.Web.ACME.Overridden = nil
	e.api.mu.Unlock()
	b.Submit(b.Get("/settings"), "acme-form", url.Values{"action": {"off"}})
	put = localapi.Settings{}
	json.Unmarshal([]byte(e.api.lastSettingsPut), &put)
	if a := put.Web.ACME; a.Domain == nil || *a.Domain != "" || a.Email != nil {
		t.Errorf("turn off sent %s", e.api.lastSettingsPut)
	}
}
