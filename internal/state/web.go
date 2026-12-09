package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Schema v4 (contracts §20.12): the web UI's settings and its admin record.

// Web UI defaults and limits (contracts §20.3, §20.11).
const (
	// DefaultWebPort is the web UI's port; internal/web keeps a copy
	// (contracts §1: "web UI port (M6)").
	DefaultWebPort = 8420
	// WebListenOff turns the web UI off.
	WebListenOff = "off"
	// MaxWebAllowedHosts bounds settings.web.allowed_hosts.
	MaxWebAllowedHosts = 16
	// maxPasswordHash bounds the stored PHC string.
	maxPasswordHash = 256
)

// WebSettings are the web UI's settings (schema v4).
type WebSettings struct {
	// Listen is "" (the default ":8420"), "off", or host:port with an
	// empty host or an IP literal. Takes effect at the next start.
	Listen string
	// AllowedHosts are extra DNS names the web UI answers to (the Host
	// allow-list, contracts §20.4), lowercase. Read per request.
	AllowedHosts []string
	// ACME is the optional Let's Encrypt setting (schema v5, contracts
	// §21.12; acme.go). The zero value is off.
	ACME ACMESettings
}

// WebAdmin is the web UI's own record (schema v4, contracts §20.12).
type WebAdmin struct {
	// PasswordHash is "" until the admin password is set, else an Argon2id
	// PHC string (internal/web parses it). A secret: it is never logged.
	PasswordHash  SecretString
	PasswordSetAt time.Time
	// WizardNamedAt and WizardDoneAt are the first-run wizard's markers
	// (contracts §20.7).
	WizardNamedAt time.Time
	WizardDoneAt  time.Time
}

// CheckWebListen checks a web UI listen setting: "", "off", or host:port
// with an empty host or an IP literal (no zone) and a port 1..65535. A host
// name is refused, so that "binds only where configured" (plan §15.9)
// names an address.
func CheckWebListen(s string) error {
	if s == "" || s == WebListenOff {
		return nil
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return errors.New("invalid web UI listen address: use host:port with an IP address, such as 192.168.1.10:8420 or :8420, or off")
	}
	if host != "" {
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.Zone() != "" {
			return errors.New("invalid web UI listen address: the host must be an IP address (or empty for every address), not a name")
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return errors.New("invalid web UI listen address: the port must be a number from 1 to 65535")
	}
	return nil
}

// ErrDeviceWebNotLoopback is CheckDeviceWebListen's refusal (contracts
// §25.1.1); its text is shown to the user as it is.
var ErrDeviceWebNotLoopback = errors.New("a client's web UI listens on this computer only: give 127.0.0.1:PORT or [::1]:PORT (or off)")

// CheckDeviceWebListen checks a device's web UI listen address (contracts
// §25.1.1): CheckWebListen's form, and besides "" and off only a loopback
// IP literal (127.0.0.0/8 or ::1) with a port. An empty host (every
// address) is refused: a device's pages, which restore files where they
// are told, must not reach the network unless its owner forces it with
// bwfd --web-allow-remote, which is never stored.
func CheckDeviceWebListen(s string) error {
	if err := CheckWebListen(s); err != nil {
		return err
	}
	if s == "" || s == WebListenOff {
		return nil
	}
	if !IsLoopbackListen(s) {
		return ErrDeviceWebNotLoopback
	}
	return nil
}

// IsLoopbackListen reports whether a host:port listen address names a
// loopback IP literal (127.0.0.0/8 or ::1). An empty host, a name or an
// unparsable address is not loopback.
func IsLoopbackListen(s string) bool {
	host, _, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback()
}

// NormalizeWebHost lowercases a DNS name and removes one trailing dot, then
// checks it (contracts §20.11): at most 253 bytes, labels [a-z0-9-]{1,63}
// not starting or ending with "-", and not an IP literal (those are always
// allowed). The error names the value, which is not a secret.
func NormalizeWebHost(s string) (string, error) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if h == "" {
		return "", errors.New("an allowed host name is empty")
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return "", fmt.Errorf("allowed host %q is an IP address; IP addresses are always allowed", h)
	}
	if len(h) > 253 {
		return "", fmt.Errorf("allowed host %q is longer than 253 bytes", h)
	}
	for _, label := range strings.Split(h, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("allowed host %q is not a valid DNS name", h)
		}
		for _, c := range []byte(label) {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", fmt.Errorf("allowed host %q is not a valid DNS name (letters, digits, - and . only)", h)
			}
		}
	}
	return h, nil
}

