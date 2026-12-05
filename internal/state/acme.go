package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// The web UI's Let's Encrypt (ACME) setting (contracts §21.9, §21.12.5).
// It lives in settings.web.acme. Every field is optional with a zero
// default, so that a file without the "acme" object (schema v4) loads as
// "off".

// The two ACME challenges the web UI can answer (contracts §21.12.1).
const (
	// ACMEChallengeTLSALPN is answered by the web UI's own TLS listener
	// (public port 443 forwarded to the UI's port). The default.
	ACMEChallengeTLSALPN = "tls-alpn-01"
	// ACMEChallengeHTTP is answered on the plain-HTTP path of the UI's
	// port (public port 80 forwarded to it).
	ACMEChallengeHTTP = "http-01"
	// maxACMEDirectoryURL bounds settings.web.acme.directory_url.
	maxACMEDirectoryURL = 2048
	// maxACMEEmail bounds settings.web.acme.email.
	maxACMEEmail = 254
)

// ACMESettings is settings.web.acme. Domain "" means off (the self-signed
// certificate only). No field is a secret; the account and certificate
// keys live in <data>/web/acme, never in state.
type ACMESettings struct {
	// Domain is the public DNS name to get a certificate for, lowercase,
	// without a trailing dot; "" = off.
	Domain string
	// Email is an optional contact address given to the CA.
	Email string
	// Challenge is ACMEChallengeTLSALPN, ACMEChallengeHTTP, or "" (which
	// means ACMEChallengeTLSALPN).
	Challenge string
	// DirectoryURL is the ACME directory; "" means Let's Encrypt's
	// production directory.
	DirectoryURL string
	// TermsAcceptedAt is when the owner accepted the CA's subscriber
	// agreement; it must be set while Domain is set.
	TermsAcceptedAt time.Time
}

// On reports whether Let's Encrypt is configured.
func (a ACMESettings) On() bool { return a.Domain != "" }

// ChallengeOrDefault returns the challenge, ACMEChallengeTLSALPN for "".
func (a ACMESettings) ChallengeOrDefault() string {
	if a.Challenge == "" {
		return ACMEChallengeTLSALPN
	}
	return a.Challenge
}

// NormalizeACMEDomain checks a name for a Let's Encrypt certificate and
// returns it lowercase without a trailing dot: a DNS name by the allowed
// host rule (NormalizeWebHost) with at least two labels, not localhost and
// not under .local (a CA cannot reach either). "" is returned as "" (off).
func NormalizeACMEDomain(s string) (string, error) {
	if strings.TrimSpace(s) == "" {
		return "", nil
	}
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if _, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil {
		return "", fmt.Errorf("Let's Encrypt name %q is an IP address; it needs a public DNS name", h)
	}
	n, err := NormalizeWebHost(h)
	if err != nil {
		return "", fmt.Errorf("Let's Encrypt name %q is not a valid DNS name", h)
	}
	if n == "localhost" || strings.HasSuffix(n, ".localhost") {
		return "", fmt.Errorf("Let's Encrypt name %q is not a public name", n)
	}
	if n == "local" || strings.HasSuffix(n, ".local") {
		return "", fmt.Errorf("Let's Encrypt name %q is a local name (.local); it needs a public DNS name", n)
	}
	if !strings.Contains(n, ".") {
		return "", fmt.Errorf("Let's Encrypt name %q needs at least two labels, such as backup.example.org", n)
	}
	return n, nil
}

// CheckACMEEmail checks the contact address: "" or one plain address.
func CheckACMEEmail(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > maxACMEEmail {
		return errors.New("the Let's Encrypt contact address is too long")
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s {
		return errors.New("the Let's Encrypt contact address must be one plain address, such as you@example.org")
	}
	return nil
}

// CheckACMEChallenge checks the challenge: "", ACMEChallengeTLSALPN or
// ACMEChallengeHTTP.
func CheckACMEChallenge(s string) error {
	switch s {
	case "", ACMEChallengeTLSALPN, ACMEChallengeHTTP:
		return nil
	}
	return fmt.Errorf("the Let's Encrypt challenge must be %s or %s", ACMEChallengeTLSALPN, ACMEChallengeHTTP)
}

// CheckACMEDirectoryURL checks the directory URL: "" or an https URL of at
// most 2048 bytes with a host and without user information.
func CheckACMEDirectoryURL(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > maxACMEDirectoryURL {
		return errors.New("the ACME directory URL is longer than 2048 bytes")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("the ACME directory URL must be an https:// URL without a user name or password")
	}
	return nil
}

// validate checks settings.web.acme (contracts §21.9). The errors name
// values that are not secrets.
func (a ACMESettings) validate() error {
	if a.Domain != "" {
		n, err := NormalizeACMEDomain(a.Domain)
		if err != nil {
			return errors.New("state: settings.web.acme.domain: " + err.Error())
		}
		if n != a.Domain {
			return fmt.Errorf("state: settings.web.acme.domain: %q is not in normal form", a.Domain)
		}
		if a.TermsAcceptedAt.IsZero() {
			return errors.New("state: settings.web.acme: terms_accepted_at must be set while a domain is set")
		}
	}
	if err := CheckACMEEmail(a.Email); err != nil {
		return errors.New("state: settings.web.acme.email: " + err.Error())
	}
	if err := CheckACMEChallenge(a.Challenge); err != nil {
		return errors.New("state: settings.web.acme.challenge: " + err.Error())
	}
	if err := CheckACMEDirectoryURL(a.DirectoryURL); err != nil {
		return errors.New("state: settings.web.acme.directory_url: " + err.Error())
	}
	return nil
}

// ---- On disk

// diskACME is settings.web.acme (schema v5). terms_accepted_at is omitted
// while zero.
type diskACME struct {
	Domain          string      `json:"domain"`
	Email           string      `json:"email"`
	Challenge       string      `json:"challenge"`
	DirectoryURL    string      `json:"directory_url"`
	TermsAcceptedAt diskOptTime `json:"terms_accepted_at,omitzero"`
}

// diskOptTime is an optional RFC 3339 time in JSON: a bad value fails the
// decoding of the whole file, as the other times of the file do.
type diskOptTime struct{ t time.Time }

func (d diskOptTime) IsZero() bool { return d.t.IsZero() }

func (d diskOptTime) MarshalJSON() ([]byte, error) {
	return json.Marshal(formatOptTime(d.t))
}

func (d *diskOptTime) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("not an RFC 3339 time")
	}
	t, err := parseOptTime(s)
	if err != nil {
		return err
	}
	d.t = t
	return nil
}

func encodeACME(a ACMESettings) *diskACME {
	return &diskACME{
		Domain:          a.Domain,
		Email:           a.Email,
		Challenge:       a.Challenge,
		DirectoryURL:    a.DirectoryURL,
		TermsAcceptedAt: diskOptTime{a.TermsAcceptedAt},
	}
}

// decodeACME reads settings.web.acme; nil (a file without it, schema v4)
// is off.
func decodeACME(d *diskACME) ACMESettings {
	if d == nil {
		return ACMESettings{}
	}
	return ACMESettings{Domain: d.Domain, Email: d.Email, Challenge: d.Challenge,
		DirectoryURL: d.DirectoryURL, TermsAcceptedAt: d.TermsAcceptedAt.t}
}
