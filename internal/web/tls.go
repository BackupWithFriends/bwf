package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The web UI speaks only HTTPS (contracts §20.2). bwfd makes a self-signed
// certificate on first start; a user may put their own pair in its place.

const (
	certFile = "tls-cert.pem"
	keyFile  = "tls-key.pem"
	// selfSignedOrg marks a certificate made by bwf: only those are
	// renewed or re-created.
	selfSignedOrg = "bwf self-signed"
	certValidity  = 397 * 24 * time.Hour
	renewBefore   = 30 * 24 * time.Hour
	// maxConns bounds the open connections (contracts §20.4), and
	// maxConnsPerSource those of one source (an IPv4 address or an IPv6
	// /64, as for the rate limits), so that one client cannot hold every
	// slot with idle keep-alive connections (M6 review).
	maxConns          = 128
	maxConnsPerSource = 16
	// peekTimeout bounds the wait for a connection's first byte and for a
	// plain-HTTP request.
	peekTimeout = 5 * time.Second
)

// discardLog is the http.Server's ErrorLog: TLS handshake errors from
// browsers that do not trust the certificate yet would fill the log, and
// the standard library's lines name client addresses.
var discardLog = log.New(io.Discard, "", 0)

// certificate is the served certificate and what is shown about it.
type certificate struct {
	pair        tls.Certificate
	leaf        *x509.Certificate
	fingerprint string // SHA-256 of the DER, "3A:7F:..."
	selfSigned  bool   // made by bwf
}

// Fingerprint returns the SHA-256 of a certificate's DER bytes as
// uppercase hex pairs joined with ":" (95 characters).
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(sum))
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// isSelfSigned reports whether c was made by bwf.
func isSelfSigned(c *x509.Certificate) bool {
	return len(c.Subject.Organization) == 1 && c.Subject.Organization[0] == selfSignedOrg
}

// loadCertificate loads the certificate pair from CertDir, creating it on
// first start, re-creating a bwf-made pair that does not load, and
// renewing a bwf-made certificate that ends within 30 days. A user's pair
// that does not load is an error.
func (s *Server) loadCertificate() error {
	s.certMu.Lock()
	defer s.certMu.Unlock()
	dir := s.cfg.CertDir
	certPEM, certErr := os.ReadFile(filepath.Join(dir, certFile))
	keyPEM, keyErr := os.ReadFile(filepath.Join(dir, keyFile))
	if errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist) {
		return s.createCertificate("created")
	}
	if certErr == nil && keyErr == nil {
		if c, err := parsePair(certPEM, keyPEM); err == nil {
			s.cert.Store(c)
			s.checkRenewal()
			return nil
		}
	}
	// The pair does not load. Re-create it only if it is ours (or the
	// certificate is missing or empty); never replace a user's.
	if certErr != nil || len(bytes.TrimSpace(certPEM)) == 0 || pemIsSelfSigned(certPEM) {
		s.log.Warn("the web UI certificate could not be loaded and was created again; its fingerprint changed")
		return s.createCertificate("created again")
	}
	if keyErr != nil {
		return fmt.Errorf("web: the web UI certificate's key %s cannot be read: %w", filepath.Join(dir, keyFile), keyErr)
	}
	return fmt.Errorf("web: the web UI certificate in %s does not load with its key (tls-cert.pem, tls-key.pem); fix or remove both files", dir)
}

// parsePair loads a PEM certificate and key.
func parsePair(certPEM, keyPEM []byte) (*certificate, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	pair.Leaf = leaf
	return &certificate{pair: pair, leaf: leaf, fingerprint: Fingerprint(leaf.Raw), selfSigned: isSelfSigned(leaf)}, nil
}

// pemIsSelfSigned reports whether the first certificate in a PEM file was
// made by bwf.
func pemIsSelfSigned(certPEM []byte) bool {
	b, _ := pem.Decode(certPEM)
	if b == nil || b.Type != "CERTIFICATE" {
		return false
	}
	c, err := x509.ParseCertificate(b.Bytes)
	return err == nil && isSelfSigned(c)
}

// checkRenewal renews a bwf-made certificate that ends within 30 days and
// warns about an expired user certificate. The caller holds certMu.
func (s *Server) checkRenewal() {
	c := s.cert.Load()
	now := s.now()
	if c.selfSigned {
		if c.leaf.NotAfter.Sub(now) < renewBefore {
			if err := s.createCertificate("renewed"); err != nil {
				s.log.Error("web UI: cannot renew the certificate", "err", err)
			}
		}
		return
	}
	if now.After(c.leaf.NotAfter) {
		s.log.Warn("web UI: your own certificate has expired; browsers will warn about it until you replace it",
			"not_after", c.leaf.NotAfter.UTC().Format(time.RFC3339))
	}
}

// renewLoop checks the certificate every 24 hours until ctx ends.
func (s *Server) renewLoop(ctx context.Context) {
	for sleepCtx(ctx, renewalInterval) {
		s.certMu.Lock()
		s.checkRenewal()
		s.certMu.Unlock()
	}
}

