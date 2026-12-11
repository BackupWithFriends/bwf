package web

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Let's Encrypt for the web UI (contracts §21.12). The self-signed (or the
// user's own) certificate of tls.go stays the default and is always kept:
// it is served for every name other than the configured one, and whenever
// no Let's Encrypt certificate is available.
//
// The design keeps the CA out of every TLS handshake:
//
//   - GetCertificate (serving) only looks at a certificate already held in
//     memory (acmeRunner.cert); it never starts an issuance. autocert's own
//     GetCertificate would issue inline, for up to five minutes, and fail
//     the handshake on error.
//   - The obtainer (acmeRunner.loop, started by Run once the listener
//     accepts connections) asks autocert for the certificate in the
//     background, retries with back-off on failure, and re-reads it every
//     12 hours so that autocert's own renewal is picked up.
//   - A TLS-ALPN-01 challenge hello (ALPN exactly "acme-tls/1") gets a
//     separate tls.Config from GetConfigForClient, which offers only
//     "acme-tls/1" and the token certificate; every other client sees the
//     normal configuration. net/http closes an "acme-tls/1" connection
//     right after the handshake (it is not HTTP).
//   - An HTTP-01 challenge is answered on the existing plain-HTTP path of
//     the UI's port (servePlainHTTP), for the configured name only.
//
// autocert offers no way to stop the renewal timers of a Manager that
// holds a certificate. So once a certificate was obtained, a change of the
// setting is used for issuance only from the next start (state
// "restart_needed"); serving the old certificate stops at once when the
// name or the directory changes, or Let's Encrypt is turned off. Before the
// first success no timer runs, and every attempt uses a fresh Manager with
// the current setting.
//
// The ACME account key, the certificate keys and the token certificates
// live in <data>/web/acme (0700; autocert writes its files 0600). They are
// secrets: never logged, never in an API answer.

// LetsEncryptDirectory is Let's Encrypt's production ACME directory, used
// when the setting names none (autocert.DefaultACMEDirectory; a test
// checks that they agree).
const LetsEncryptDirectory = localapi.LetsEncryptDirectory

// The ACME challenges (copies of state.ACMEChallengeTLSALPN and
// state.ACMEChallengeHTTP; this package imports no state package).
const (
	ACMEChallengeTLSALPN = "tls-alpn-01"
	ACMEChallengeHTTP    = "http-01"
)

// ACME states shown in localapi.ACMEStatus.State.
const (
	ACMEStateStarting      = localapi.ACMEStateStarting
	ACMEStateObtaining     = localapi.ACMEStateObtaining
	ACMEStateOK            = localapi.ACMEStateOK
	ACMEStateFailed        = localapi.ACMEStateFailed
	ACMEStateRestartNeeded = localapi.ACMEStateRestartNeeded
)

// acmeDirName is the cache directory under Config.CertDir.
const acmeDirName = "acme"

// ACMECacheDir is the certificate cache of one ACME directory (one CA):
// <certDir>/acme/<the first 16 hex digits of the SHA-256 of the directory
// URL>. autocert names a cached certificate by its domain only and keeps
// one account key, so a cache shared by two CAs would serve the first
// CA's certificate after a switch (staging to production, say) until its
// renewal (contracts §21.12.4). directoryURL "" is Let's Encrypt's, as in
// ACMEConfig.
func ACMECacheDir(certDir, directoryURL string) string {
	if directoryURL == "" {
		directoryURL = LetsEncryptDirectory
	}
	sum := sha256.Sum256([]byte(directoryURL))
	return filepath.Join(certDir, acmeDirName, hex.EncodeToString(sum[:])[:16])
}

// Timing of the obtainer (contracts §21.12.3, §21.13); Config's test hooks
// override them.
const (
	acmeRetry    = 30 * time.Minute
	acmeRetryMax = 24 * time.Hour
	acmeRecheck  = 12 * time.Hour
	// acmeWarnBefore: the box warning web_certificate shows while the Let's
	// Encrypt certificate ends within this time (autocert renews 30 days
	// before the end, so this means renewal keeps failing).
	acmeWarnBefore = 14 * 24 * time.Hour
	// maxACMEError bounds the error text kept and shown.
	maxACMEError = 500
	// acmeHTTPTimeout bounds one request to the CA.
	acmeHTTPTimeout = time.Minute
)

