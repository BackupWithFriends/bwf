package alert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testCert makes a self-signed certificate for 127.0.0.1 and localhost and
// a pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "bwf test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// fakeSMTP is a minimal SMTP server: EHLO, STARTTLS (if it has a
// certificate), AUTH PLAIN, MAIL, RCPT, DATA, QUIT.
type fakeSMTP struct {
	addr     string
	tls      *tls.Config // STARTTLS offered when set
	implicit bool        // TLS from the first byte (port 465 style)
	password string      // AUTH PLAIN accepted only with this password

	mu    sync.Mutex
	mails []fakeMail
	log   []string // commands seen, with AUTH arguments removed
}

type fakeMail struct {
	from   string
	to     []string
	data   string
	tls    bool
	authed string
}

func newFakeSMTP(t *testing.T, f *fakeSMTP) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addr = ln.Addr().String()
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTP) port(t *testing.T) int { return portOf(t, f.addr) }

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	isTLS := false
	if f.implicit {
		tc := tls.Server(c, f.tls)
		if tc.Handshake() != nil {
			return
		}
		c, isTLS = tc, true
	}
	tp := textproto.NewConn(c)
	tp.PrintfLine("220 fake ESMTP")
	var m fakeMail
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		up := strings.ToUpper(line)
		f.mu.Lock()
		if strings.HasPrefix(up, "AUTH") {
			f.log = append(f.log, "AUTH")
		} else {
			f.log = append(f.log, line)
		}
		f.mu.Unlock()
		switch {
		case strings.HasPrefix(up, "EHLO"):
			tp.PrintfLine("250-fake")
			if f.tls != nil && !isTLS {
				tp.PrintfLine("250-STARTTLS")
			}
			tp.PrintfLine("250 AUTH PLAIN")
		case up == "STARTTLS":
			tp.PrintfLine("220 go ahead")
			tc := tls.Server(c, f.tls)
			if tc.Handshake() != nil {
				return
			}
			c, isTLS = tc, true
			tp = textproto.NewConn(c)
		case strings.HasPrefix(up, "AUTH PLAIN"):
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len("AUTH PLAIN"):]))
			parts := strings.Split(string(raw), "\x00")
			if len(parts) == 3 && parts[2] == f.password {
				m.authed = parts[1]
				tp.PrintfLine("235 ok")
			} else {
				tp.PrintfLine("535 bad credentials")
			}
		case strings.HasPrefix(up, "MAIL FROM:"):
			m.from = strings.Trim(line[len("MAIL FROM:"):], " <>")
			m.tls = isTLS
			tp.PrintfLine("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			m.to = append(m.to, strings.Trim(line[len("RCPT TO:"):], " <>"))
			tp.PrintfLine("250 ok")
		case up == "DATA":
			tp.PrintfLine("354 go")
			d, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			m.data = string(d)
			f.mu.Lock()
			f.mails = append(f.mails, m)
			f.mu.Unlock()
			m = fakeMail{authed: m.authed}
			tp.PrintfLine("250 queued")
		case up == "QUIT":
			tp.PrintfLine("221 bye")
			return
		default:
			tp.PrintfLine("250 ok")
		}
	}
}

func (f *fakeSMTP) got() []fakeMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMail(nil), f.mails...)
}

func testNote() Notification {
	n := Notification{ID: "0123", Box: "Alice's NAS", Partner: "Bob's Pi", Condition: QuotaTheirData,
		Repository: "default", State: Started, Since: t0, Time: t0, Message: "Bob's Pi uses 95% — of its quota."}
	n.Fill()
	return n
}

// TestSMTPStartTLS: STARTTLS with a trusted certificate, AUTH PLAIN, one
// message to two recipients, UTF-8 body.
func TestSMTPStartTLS(t *testing.T) {
	cert, pool := testCert(t)
	f := newFakeSMTP(t, &fakeSMTP{tls: &tls.Config{Certificates: []tls.Certificate{cert}}, password: "pw-SECRET"})
	s := SMTP{Host: "127.0.0.1", Port: f.port(t), Username: "bwf", Password: "pw-SECRET",
		From: "bwf@example.org", To: []string{"bob@example.org", "carol@example.org"}, RootCAs: pool}
	if err := s.Send(context.Background(), testNote()); err != nil {
		t.Fatal(err)
	}
	ms := f.got()
	if len(ms) != 1 {
		t.Fatalf("%d mails", len(ms))
	}
	m := ms[0]
	if !m.tls || m.authed != "bwf" || m.from != "bwf@example.org" || len(m.to) != 2 {
		t.Fatalf("mail %+v", m)
	}
	for _, want := range []string{"Subject: [bwf] Alice's NAS: Bob's Pi quota_their_data (default) started",
		"Content-Type: text/plain; charset=utf-8", "Bob's Pi uses 95% =E2=80=94 of its quota."} {
		if !strings.Contains(m.data, want) {
			t.Errorf("message lacks %q:\n%s", want, m.data)
		}
	}
	if strings.Contains(m.data, "pw-SECRET") {
		t.Error("the password is in the message")
	}
}