// createCertificate makes a new key and self-signed certificate, writes
// them (key first) and serves them. what is "created", "created again" or
// "renewed", for the log and the event. The caller holds certMu.
func (s *Server) createCertificate(what string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("web: certificate key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return fmt.Errorf("web: certificate serial: %w", err)
	}
	now := s.now()
	name := pkix.Name{CommonName: "bwf web UI", Organization: []string{selfSignedOrg}}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               name,
		Issuer:                name,
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
	}
	tmpl.DNSNames = s.certNames()
	tmpl.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	for _, ip := range interfaceAddrs() {
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("web: create certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("web: encode certificate key: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.MkdirAll(s.cfg.CertDir, 0o700); err != nil {
		return fmt.Errorf("web: create %s: %w", s.cfg.CertDir, err)
	}
	_ = os.Chmod(s.cfg.CertDir, 0o700)
	if err := writeFileAtomic(filepath.Join(s.cfg.CertDir, keyFile), keyPEM); err != nil {
		return fmt.Errorf("web: write the certificate key: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(s.cfg.CertDir, certFile), certPEM); err != nil {
		return fmt.Errorf("web: write the certificate: %w", err)
	}
	c, err := parsePair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("web: load the new certificate: %w", err)
	}
	s.cert.Store(c)
	s.log.Info("web UI certificate "+what, "cert_sha256", c.fingerprint)
	s.event("The web UI certificate was " + what + "; its fingerprint is " + c.fingerprint + ".")
	return nil
}

// certNames are the certificate's DNS names: localhost, the host name and
// <host name>.local (and the first label's .local), and the allowed hosts.
func (s *Server) certNames() []string {
	names := []string{"localhost"}
	add := func(n string) {
		if n == "" {
			return
		}
		for _, have := range names {
			if have == n {
				return
			}
		}
		names = append(names, n)
	}
	if s.hostname != "" {
		add(s.hostname)
		add(s.hostname + ".local")
		if first, _, ok := strings.Cut(s.hostname, "."); ok {
			add(first + ".local")
		}
	}
	if s.cfg.AllowedHosts != nil {
		for _, h := range s.cfg.AllowedHosts() {
			add(h)
		}
	}
	return names
}

// writeFileAtomic writes data to a temporary file in the same directory
// (mode 0600), syncs it and renames it over path.
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// ---- One port for TLS and the plain-HTTP redirect

// protoListener accepts connections from ln, at most maxConns open at a
// time, and peeks at each one's first byte in its own goroutine (so a
// slow client never holds up the others): a TLS handshake record (0x16)
// goes to the TLS server through Accept; anything else is answered as one
// plain HTTP/1.x request with a redirect to https and closed.
type protoListener struct {
	ln    net.Listener
	s     *Server
	conns chan net.Conn
	// plainConns: loopback connections without TLS, for the local
	// plain-HTTP server (Server.localPlain).
	plainConns chan net.Conn
	sem        chan struct{}
	done       chan struct{}
	once       sync.Once
	errMu      sync.Mutex
	err        error

	perMu     sync.Mutex
	perSource map[string]int // open connections by sourceKey
}

func newProtoListener(ln net.Listener, s *Server) *protoListener {
	p := &protoListener{
		ln:         ln,
		s:          s,
		conns:      make(chan net.Conn),
		plainConns: make(chan net.Conn),
		sem:        make(chan struct{}, maxConns),
		done:       make(chan struct{}),

		perSource: map[string]int{},
	}
	go p.acceptLoop()
	return p
}

func (p *protoListener) acceptLoop() {
	for {
		select {
		case p.sem <- struct{}{}:
		case <-p.done:
			return
		}
		c, err := p.ln.Accept()
		if err != nil {
			<-p.sem
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			p.errMu.Lock()
			p.err = err
			p.errMu.Unlock()
			p.Close()
			return
		}
		src := sourceKey(c.RemoteAddr().String())
		if !p.admit(src) {
			// Over its source's limit: closed at once, its slot freed.
			c.Close()
			<-p.sem
			continue
		}
		go p.classify(&countedConn{Conn: c, release: func() {
			p.leave(src)
			<-p.sem
		}})
	}
}

// admit counts a new connection of src, unless src has maxConnsPerSource
// open already.
func (p *protoListener) admit(src string) bool {
	p.perMu.Lock()
	defer p.perMu.Unlock()
	if p.perSource[src] >= maxConnsPerSource {
		return false
	}
	p.perSource[src]++
	return true
}

// leave uncounts a closed connection of src.
func (p *protoListener) leave(src string) {
	p.perMu.Lock()
	defer p.perMu.Unlock()
	if p.perSource[src]--; p.perSource[src] <= 0 {
		delete(p.perSource, src)
	}
}

// classify peeks at the first byte of c. Over plain HTTP (contracts
// §25.1.1) every connection goes to the HTTP server unsniffed.
func (p *protoListener) classify(c *countedConn) {
	if p.s.plain {
		select {
		case p.conns <- c:
		case <-p.done:
			c.Close()
		}
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(peekTimeout))
	br := bufio.NewReader(c)
	first, err := br.Peek(1)
	if err != nil {
		c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	pc := &peekedConn{Conn: c, r: br}
	if first[0] == 0x16 {
		select {
		case p.conns <- pc:
		case <-p.done:
			pc.Close()
		}
		return
	}
	if p.s.localPlain && loopbackConn(c) {
		select {
		case p.plainConns <- pc:
		case <-p.done:
			pc.Close()
		}
		return
	}
	p.s.servePlainHTTP(pc)
	pc.Close()
}

func (p *protoListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		p.errMu.Lock()
		defer p.errMu.Unlock()
		if p.err != nil {
			return nil, p.err
		}
		return nil, net.ErrClosed
	}
}

// local is the listener of the loopback plain-HTTP connections.
func (p *protoListener) local() net.Listener { return localListener{p} }

type localListener struct{ p *protoListener }

func (l localListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.p.plainConns:
		return c, nil
	case <-l.p.done:
		return nil, net.ErrClosed
	}
}
func (l localListener) Close() error   { return l.p.Close() }
func (l localListener) Addr() net.Addr { return l.p.ln.Addr() }