// ACMEConfig is the resolved Let's Encrypt setting (flags, variables,
// state). Domain "" is off.
type ACMEConfig struct {
	Domain       string // lowercase, no trailing dot
	Email        string
	Challenge    string // ACMEChallengeTLSALPN (also for "") or ACMEChallengeHTTP
	DirectoryURL string // "" = LetsEncryptDirectory
	// TermsAccepted: the owner accepted the CA's subscriber agreement
	// (stored as terms_accepted_at, or given by --web-acme). Without it
	// the setting counts as off.
	TermsAccepted bool
}

// normalized returns c with the defaults filled in and the name in normal
// form; a setting without accepted terms is off.
func (c ACMEConfig) normalized() ACMEConfig {
	c.Domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(c.Domain)), ".")
	if c.Challenge == "" {
		c.Challenge = ACMEChallengeTLSALPN
	}
	if c.DirectoryURL == "" {
		c.DirectoryURL = LetsEncryptDirectory
	}
	if !c.TermsAccepted {
		c.Domain = ""
	}
	return c
}

// on reports whether Let's Encrypt is configured (c normalized).
func (c ACMEConfig) on() bool { return c.Domain != "" }

// sameCertificate reports whether a certificate obtained under a is still
// the one to serve under b: same name and same CA.
func sameCertificate(a, b ACMEConfig) bool {
	return a.Domain == b.Domain && a.DirectoryURL == b.DirectoryURL
}

// sameIssuance reports whether a Manager made for a can serve b unchanged.
func sameIssuance(a, b ACMEConfig) bool {
	return sameCertificate(a, b) && a.Email == b.Email && a.Challenge == b.Challenge
}

// acmeCert is a Let's Encrypt certificate held for serving.
type acmeCert struct {
	pair        *tls.Certificate
	leaf        *x509.Certificate
	fingerprint string
	cfg         ACMEConfig // the setting it was obtained under
}

// acmeRunner is the server's Let's Encrypt part.
type acmeRunner struct {
	s *Server

	cert atomic.Pointer[acmeCert] // nil until obtained
	wake chan struct{}            // capacity 1: the setting changed

	mu   sync.Mutex
	want ACMEConfig // the current setting (normalized)
	// mgr is the Manager of the latest attempt (or the one that holds the
	// certificate), made under mgrCfg. Challenges are answered by it.
	mgr    *autocert.Manager
	mgrCfg ACMEConfig
	// http01 is mgr.HTTPHandler, when mgrCfg.Challenge is http-01.
	http01 http.Handler
	// locked: mgr obtained a certificate, so its renewal timers run until
	// bwfd restarts; it is never replaced.
	locked      bool
	state       string
	err         string
	lastAttempt time.Time
	nextAttempt time.Time
	failures    int    // consecutive failed attempts
	loggedErr   string // the last error logged (one line per distinct error)
	// transport carries the CA requests; Run's context cancels them.
	transport http.RoundTripper
}

func newACMERunner(s *Server) *acmeRunner {
	r := &acmeRunner{s: s, wake: make(chan struct{}, 1), state: ACMEStateStarting}
	if s.cfg.ACME != nil {
		r.want = s.cfg.ACME().normalized()
	}
	return r
}

// timing returns the obtainer's intervals with the test hooks applied.
func (r *acmeRunner) timing() (retry, retryMax, recheck time.Duration) {
	retry, retryMax, recheck = acmeRetry, acmeRetryMax, acmeRecheck
	if d := r.s.cfg.ACMERetry; d > 0 {
		retry = d
	}
	if d := r.s.cfg.ACMERetryMax; d > 0 {
		retryMax = d
	}
	if d := r.s.cfg.ACMERecheck; d > 0 {
		recheck = d
	}
	return retry, max(retry, retryMax), recheck
}

