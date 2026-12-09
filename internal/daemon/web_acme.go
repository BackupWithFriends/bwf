package daemon

import (
	"crypto/tls"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/web"
)

// Let's Encrypt for the web UI (contracts §21.12): the daemon resolves the
// setting (bwfd flags and variables over settings.web.acme), checks and
// stores changes from PUT /v1/settings, hands the result to the running
// web UI, and adds the box warning web_certificate.

// WebACMEOverride are the Let's Encrypt fields set by bwfd flags or
// variables for this run (contracts §21.12.5). nil fields leave the stored
// setting in force. They never change state.json.
type WebACMEOverride struct {
	// Domain: --web-acme / BWF_WEB_ACME; "" (from "off") turns it off for
	// this run. Giving a name accepts the certificate authority's terms.
	Domain *string
	// Email: --web-acme-email / BWF_WEB_ACME_EMAIL.
	Email *string
	// Challenge: --web-acme-challenge / BWF_WEB_ACME_CHALLENGE.
	Challenge *string
}

// Normalize checks and normalizes the override (cmd/bwfd calls it before
// New): the name lowercase without a trailing dot ("off" is ""), the
// address trimmed, the challenge one of the two (empty: tls-alpn-01).
func (o *WebACMEOverride) Normalize() error {
	if o.Domain != nil {
		v := strings.TrimSpace(*o.Domain)
		name := ""
		if v != "off" {
			n, err := state.NormalizeACMEDomain(v)
			if err != nil {
				return err
			}
			if n == "" {
				return errors.New("Let's Encrypt name: use a public DNS name, or off")
			}
			name = n
		}
		o.Domain = &name
	}
	if o.Email != nil {
		v := strings.TrimSpace(*o.Email)
		if err := state.CheckACMEEmail(v); err != nil {
			return err
		}
		o.Email = &v
	}
	if o.Challenge != nil {
		v := strings.TrimSpace(*o.Challenge)
		if v == "" {
			v = state.ACMEChallengeTLSALPN
		}
		if err := state.CheckACMEChallenge(v); err != nil {
			return err
		}
		o.Challenge = &v
	}
	return nil
}

// CheckACMEDirectoryURL checks an ACME directory URL (cmd/bwfd's test
// hook): an https URL without user information.
func CheckACMEDirectoryURL(s string) error { return state.CheckACMEDirectoryURL(s) }

// fields names the overridden fields, as localapi.ACMESettings.Overridden.
func (o WebACMEOverride) fields() []string {
	var out []string
	if o.Domain != nil {
		out = append(out, "domain")
	}
	if o.Email != nil {
		out = append(out, "email")
	}
	if o.Challenge != nil {
		out = append(out, "challenge")
	}
	return out
}

// webACME resolves the Let's Encrypt setting in force: the stored one,
// with the fields of Config.WebACMEOverride and the test directory in its
// place.
func (d *Daemon) webACME(st *state.State) web.ACMEConfig {
	a := st.Settings.Web.ACME
	c := web.ACMEConfig{Domain: a.Domain, Email: a.Email, Challenge: a.Challenge,
		DirectoryURL: a.DirectoryURL, TermsAccepted: !a.TermsAcceptedAt.IsZero()}
	o := d.cfg.WebACMEOverride
	if o.Domain != nil {
		c.Domain = *o.Domain
		// The flag's help text says that giving a name accepts the terms.
		c.TermsAccepted = c.Domain != ""
	}
	if o.Email != nil {
		c.Email = *o.Email
	}
	if o.Challenge != nil {
		c.Challenge = *o.Challenge
	}
	if d.cfg.ACMEDirectoryURL != "" {
		c.DirectoryURL = d.cfg.ACMEDirectoryURL
	}
	return c
}

// webACMEHTTPClient is web.Config.ACMEHTTPClient: nil in production, or a
// client trusting Config.ACMERoots (a test's fake directory).
func (d *Daemon) webACMEHTTPClient() *http.Client {
	if d.cfg.ACMERoots == nil {
		return nil
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: d.cfg.ACMERoots, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: t}
}

// acmeSettingsOf is the GET form of settings.web.acme: the stored values,
// with the overridden fields shown as they are in force for this run.
func (d *Daemon) acmeSettingsOf(st *state.State) *localapi.ACMESettings {
	a := st.Settings.Web.ACME
	out := &localapi.ACMESettings{
		Domain: &a.Domain, Email: &a.Email, DirectoryURL: &a.DirectoryURL,
		TermsAcceptedAt: a.TermsAcceptedAt,
	}
	ch := a.ChallengeOrDefault()
	out.Challenge = &ch
	o := d.cfg.WebACMEOverride
	if o.Domain != nil {
		v := *o.Domain
		out.Domain = &v
	}
	if o.Email != nil {
		v := *o.Email
		out.Email = &v
	}
	if o.Challenge != nil {
		v := *o.Challenge
		if v == "" {
			v = state.ACMEChallengeTLSALPN
		}
		out.Challenge = &v
	}
	out.Overridden = o.fields()
	return out
}

