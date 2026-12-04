package alert

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
)

// SMTPTimeout bounds one whole SMTP session (connect, TLS, AUTH, send).
const SMTPTimeout = 30 * time.Second

// SMTP delivers notifications by email (contracts §18.5).
//
// Transport security is not optional: with ImplicitTLS (port 465) the
// connection is TLS from the start; otherwise the server must offer STARTTLS, or
// nothing is sent. Insecure (no TLS at all) exists for tests with a local
// fake server and is refused unless Host is a loopback address.
type SMTP struct {
	Host     string
	Port     int // 0 means 587
	Username string
	Password string // a secret: never logged or put into an error
	From     string
	To       []string
	Insecure bool
	// ImplicitTLS: TLS from the first byte (the daemon sets it for port
	// 465) instead of STARTTLS.
	ImplicitTLS bool

	// RootCAs, if set, replaces the system roots (tests).
	RootCAs *x509.CertPool
	// HelloName is the EHLO name; "" means the host name, or "localhost".
	HelloName string
	// Timeout bounds the session; 0 means SMTPTimeout.
	Timeout time.Duration
}

// IsLoopbackHost reports whether host names this machine: "localhost",
// an address in 127.0.0.0/8, or ::1.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && ip.IsLoopback()
}

// ParseRecipients parses a comma-separated list of addresses into their
// bare forms ("bob@example.org").
func ParseRecipients(s string) ([]string, error) {
	list, err := mail.ParseAddressList(s)
	if err != nil || len(list) == 0 {
		return nil, errors.New("not a list of email addresses")
	}
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.Address)
	}
	return out, nil
}

// ParseSender parses one address into its bare form.
func ParseSender(s string) (string, error) {
	a, err := mail.ParseAddress(s)
	if err != nil {
		return "", errors.New("not an email address")
	}
	return a.Address, nil
}

func (s SMTP) port() int {
	if s.Port == 0 {
		return 587
	}
	return s.Port
}

// Target is how this destination is shown to the user:
// "smtp.example.org:587 → bob@example.org".
func (s SMTP) Target() string {
	return net.JoinHostPort(s.Host, strconv.Itoa(s.port())) + " → " + strings.Join(s.To, ", ")
}

// Send mails n to every recipient in one SMTP session.
func (s SMTP) Send(ctx context.Context, n Notification) error {
	if err := s.send(ctx, n); err != nil {
		return fmt.Errorf("email via %s: %w", net.JoinHostPort(s.Host, strconv.Itoa(s.port())), err)
	}
	return nil
}

func (s SMTP) send(ctx context.Context, n Notification) error {
	if s.Host == "" || s.From == "" || len(s.To) == 0 {
		return errors.New("email is not configured (host, from and to are needed)")
	}
	if s.Insecure && !IsLoopbackHost(s.Host) {
		return errors.New("insecure (unencrypted) SMTP is only allowed to this machine")
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = SMTPTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.port()))
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	// One deadline for the whole session: net/smtp itself has none.
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.Close() }) // cancellation
	defer stop()

	tlsConf := &tls.Config{ServerName: strings.Trim(s.Host, "[]"), RootCAs: s.RootCAs, MinVersion: tls.VersionTLS12}
	implicitTLS := s.ImplicitTLS && !s.Insecure
	if implicitTLS {
		tc := tls.Client(conn, tlsConf)
		if err := tc.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("TLS: %w", err)
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, strings.Trim(s.Host, "[]"))
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello(s.helloName()); err != nil {
		return err
	}
	if !implicitTLS && !s.Insecure {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS; bwf does not send mail unencrypted")
		}
		if err := c.StartTLS(tlsConf); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if s.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("the server does not offer AUTH, but a username is set")
		}
		// PlainAuth itself refuses to send the password over a connection
		// without TLS, except to localhost.
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, strings.Trim(s.Host, "[]"))); err != nil {
			return fmt.Errorf("authentication failed: %w", scrub(err, s.Password))
		}
	}
	if err := c.Mail(s.From); err != nil {
		return err
	}
	for _, to := range s.To {
		if err := c.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	msg, err := s.message(n)
	if err != nil {
		w.Close()
		return err
	}
	if _, err := w.Write(msg); err != nil {
		w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// helloName returns the EHLO name.
func (s SMTP) helloName() string {
	if s.HelloName != "" {
		return s.HelloName
	}
	if h, err := os.Hostname(); err == nil && validHostname(h) {
		return h
	}
	return "localhost"
}

// validHostname accepts letters, digits, '-' and '.', 1 to 253 bytes.
func validHostname(h string) bool {
	if len(h) < 1 || len(h) > 253 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// message builds the RFC 5322 message: headers, then the body as
// quoted-printable UTF-8 text.
func (s SMTP) message(n Notification) ([]byte, error) {
	var b strings.Builder
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	header := func(k, v string) { b.WriteString(k + ": " + stripControl(v) + "\r\n") }
	header("From", s.From)
	header("To", strings.Join(s.To, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", n.Subject()))
	header("Date", n.Time.Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(rnd[:])+"."+n.ID+"@bwf.invalid>")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&lineWriter{&b})
	if _, err := qp.Write([]byte(n.Body())); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

// lineWriter turns bare "\n" into "\r\n" (quotedprintable keeps the body's
// own line breaks).
type lineWriter struct{ b *strings.Builder }

func (w *lineWriter) Write(p []byte) (int, error) {
	for _, c := range p {
		if c == '\n' {
			w.b.WriteString("\r\n")
		} else if c != '\r' {
			w.b.WriteByte(c)
		}
	}
	return len(p), nil
}

// scrub replaces any copy of secret in err's text (a server could echo
// what it received).
func scrub(err error, secret string) error {
	if err == nil || secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "(secret)"))
}