// SetACME applies a changed Let's Encrypt setting (the daemon calls it
// after PUT /v1/settings). Turning it on starts the obtainer at once;
// serving follows the new setting at once; see the package comment for
// what waits for a restart.
func (s *Server) SetACME(c ACMEConfig) {
	r := s.acme
	r.mu.Lock()
	r.want = c.normalized()
	if !r.locked {
		r.failures = 0
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// active returns the Manager that may answer challenges and whose
// certificate may be served: Let's Encrypt is on and the Manager was made
// for the current name and CA. The caller holds r.mu.
func (r *acmeRunner) activeLocked() *autocert.Manager {
	if !r.want.on() || r.mgr == nil || !sameCertificate(r.mgrCfg, r.want) {
		return nil
	}
	return r.mgr
}

// domain returns the configured name while Let's Encrypt is on, else "".
func (r *acmeRunner) domain() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.want.Domain
}

// ---- Serving (never blocks a handshake)

// serving returns the Let's Encrypt certificate for a TLS server name, or
// nil: only for the configured name (any case, one trailing dot), only
// while the setting still names that certificate's name and CA, and only
// while it is valid now.
func (r *acmeRunner) serving(serverName string) *acmeCert {
	c := r.cert.Load()
	if c == nil {
		return nil
	}
	name := strings.TrimSuffix(strings.ToLower(serverName), ".")
	r.mu.Lock()
	want := r.want
	r.mu.Unlock()
	if !want.on() || name != want.Domain || !sameCertificate(c.cfg, want) {
		return nil
	}
	now := r.s.now()
	if now.Before(c.leaf.NotBefore) || now.After(c.leaf.NotAfter) {
		return nil
	}
	return c
}

// getCertificate is the TLS configuration's GetCertificate: the Let's
// Encrypt certificate for its name, else the self-signed (or own) one.
func (s *Server) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c := s.acme.serving(hello.ServerName); c != nil {
		return c.pair, nil
	}
	return &s.cert.Load().pair, nil
}

// wantsTokenCert reports whether a hello is a TLS-ALPN-01 validation: its
// only ALPN protocol is "acme-tls/1" (RFC 8737; as autocert decides).
func wantsTokenCert(hello *tls.ClientHelloInfo) bool {
	return len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto
}

// getConfigForClient gives a TLS-ALPN-01 validation hello a configuration
// that offers only "acme-tls/1" and answers with autocert's token
// certificate (or fails the handshake when there is none for the name).
// Every other hello keeps the normal configuration (nil).
func (s *Server) getConfigForClient(hello *tls.ClientHelloInfo) (*tls.Config, error) {
	if !wantsTokenCert(hello) {
		return nil, nil
	}
	r := s.acme
	// Answered for either challenge setting: autocert always tries
	// TLS-ALPN-01 first, also when http-01 is chosen.
	r.mu.Lock()
	m := r.activeLocked()
	r.mu.Unlock()
	if m == nil {
		return nil, errors.New("web: no ACME challenge is pending")
	}
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{acme.ALPNProto},
		GetCertificate: m.GetCertificate, // only token certificates for such a hello
	}, nil
}

// acmeHTTPChallenge answers a plain-HTTP HTTP-01 validation request on the
// TLS port (servePlainHTTP), and reports whether it did. Only GET and HEAD
// of /.well-known/acme-challenge/<token> for the configured name, while the
// challenge is http-01; anything else is answered as before.
func (s *Server) acmeHTTPChallenge(req *http.Request) (*http.Response, bool) {
	if !strings.HasPrefix(req.URL.Path, "/.well-known/acme-challenge/") ||
		(req.Method != http.MethodGet && req.Method != http.MethodHead) {
		return nil, false
	}
	r := s.acme
	r.mu.Lock()
	h := r.http01
	domain := ""
	if m := r.activeLocked(); m == nil || r.mgrCfg.Challenge != ACMEChallengeHTTP {
		h = nil
	} else {
		domain = r.mgrCfg.Domain
	}
	r.mu.Unlock()
	if h == nil {
		return nil, false
	}
	host, _ := s.hostAllowed(req.Host, false) // lowercase, no port, no trailing dot
	if host != domain {
		return nil, false
	}
	req.Host = domain // autocert's host policy compares the bare name
	rec := &tokenRecorder{header: http.Header{}, status: http.StatusOK}
	h.ServeHTTP(rec, req)
	resp := &http.Response{
		ProtoMajor: 1, ProtoMinor: 1,
		StatusCode:    rec.status,
		Header:        http.Header{},
		Close:         true,
		ContentLength: int64(len(rec.body)),
		Body:          io.NopCloser(strings.NewReader(string(rec.body))),
	}
	resp.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp.Header.Set("Cache-Control", "no-store")
	resp.Header.Set("Connection", "close")
	setSecurityHeaders(resp.Header)
	if req.Method == http.MethodHead {
		resp.Body = http.NoBody
	}
	return resp, true
}

// tokenRecorder is the ResponseWriter for autocert's HTTP-01 handler: a
// key authorization is short, so at most 4 KiB is kept.
type tokenRecorder struct {
	header http.Header
	status int
	wrote  bool
	body   []byte
}

