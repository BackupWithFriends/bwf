package localapi

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// M6 (contracts §20.11): the web UI's status and its socket-only
// operations. The web UI itself never calls these; they exist for bwf.

// WebStatus is the answer to GET /v1/web and POST /v1/web/password.
type WebStatus struct {
	// Enabled: the daemon serves the UI and listen is not "off".
	Enabled bool `json:"enabled"`
	// Listen is the resolved listen address, e.g. ":8420".
	Listen string `json:"listen"`
	// ListenSource is "flag", "env", "config", "state" or "default".
	ListenSource string `json:"listen_source"`
	// Addresses are where the UI listens now, e.g. "[::]:8420"; never
	// null, empty while not listening.
	Addresses []string `json:"addresses"`
	// URLs are suggestions: https://<address>:<port>/ per non-loopback
	// unicast interface address, then https://<host name>:<port>/ (in
	// plain HTTP, http://<loopback address>:<port>/); never null.
	URLs []string `json:"urls"`
	// Error says why the UI is not listening or not running.
	Error string `json:"error,omitempty"`
	// Scheme is "http" when the UI serves plain HTTP (a device on
	// loopback, contracts §25.1), else "https". Absent from an older
	// daemon, which always serves HTTPS.
	Scheme string `json:"scheme,omitempty"`
	// AllowRemote: a device's UI listens beyond loopback, which only
	// bwfd --web-allow-remote admits (§25.1.1). False when the flag is
	// given but the address is loopback (plain HTTP on this computer).
	AllowRemote bool `json:"allow_remote,omitempty"`
	// CertSHA256 is the certificate's fingerprint, "3A:7F:..." ("" in
	// plain HTTP).
	CertSHA256   string    `json:"cert_sha256,omitempty"`
	CertNotAfter time.Time `json:"cert_not_after,omitzero"`
	// CertSelfSigned: the certificate was made by bwf (renewed
	// automatically).
	CertSelfSigned bool `json:"cert_self_signed"`
	PasswordSet    bool `json:"password_set"`
	// SetupComplete: the first-run wizard is done (contracts §20.7).
	SetupComplete bool `json:"setup_complete"`
	// Sessions is the number of signed-in sessions now.
	Sessions int `json:"sessions"`
	// AllowedHosts is the effective allow-list of DNS names (contracts
	// §20.4); never null.
	AllowedHosts []string `json:"allowed_hosts"`
	// ACME is the Let's Encrypt part (contracts §21.12.4); nil while off.
	// The cert_* fields above stay those of the self-signed (or own)
	// certificate, which is still served for every other name.
	ACME *ACMEStatus `json:"acme,omitempty"`
}

// WarnWebCertificate is the box warning while Let's Encrypt is on and the
// web UI has no current certificate from it (contracts §21.12.4).
const WarnWebCertificate = "web_certificate"

// The states of ACMEStatus.State.
const (
	ACMEStateStarting      = "starting"
	ACMEStateObtaining     = "obtaining"
	ACMEStateOK            = "ok"
	ACMEStateFailed        = "failed"
	ACMEStateRestartNeeded = "restart_needed"
)

// LetsEncryptDirectory is Let's Encrypt's production ACME directory, the
// default of settings.web.acme.directory_url.
const LetsEncryptDirectory = "https://acme-v02.api.letsencrypt.org/directory"