// validate checks the web settings (contracts §20.12).
func (w WebSettings) validate() error {
	if err := CheckWebListen(w.Listen); err != nil {
		return errors.New("state: settings.web.listen: " + err.Error())
	}
	if len(w.AllowedHosts) > MaxWebAllowedHosts {
		return fmt.Errorf("state: settings.web.allowed_hosts has %d entries, at most %d", len(w.AllowedHosts), MaxWebAllowedHosts)
	}
	seen := map[string]bool{}
	for _, h := range w.AllowedHosts {
		n, err := NormalizeWebHost(h)
		if err != nil {
			return errors.New("state: settings.web.allowed_hosts: " + err.Error())
		}
		if n != h {
			return fmt.Errorf("state: settings.web.allowed_hosts: %q is not in normal form", h)
		}
		if seen[h] {
			return fmt.Errorf("state: settings.web.allowed_hosts: duplicate %q", h)
		}
		seen[h] = true
	}
	return w.ACME.validate()
}

// validate checks the admin record. It never prints the hash.
func (a WebAdmin) validate() error {
	h := a.PasswordHash.Reveal()
	if h != "" && (!strings.HasPrefix(h, "$argon2id$") || len(h) > maxPasswordHash) {
		return errors.New("state: web_admin.password_hash is not an Argon2id PHC string of at most 256 bytes")
	}
	if (h == "") != a.PasswordSetAt.IsZero() {
		return errors.New("state: web_admin.password_set_at must be set exactly when a password hash is stored")
	}
	return nil
}

// ---- On disk

type diskWebSettings struct {
	Listen       string   `json:"listen"`
	AllowedHosts []string `json:"allowed_hosts"`
	// ACME is absent in schema v4 files (decoded as off); always written.
	ACME *diskACME `json:"acme,omitempty"`
}

type diskWebAdmin struct {
	PasswordHash  string `json:"password_hash"` // secret
	PasswordSetAt string `json:"password_set_at,omitempty"`
	WizardNamedAt string `json:"wizard_named_at,omitempty"`
	WizardDoneAt  string `json:"wizard_done_at,omitempty"`
}

func encodeWebSettings(w WebSettings) diskWebSettings {
	return diskWebSettings{Listen: w.Listen, AllowedHosts: nonNil(w.AllowedHosts), ACME: encodeACME(w.ACME)}
}

func decodeWebSettings(d diskWebSettings) WebSettings {
	w := WebSettings{Listen: d.Listen, ACME: decodeACME(d.ACME)}
	if len(d.AllowedHosts) > 0 {
		w.AllowedHosts = d.AllowedHosts
	}
	return w
}

func encodeWebAdmin(a WebAdmin) diskWebAdmin {
	return diskWebAdmin{
		PasswordHash:  a.PasswordHash.Reveal(),
		PasswordSetAt: formatOptTime(a.PasswordSetAt),
		WizardNamedAt: formatOptTime(a.WizardNamedAt),
		WizardDoneAt:  formatOptTime(a.WizardDoneAt),
	}
}

func decodeWebAdmin(d diskWebAdmin) (WebAdmin, error) {
	a := WebAdmin{PasswordHash: SecretString(d.PasswordHash)}
	var err error
	if a.PasswordSetAt, err = parseOptTime(d.PasswordSetAt); err != nil {
		return WebAdmin{}, fmt.Errorf("password_set_at: %w", err)
	}
	if a.WizardNamedAt, err = parseOptTime(d.WizardNamedAt); err != nil {
		return WebAdmin{}, fmt.Errorf("wizard_named_at: %w", err)
	}
	if a.WizardDoneAt, err = parseOptTime(d.WizardDoneAt); err != nil {
		return WebAdmin{}, fmt.Errorf("wizard_done_at: %w", err)
	}
	return a, nil
}

// migrateV3toV4 adds what M6 stores (contracts §20.12): settings.web with
// the defaults and an empty web_admin record (no password yet). Nothing
// else changes.
func migrateV3toV4(doc map[string]json.RawMessage) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(doc["settings"], &settings); err != nil || settings == nil {
		return errors.New("settings is not an object")
	}
	settings["web"] = json.RawMessage(`{"listen":"","allowed_hosts":[]}`)
	var err error
	if doc["settings"], err = json.Marshal(settings); err != nil {
		return err
	}
	doc["web_admin"] = json.RawMessage(`{"password_hash":""}`)
	return nil
}