func (t *tokenRecorder) Header() http.Header { return t.header }

func (t *tokenRecorder) WriteHeader(code int) {
	if !t.wrote {
		t.status, t.wrote = code, true
	}
}

func (t *tokenRecorder) Write(b []byte) (int, error) {
	t.wrote = true
	if room := 4096 - len(t.body); room > 0 {
		t.body = append(t.body, b[:min(len(b), room)]...)
	}
	return len(b), nil
}

// ---- The obtainer

// loop runs until ctx ends: it obtains the certificate while Let's
// Encrypt is on, retries with back-off, and re-reads it every recheck.
func (r *acmeRunner) loop(ctx context.Context) {
	r.mu.Lock()
	r.transport = &ctxTransport{base: r.baseTransport(), ctx: ctx}
	r.mu.Unlock()
	for {
		wait, ok := r.step(ctx)
		if !ok {
			return
		}
		if wait < 0 { // the setting changed during an attempt
			continue
		}
		var timer *time.Timer
		var fire <-chan time.Time
		if wait > 0 {
			timer = time.NewTimer(wait)
			fire = timer.C
		}
		select {
		case <-ctx.Done():
		case <-r.wake:
		case <-fire:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// baseTransport is the HTTP transport to the CA (the test hook's, or a
// fresh one with the proxy settings of the environment).
func (r *acmeRunner) baseTransport() http.RoundTripper {
	if c := r.s.cfg.ACMEHTTPClient; c != nil && c.Transport != nil {
		return c.Transport
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = acmeHTTPTimeout
	return t
}

// step does what the setting asks now and returns how long to wait before
// the next step (0: only for a change of the setting; < 0: at once); false
// when ctx ended.
func (r *acmeRunner) step(ctx context.Context) (time.Duration, bool) {
	retry, retryMax, recheck := r.timing()
	r.mu.Lock()
	want := r.want
	switch {
	case r.locked && !sameIssuance(r.mgrCfg, want):
		// The certificate's Manager keeps its renewal timers; a new
		// setting is used from the next start.
		r.state, r.err, r.nextAttempt = ACMEStateRestartNeeded, "", time.Time{}
		r.mu.Unlock()
		return 0, true
	case !want.on():
		r.state, r.err, r.nextAttempt, r.failures = ACMEStateStarting, "", time.Time{}, 0
		r.mu.Unlock()
		return 0, true
	}
	m := r.mgr
	if !r.locked {
		var err error
		if m, err = r.newManagerLocked(want); err != nil {
			r.mu.Unlock()
			r.failed(err, retry, retryMax)
			return r.waitLocked(), true
		}
	}
	r.state = ACMEStateObtaining
	r.lastAttempt = r.s.now()
	r.nextAttempt = time.Time{}
	r.mu.Unlock()

	cert, err := r.attempt(ctx, m, want)
	if ctx.Err() != nil {
		return 0, false
	}
	if errors.Is(err, errSuperseded) {
		// Abandoned for a new setting; the old goroutine ends by itself
		// and its Manager answers no challenge any more.
		return -1, true
	}
	if err != nil {
		r.failed(err, retry, retryMax)
		return r.waitLocked(), true
	}
	r.succeeded(m, want, cert, recheck)
	return r.waitLocked(), true
}

// waitLocked returns the time until the next planned attempt.
func (r *acmeRunner) waitLocked() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.nextAttempt.IsZero() {
		return 0
	}
	return max(r.nextAttempt.Sub(r.s.now()), time.Millisecond)
}

// newManagerLocked makes the Manager for one attempt under cfg (the
// caller holds r.mu) and makes the cache directory 0700.
func (r *acmeRunner) newManagerLocked(cfg ACMEConfig) (*autocert.Manager, error) {
	dir := ACMECacheDir(r.s.cfg.CertDir, cfg.DirectoryURL)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot create the certificate cache %s: %w", dir, err)
	}
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0o700); err != nil {
			return nil, fmt.Errorf("cannot set the permissions of the certificate cache %s: %w", d, err)
		}
	}
	m := &autocert.Manager{
		// The owner accepted the CA's terms in the setting (ACMEConfig
		// with TermsAccepted; a setting without it is off).
		Prompt:      autocert.AcceptTOS,
		Cache:       autocert.DirCache(dir),
		HostPolicy:  autocert.HostWhitelist(cfg.Domain),
		Email:       cfg.Email,
		RenewBefore: r.s.cfg.ACMERenewBefore,
		Client: &acme.Client{
			DirectoryURL: cfg.DirectoryURL,
			HTTPClient:   &http.Client{Transport: r.transport, Timeout: 2 * acmeHTTPTimeout},
			UserAgent:    "bwf-webui",
		},
	}
	r.http01 = nil
	if cfg.Challenge == ACMEChallengeHTTP {
		// Calling HTTPHandler turns HTTP-01 on in autocert (it still tries
		// TLS-ALPN-01 first). The handler is used by servePlainHTTP.
		r.http01 = m.HTTPHandler(http.NotFoundHandler())
	}
	r.mgr, r.mgrCfg = m, cfg
	return m, nil
}