// TestSMTPImplicitTLS: port 465 style, TLS from the first byte. Plain
// SMTP to such a port gets no greeting and fails.
func TestSMTPImplicitTLS(t *testing.T) {
	cert, pool := testCert(t)
	f := newFakeSMTP(t, &fakeSMTP{tls: &tls.Config{Certificates: []tls.Certificate{cert}}, implicit: true})
	s := SMTP{Host: "127.0.0.1", Port: f.port(t), From: "a@example.org", To: []string{"b@example.org"},
		RootCAs: pool, Timeout: time.Second}
	if err := s.Send(context.Background(), testNote()); err == nil {
		t.Fatal("plain SMTP to a TLS port succeeded")
	}
	s.ImplicitTLS = true
	if err := s.Send(context.Background(), testNote()); err != nil {
		t.Fatal(err)
	}
	if ms := f.got(); len(ms) != 1 || !ms[0].tls {
		t.Fatalf("mails %+v", ms)
	}
}

// TestSMTPRequiresStartTLS: a server without STARTTLS gets nothing, not
// even the password.
func TestSMTPRequiresStartTLS(t *testing.T) {
	f := newFakeSMTP(t, &fakeSMTP{password: "pw"})
	s := SMTP{Host: "127.0.0.1", Port: f.port(t), Username: "bwf", Password: "pw",
		From: "a@example.org", To: []string{"b@example.org"}}
	err := s.Send(context.Background(), testNote())
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v", err)
	}
	if len(f.got()) != 0 {
		t.Fatal("mail sent without TLS")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.log {
		if strings.HasPrefix(strings.ToUpper(l), "AUTH") || strings.HasPrefix(strings.ToUpper(l), "MAIL") {
			t.Fatalf("sent %q before TLS", l)
		}
	}
}

// TestSMTPUntrustedCertificate: STARTTLS with a certificate not in the
// roots fails.
func TestSMTPUntrustedCertificate(t *testing.T) {
	cert, _ := testCert(t)
	f := newFakeSMTP(t, &fakeSMTP{tls: &tls.Config{Certificates: []tls.Certificate{cert}}})
	s := SMTP{Host: "127.0.0.1", Port: f.port(t), From: "a@example.org", To: []string{"b@example.org"}}
	if err := s.Send(context.Background(), testNote()); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v", err)
	}
}

// TestSMTPInsecureLoopbackOnly: plain SMTP (for local tests) works to
// 127.0.0.1 and is refused for any other host.
func TestSMTPInsecureLoopbackOnly(t *testing.T) {
	f := newFakeSMTP(t, &fakeSMTP{password: "pw-SECRET"})
	s := SMTP{Host: "127.0.0.1", Port: f.port(t), Username: "bwf", Password: "pw-SECRET",
		From: "a@example.org", To: []string{"b@example.org"}, Insecure: true}
	if err := s.Send(context.Background(), testNote()); err != nil {
		t.Fatal(err)
	}
	if ms := f.got(); len(ms) != 1 || ms[0].authed != "bwf" || ms[0].tls {
		t.Fatalf("mails %+v", ms)
	}
	s.Host = "192.0.2.1"
	if err := s.Send(context.Background(), testNote()); err == nil || !strings.Contains(err.Error(), "only allowed to this machine") {
		t.Fatalf("insecure to a remote host: %v", err)
	}
	for _, h := range []string{"localhost", "127.0.0.2", "::1", "[::1]"} {
		if !IsLoopbackHost(h) {
			t.Errorf("%s is loopback", h)
		}
	}
	for _, h := range []string{"192.168.1.1", "smtp.example.org", "localhost.example.org"} {
		if IsLoopbackHost(h) {
			t.Errorf("%s is not loopback", h)
		}
	}
}

// TestSMTPBadPasswordNotEchoed: a rejected login reports the server's
// answer without the password.
func TestSMTPBadPasswordNotEchoed(t *testing.T) {
	f := newFakeSMTP(t, &fakeSMTP{password: "right"})
	s := SMTP{Host: "127.0.0.1", Port: f.port(t), Username: "bwf", Password: "wrong-SECRET",
		From: "a@example.org", To: []string{"b@example.org"}, Insecure: true}
	err := s.Send(context.Background(), testNote())
	if err == nil || !strings.Contains(err.Error(), "535") || strings.Contains(err.Error(), "wrong-SECRET") {
		t.Fatalf("err = %v", err)
	}
}

// TestSMTPTimeout: a server that never greets is given up on.
func TestSMTPTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	s := SMTP{Host: "127.0.0.1", Port: portOf(t, ln.Addr().String()), From: "a@example.org", To: []string{"b@example.org"}, Timeout: 300 * time.Millisecond}
	start := time.Now()
	if err := s.Send(context.Background(), testNote()); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestParseAddresses(t *testing.T) {
	if to, err := ParseRecipients("Bob <bob@example.org>, carol@example.org"); err != nil || len(to) != 2 || to[0] != "bob@example.org" {
		t.Fatalf("%v %v", to, err)
	}
	if _, err := ParseRecipients("not an address"); err == nil {
		t.Fatal("accepted")
	}
	if a, err := ParseSender("bwf <bwf@example.org>"); err != nil || a != "bwf@example.org" {
		t.Fatalf("%v %v", a, err)
	}
}
