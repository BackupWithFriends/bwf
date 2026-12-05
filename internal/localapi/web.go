package localapi

import (
	"context"
	"net/http"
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
	// unicast interface address, then https://<host name>:<port>/; never
	// null.
	URLs []string `json:"urls"`
	// Error says why the UI is not listening or not running.
	Error string `json:"error,omitempty"`
	// CertSHA256 is the certificate's fingerprint, "3A:7F:...".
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
}

// WebSettings is the web UI part of Settings. In a PUT, fields present are
// set and absent ones are unchanged.
type WebSettings struct {
	// Listen is "" (the default :8420), "off", or host:port with an IP
	// literal or empty host; it takes effect at the next start.
	Listen *string `json:"listen,omitempty"`
	// AllowedHosts are extra DNS names the UI answers to; live.
	AllowedHosts *[]string `json:"allowed_hosts,omitempty"`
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

// WebLogoutAll calls POST /v1/web/logout-all and returns how many sessions
// were signed out.
func (c *Client) WebLogoutAll(ctx context.Context) (int, error) {
	var out WebLogoutAllAnswer
	err := c.do(ctx, http.MethodPost, "/v1/web/logout-all", struct{}{}, &out)
	return out.SignedOut, err
}