// loopbackConn reports whether both ends of c are loopback TCP addresses
// (IPv4-mapped addresses unmapped). Anything else counts as the network.
func loopbackConn(c net.Conn) bool {
	lo := func(a net.Addr) bool {
		t, ok := a.(*net.TCPAddr)
		if !ok {
			return false
		}
		ip, ok := netip.AddrFromSlice(t.IP)
		return ok && t.Zone == "" && ip.Unmap().IsLoopback()
	}
	return lo(c.LocalAddr()) && lo(c.RemoteAddr())
}

// localPlainHandler serves the local plain-HTTP connections: a Let's
// Encrypt HTTP-01 validation first (as servePlainHTTP), then the pages
// for a Host of localhost or a loopback IP literal; any other Host (a
// reverse proxy or port forwarder on this computer passing a name) is
// redirected to https as before, or refused.
func (s *Server) localPlainHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if resp, ok := s.acmeHTTPChallenge(r); ok {
			for k, v := range resp.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(resp.StatusCode)
			if resp.Body != nil {
				_, _ = io.Copy(w, resp.Body)
			}
			return
		}
		if _, ok := s.hostAllowed(r.Host, true); ok {
			s.handler.ServeHTTP(w, r)
			return
		}
		setSecurityHeaders(w.Header())
		w.Header().Set("Cache-Control", "no-store")
		host, ok := s.hostAllowed(r.Host, false)
		if ok && validHostHeader(r.Host) {
			w.Header().Set("Location", "https://"+r.Host+"/")
			w.WriteHeader(http.StatusFound)
			return
		}
		var buf bytes.Buffer
		_ = s.standalone.ExecuteTemplate(&buf, "host_refused.html", hostRefusedData{Host: host})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusMisdirectedRequest)
		_, _ = w.Write(buf.Bytes())
	})
}

func (p *protoListener) Close() error {
	var err error
	p.once.Do(func() {
		close(p.done)
		err = p.ln.Close()
	})
	return err
}

func (p *protoListener) Addr() net.Addr { return p.ln.Addr() }

// countedConn frees its listener slot once, when closed.
type countedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *countedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// peekedConn reads first from the buffered reader that holds the peeked
// byte.
type peekedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// servePlainHTTP answers one plain HTTP request on the TLS port: an
// HTTP-01 validation for the Let's Encrypt name while that challenge is
// chosen (acme.go, contracts §21.12.1); otherwise 302 to
// https://<Host as received>/ when the Host passes the allow-list, else
// 421 (contracts §20.2). Nothing else is served over plain HTTP.
func (s *Server) servePlainHTTP(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(peekTimeout))
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(c, 8<<10)))
	if err != nil {
		return
	}
	if resp, ok := s.acmeHTTPChallenge(req); ok {
		_ = resp.Write(c)
		return
	}
	resp := &http.Response{
		ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{},
		Close:  true,
	}
	setSecurityHeaders(resp.Header)
	resp.Header.Set("Cache-Control", "no-store")
	resp.Header.Set("Connection", "close")
	host, ok := s.hostAllowed(req.Host, false)
	if ok && validHostHeader(req.Host) {
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", "https://"+req.Host+"/")
		resp.ContentLength = 0
		resp.Body = http.NoBody
	} else {
		var buf bytes.Buffer
		_ = s.standalone.ExecuteTemplate(&buf, "host_refused.html", hostRefusedData{Host: host})
		resp.StatusCode = http.StatusMisdirectedRequest
		resp.Header.Set("Content-Type", "text/html; charset=utf-8")
		resp.ContentLength = int64(buf.Len())
		resp.Body = io.NopCloser(&buf)
	}
	_ = resp.Write(c)
}

// validHostHeader accepts a Host of a name or IP literal and an optional
// numeric port, so that it can be echoed into a Location header.
func validHostHeader(h string) bool {
	if h == "" || len(h) > 300 {
		return false
	}
	for _, c := range []byte(h) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '-' || c == ':' || c == '[' || c == ']' || c == '%') {
			return false
		}
	}
	return true
}