// ACMEStatus is the web UI's Let's Encrypt state (contracts §21.12.4). No
// field is a secret.
type ACMEStatus struct {
	Domain    string `json:"domain"`
	Email     string `json:"email,omitempty"`
	Challenge string `json:"challenge"` // "tls-alpn-01" | "http-01"
	Directory string `json:"directory"` // the directory URL in use
	// State is "starting", "obtaining", "ok", "failed" or
	// "restart_needed" (a changed setting is used for issuance from the
	// next start of bwfd).
	State         string    `json:"state"`
	Error         string    `json:"error,omitempty"`
	LastAttemptAt time.Time `json:"last_attempt_at,omitzero"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
	CertSHA256    string    `json:"cert_sha256,omitempty"`
	CertNotAfter  time.Time `json:"cert_not_after,omitzero"`
	CertIssuer    string    `json:"cert_issuer,omitempty"`
}

// WebSettings is the web UI part of Settings. In a PUT, fields present are
// set and absent ones are unchanged.
type WebSettings struct {
	// Listen is "" (the default :8420), "off", or host:port with an IP
	// literal or empty host; it takes effect at the next start.
	Listen *string `json:"listen,omitempty"`
	// AllowedHosts are extra DNS names the UI answers to; live.
	AllowedHosts *[]string `json:"allowed_hosts,omitempty"`
	// ACME is the Let's Encrypt setting (contracts §21.12.5); in a PUT,
	// the fields present are set.
	ACME *ACMESettings `json:"acme,omitempty"`
}

// ACMESettings is the web UI's Let's Encrypt setting. In a PUT, fields
// present are set and absent ones are unchanged; domain "" turns it off.
type ACMESettings struct {
	Domain       *string `json:"domain,omitempty"`
	Email        *string `json:"email,omitempty"`
	Challenge    *string `json:"challenge,omitempty"` // "tls-alpn-01" (default) or "http-01"
	DirectoryURL *string `json:"directory_url,omitempty"`
	// AcceptTerms (PUT only) accepts the certificate authority's
	// subscriber agreement; needed to turn it on unless accepted before.
	AcceptTerms *bool `json:"accept_terms,omitempty"`
	// TermsAcceptedAt (GET only) is when the terms were accepted.
	TermsAcceptedAt time.Time `json:"terms_accepted_at,omitzero"`
	// Overridden (GET only) names the fields set for this run by a bwfd
	// flag or variable ("domain", "email", "challenge"); they cannot be
	// changed here, and GET shows the values in force.
	Overridden []string `json:"overridden,omitempty"`
}

// WebSetupTokenAnswer is the answer to POST /v1/web/setup-token.
type WebSetupTokenAnswer struct {
	Token string `json:"token"`
}

// WebPasswordRequest is the body of POST /v1/web/password. The password is
// a secret: it travels only in this body.
type WebPasswordRequest struct {
	Password string `json:"password"`
}

// WebLogoutAllAnswer is the answer to POST /v1/web/logout-all.
type WebLogoutAllAnswer struct {
	SignedOut int `json:"signed_out"`
}

// Web calls GET /v1/web.
func (c *Client) Web(ctx context.Context) (WebStatus, error) {
	var out WebStatus
	err := c.do(ctx, http.MethodGet, "/v1/web", nil, &out)
	return out, err
}

// WebSetupToken calls POST /v1/web/setup-token: the one-time setup token,
// while no admin password is set. The token is a secret.
func (c *Client) WebSetupToken(ctx context.Context) (string, error) {
	var out WebSetupTokenAnswer
	err := c.do(ctx, http.MethodPost, "/v1/web/setup-token", struct{}{}, &out)
	return out.Token, err
}

// WebSetPassword calls POST /v1/web/password: it sets or replaces the web
// UI's admin password and signs every web session out. The password is
// sent only in the request body.
func (c *Client) WebSetPassword(ctx context.Context, password string) (WebStatus, error) {
	var out WebStatus
	err := c.do(ctx, http.MethodPost, "/v1/web/password", WebPasswordRequest{Password: password}, &out)
	return out, err
}

// SetACME changes the web UI's Let's Encrypt setting: a PUT /v1/settings
// with only web.acme (contracts §21.10).
func (c *Client) SetACME(ctx context.Context, a ACMESettings) (Settings, error) {
	return c.UpdateSettings(ctx, Settings{Web: &WebSettings{ACME: &a}})
}

// WebLogoutAll calls POST /v1/web/logout-all and returns how many sessions
// were signed out.
func (c *Client) WebLogoutAll(ctx context.Context) (int, error) {
	var out WebLogoutAllAnswer
	err := c.do(ctx, http.MethodPost, "/v1/web/logout-all", struct{}{}, &out)
	return out.SignedOut, err
}

// The error codes of POST /v1/web/signin-link (contracts §26.8.1). The
// older /v1/web/* routes keep code "conflict".
const (
	CodeWebOff         = "web_off"          // the web UI is not served
	CodeWebSetupNeeded = "web_setup_needed" // no admin password yet (first run, S0)
	CodeWebNotLocal    = "web_not_local"    // the UI does not listen on a loopback address
)

// signInLinkHidden is what WebSignInLink prints instead of its URL.
const signInLinkHidden = "(sign-in link)"

// WebSignInLink is the answer to POST /v1/web/signin-link: a web UI
// address with a one-time token that signs a browser in (contracts
// §26.8). URL is a secret until it is used or expires: String, Format and
// LogValue print "(sign-in link)", so that a stray log line or %v never
// shows it. The JSON encoding is the real value, for this one answer.
type WebSignInLink struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// String hides the URL.
func (WebSignInLink) String() string { return signInLinkHidden }

// Format hides the URL for every verb (%v, %+v, %s, %q, ...).
func (WebSignInLink) Format(f fmt.State, _ rune) { fmt.Fprint(f, signInLinkHidden) }

// LogValue hides the URL in slog output.
func (WebSignInLink) LogValue() slog.Value { return slog.StringValue(signInLinkHidden) }

// WebSignInLink calls POST /v1/web/signin-link. The answer's URL is a
// secret: open it, never print or log it.
func (c *Client) WebSignInLink(ctx context.Context) (WebSignInLink, error) {
	var out WebSignInLink
	err := c.do(ctx, http.MethodPost, "/v1/web/signin-link", struct{}{}, &out)
	return out, err
}

// WebPlainAddress is the web UI's address without any token, for a
// browser on this computer (contracts §26.8.5): SCHEME://127.0.0.1:PORT/
// (or [::1]) when the UI listens on a loopback or wildcard address, else
// the first suggested URL; "" when the UI does not listen.
func WebPlainAddress(ws WebStatus) string {
	scheme := ws.Scheme
	if scheme == "" {
		scheme = "https" // an older daemon always serves HTTPS
	}
	if len(ws.Addresses) > 0 {
		if host, port, err := net.SplitHostPort(ws.Addresses[0]); err == nil {
			ip, perr := netip.ParseAddr(host)
			switch {
			case host == "" || (perr == nil && ip.Unmap().IsUnspecified()):
				return scheme + "://" + net.JoinHostPort("127.0.0.1", port) + "/"
			case perr == nil && ip.Zone() == "" && ip.Unmap().IsLoopback():
				return scheme + "://" + net.JoinHostPort(ip.Unmap().String(), port) + "/"
			}
		}
	}
	if len(ws.URLs) > 0 {
		return ws.URLs[0]
	}
	return ""
}