// errSuperseded: an attempt was abandoned because the setting changed.
var errSuperseded = errors.New("web: the Let's Encrypt setting changed")

// attempt asks the Manager for the certificate of cfg's name with a
// synthetic hello for an ECDSA P-256 certificate. autocert answers from its
// memory or cache, or issues (within its own five-minute limit). The call
// cannot be cancelled, so it runs in its own goroutine: ctx ending returns
// at once (the CA requests then fail through the transport), and so does a
// change of the setting that needs another Manager (errSuperseded; only
// before the first certificate, when nothing is locked).
func (r *acmeRunner) attempt(ctx context.Context, m *autocert.Manager, cfg ACMEConfig) (*tls.Certificate, error) {
	hello := &tls.ClientHelloInfo{
		ServerName:       cfg.Domain,
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
		CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
	}
	type result struct {
		c   *tls.Certificate
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := m.GetCertificate(hello)
		done <- result{c, err}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-done:
			return res.c, res.err
		case <-r.wake:
			r.mu.Lock()
			changed := !r.locked && !sameIssuance(cfg, r.want)
			r.mu.Unlock()
			if changed {
				return nil, errSuperseded
			}
		}
	}
}

// succeeded keeps a certificate, logs a new one, and plans the recheck.
func (r *acmeRunner) succeeded(m *autocert.Manager, cfg ACMEConfig, c *tls.Certificate, recheck time.Duration) {
	leaf := c.Leaf
	if leaf == nil && len(c.Certificate) > 0 {
		leaf, _ = x509.ParseCertificate(c.Certificate[0])
	}
	if leaf == nil {
		r.failed(errors.New("the certificate authority returned no certificate"), recheck, recheck)
		return
	}
	fp := Fingerprint(leaf.Raw)
	now := r.s.now()
	if now.After(leaf.NotAfter) {
		r.mu.Lock()
		r.locked = true
		r.mu.Unlock()
		r.failed(errors.New("the Let's Encrypt certificate has expired and could not be renewed"), recheck, recheck)
		return
	}
	old := r.cert.Swap(&acmeCert{pair: c, leaf: leaf, fingerprint: fp, cfg: cfg})
	r.mu.Lock()
	r.locked = true
	r.state, r.err, r.failures, r.loggedErr = ACMEStateOK, "", 0, ""
	r.nextAttempt = now.Add(recheck)
	r.mu.Unlock()
	if old == nil || old.fingerprint != fp {
		what := "obtained"
		if old != nil {
			what = "renewed"
		}
		r.s.log.Info("web UI: Let's Encrypt certificate "+what, "domain", cfg.Domain,
			"cert_sha256", fp, "not_after", leaf.NotAfter.UTC().Format(time.RFC3339))
		r.s.event(fmt.Sprintf("The web UI's Let's Encrypt certificate for %s was %s; its fingerprint is %s, valid until %s.",
			cfg.Domain, what, fp, leaf.NotAfter.UTC().Format(time.RFC3339)))
	}
}

// failed records a failed attempt and plans the next one: retry, doubled
// per consecutive failure up to retryMax, with ±10 % jitter. A distinct
// error is logged and recorded as an event once.
func (r *acmeRunner) failed(err error, retry, retryMax time.Duration) {
	msg := acmeErrorText(err)
	r.mu.Lock()
	r.failures++
	d := retry
	for i := 1; i < r.failures && d < retryMax; i++ {
		d *= 2
	}
	d = min(d, retryMax)
	d = jitter(d)
	now := r.s.now()
	r.state, r.err = ACMEStateFailed, msg
	if r.lastAttempt.IsZero() {
		r.lastAttempt = now
	}
	r.nextAttempt = now.Add(d)
	domain := r.want.Domain
	logIt := msg != r.loggedErr
	r.loggedErr = msg
	r.mu.Unlock()
	if logIt {
		r.s.log.Warn("web UI: could not get a Let's Encrypt certificate; serving the self-signed certificate meanwhile",
			"domain", domain, "err", msg, "retry_in", d.Round(time.Second).String())
		r.s.event(fmt.Sprintf("The web UI could not get a certificate for %s from Let's Encrypt: %s. It uses its self-signed certificate meanwhile.", domain, msg))
	}
}