// acmeChange is a checked change of settings.web.acme.
type acmeChange struct {
	domain, email, challenge, directory *string
	acceptTerms                         bool
}

// checkACMESettings validates the Let's Encrypt part of PUT /v1/settings
// before anything changes (contracts §21.12.5). nil: no change.
func checkACMESettings(a *localapi.ACMESettings, cur state.ACMESettings) (*acmeChange, error) {
	if a == nil {
		return nil, nil
	}
	if !a.TermsAcceptedAt.IsZero() || len(a.Overridden) > 0 {
		return nil, badRequest("terms_accepted_at and overridden cannot be set; use accept_terms")
	}
	ch := &acmeChange{acceptTerms: a.AcceptTerms != nil && *a.AcceptTerms}
	next := cur
	if a.Domain != nil {
		n, err := state.NormalizeACMEDomain(*a.Domain)
		if err != nil {
			return nil, badRequest(err.Error())
		}
		ch.domain, next.Domain = &n, n
	}
	if a.Email != nil {
		v := strings.TrimSpace(*a.Email)
		if err := state.CheckACMEEmail(v); err != nil {
			return nil, badRequest(err.Error())
		}
		ch.email = &v
	}
	if a.Challenge != nil {
		v := strings.TrimSpace(*a.Challenge)
		if v == "" {
			v = state.ACMEChallengeTLSALPN
		}
		if err := state.CheckACMEChallenge(v); err != nil {
			return nil, badRequest(err.Error())
		}
		ch.challenge = &v
	}
	if a.DirectoryURL != nil {
		v := strings.TrimSpace(*a.DirectoryURL)
		if err := state.CheckACMEDirectoryURL(v); err != nil {
			return nil, badRequest(err.Error())
		}
		ch.directory = &v
	}
	if next.Domain != "" && next.TermsAcceptedAt.IsZero() && !ch.acceptTerms {
		return nil, badRequest("accept_terms: the certificate authority's subscriber agreement must be accepted")
	}
	return ch, nil
}

// apply changes s (inside the store update) and reports whether anything
// changed.
func (ch *acmeChange) apply(a *state.ACMESettings, now time.Time) bool {
	before := *a
	if ch.domain != nil {
		a.Domain = *ch.domain
	}
	if ch.email != nil {
		a.Email = *ch.email
	}
	if ch.challenge != nil {
		a.Challenge = *ch.challenge
	}
	if ch.directory != nil {
		a.DirectoryURL = *ch.directory
	}
	if ch.acceptTerms && a.TermsAcceptedAt.IsZero() {
		a.TermsAcceptedAt = now.UTC().Truncate(time.Second)
	}
	return *a != before
}

// acmeChanged logs and records a changed setting and hands the setting in
// force to the running web UI.
func (d *Daemon) acmeChanged() {
	st := d.store.Get()
	a := st.Settings.Web.ACME
	if a.Domain == "" {
		d.log.Info("web UI: Let's Encrypt turned off")
		d.event(evWeb, "", "", "Let's Encrypt for the web UI was turned off; the web UI uses its self-signed certificate.")
	} else {
		dir := a.DirectoryURL
		if dir == "" {
			dir = web.LetsEncryptDirectory
		}
		d.log.Info("web UI: Let's Encrypt setting changed", "domain", a.Domain, "challenge", a.ChallengeOrDefault(), "directory", dir)
		d.event(evWeb, "", "", "Let's Encrypt for the web UI: name %s, challenge %s, certificate authority %s.", a.Domain, a.ChallengeOrDefault(), dir)
	}
	if len(d.cfg.WebACMEOverride.fields()) > 0 {
		d.log.Info("web UI: a bwfd flag or variable sets part of the Let's Encrypt setting for this run; the stored change applies after it is removed")
	}
	if srv := d.webServer(); srv != nil {
		srv.SetACME(d.webACME(st))
	}
}

// webCertificateWarning is the box warning web_certificate, if any.
func (d *Daemon) webCertificateWarning() []localapi.Warning {
	srv := d.webServer()
	if srv == nil {
		return nil
	}
	if msg := srv.ACMEWarning(); msg != "" {
		return []localapi.Warning{{Code: localapi.WarnWebCertificate, Message: msg}}
	}
	return nil
}