// jitter spreads d by ±10 %. A variable so that tests can pin it.
var jitter = func(d time.Duration) time.Duration {
	f := 0.9 + 0.2*rand.Float64()
	return time.Duration(float64(d) * f)
}

// acmeErrorText is the error shown and logged: one line, at most 500
// bytes. autocert's and the CA's errors name the problem, the name and the
// CA's URLs, never a key.
func acmeErrorText(err error) string {
	msg := err.Error()
	var ae *acme.Error
	if errors.As(err, &ae) && ae.Detail != "" {
		msg = ae.Detail
		if ae.ProblemType != "" {
			msg += " (" + strings.TrimPrefix(ae.ProblemType, "urn:ietf:params:acme:error:") + ")"
		}
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > maxACMEError {
		cut := maxACMEError
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut]
	}
	return msg
}

// ---- Status

// status reports the Let's Encrypt part for web.Info: nil while off (and
// no certificate's Manager still runs).
func (r *acmeRunner) status() *localapi.ACMEStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.want.on() && !r.locked {
		return nil
	}
	st := &localapi.ACMEStatus{
		Domain:        r.want.Domain,
		Email:         r.want.Email,
		Challenge:     r.want.Challenge,
		Directory:     r.want.DirectoryURL,
		State:         r.state,
		Error:         r.err,
		LastAttemptAt: r.lastAttempt,
		NextAttemptAt: r.nextAttempt,
	}
	if r.locked && (!r.want.on() || !sameIssuance(r.mgrCfg, r.want)) {
		st.State, st.Error, st.NextAttemptAt = ACMEStateRestartNeeded, "", time.Time{}
	}
	if !r.want.on() {
		st.Challenge, st.Directory = "", ""
	}
	if c := r.cert.Load(); c != nil && r.want.on() && sameCertificate(c.cfg, r.want) {
		st.CertSHA256 = c.fingerprint
		st.CertNotAfter = c.leaf.NotAfter
		st.CertIssuer = issuerName(c.leaf)
	}
	return st
}

// issuerName is a certificate's issuer for people ("Let's Encrypt R11").
func issuerName(c *x509.Certificate) string {
	parts := []string{}
	if len(c.Issuer.Organization) > 0 {
		parts = append(parts, c.Issuer.Organization[0])
	}
	if c.Issuer.CommonName != "" {
		parts = append(parts, c.Issuer.CommonName)
	}
	return strings.Join(parts, " ")
}

// ACMEWarning returns the text of the box-wide warning web_certificate
// (contracts §21.12.4), or "": Let's Encrypt is on and the last attempt
// failed, or the certificate ends within 14 days.
func (s *Server) ACMEWarning() string {
	st := s.acme.status()
	if st == nil || st.Domain == "" || st.State == ACMEStateRestartNeeded {
		return ""
	}
	switch {
	case st.State == ACMEStateFailed:
		return "The web UI could not get a certificate for " + st.Domain + " from Let's Encrypt: " + st.Error +
			". It uses its self-signed certificate meanwhile."
	case st.State == ACMEStateOK && !st.CertNotAfter.IsZero() && st.CertNotAfter.Sub(s.now()) < acmeWarnBefore:
		return "The web UI's Let's Encrypt certificate for " + st.Domain + " ends on " +
			st.CertNotAfter.UTC().Format("2006-01-02") + " and has not been renewed yet. " +
			"Check that the port forward for the challenge still works."
	}
	return ""
}

// ---- Requests to the CA end with Run

// ctxTransport cancels every request when ctx (Run's) ends, so that an
// attempt or a renewal of autocert, which use their own long contexts,
// stops when bwfd stops.
type ctxTransport struct {
	base http.RoundTripper
	ctx  context.Context
}

func (t *ctxTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(t.ctx, cancel)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, done: func() { stop(); cancel() }}
	return resp, nil
}

// cancelBody releases the request's context when the body is closed.
type cancelBody struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}
