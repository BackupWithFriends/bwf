package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/web"
)

// The web UI (contracts §20): the daemon resolves its listen address,
// starts internal/web with the local API client over its own socket (the
// CLI's transport), stores the UI's admin record in state, and serves
// /v1/web for "bwf web".

// evWeb: the web UI's password, sessions, certificate or listener.
const evWeb = "web"

// webState is the daemon's handle on the web UI.
type webState struct {
	mu     sync.Mutex
	srv    *web.Server // nil while the UI is not served
	err    string      // why web.New failed
	listen string      // resolved listen address
	source string      // "flag", "env", "config", "state" or "default"
}

// webListen resolves the listen address (contracts §20.3): Config.WebAddr
// (flag or environment variable), then settings.web.listen, then the
// role's default: ":8420" on a box, "127.0.0.1:8420" on a device, whose
// pages must not reach the network unless asked (contracts §24.13.1).
func (d *Daemon) webListen(st *state.State) (addr, source string) {
	if d.cfg.WebAddr != "" {
		source = d.cfg.WebAddrSource
		if source == "" {
			source = "config"
		}
		return d.cfg.WebAddr, source
	}
	if l := st.Settings.Web.Listen; l != "" {
		return l, "state"
	}
	if st.IsDevice() {
		return state.DefaultDeviceWebListen, "default"
	}
	return ":" + strconv.Itoa(state.DefaultWebPort), "default"
}

// checkDeviceWebAddr refuses, on a device, a WebAddr (flag or variable)
// that is not a loopback address unless WebAllowRemote forces it, and
// WebAllowRemote on a box (contracts §25.1.1). A stored listen address is
// already loopback on a device (state.Validate).
func checkDeviceWebAddr(cfg Config, device bool) error {
	switch {
	case !device && cfg.WebAllowRemote:
		return errors.New("--web-allow-remote is for a client; a server's web UI already listens where --web says")
	case !device || cfg.WebAddr == "" || cfg.WebAddr == state.WebListenOff || state.IsLoopbackListen(cfg.WebAddr):
		return nil
	case !cfg.WebAllowRemote:
		return errors.New("a client's web UI listens on this computer only (127.0.0.1 or ::1); to serve it on the network anyway, add --web-allow-remote (it then uses HTTPS with a self-signed certificate)")
	}
	return nil
}

// checkWebAddr checks Config.WebAddr: "", "off" or host:port with an IP
// literal or empty host; port 0 is allowed here (tests).
func checkWebAddr(a string) error {
	if a == "" || a == state.WebListenOff {
		return nil
	}
	host, port, err := net.SplitHostPort(a)
	if err == nil && port == "0" {
		a = net.JoinHostPort(host, "1")
	}
	if err := state.CheckWebListen(a); err != nil {
		return fmt.Errorf("web UI address %q: %w", strings.TrimSpace(a), err)
	}
	return nil
}

// webAdmin adapts state.Store to web.AdminStore.
type webAdmin struct{ store *state.Store }

func (a webAdmin) Admin() web.AdminRecord {
	return adminRecord(a.store.Get().WebAdmin)
}

func adminRecord(w state.WebAdmin) web.AdminRecord {
	return web.AdminRecord{
		PasswordHash:  web.PasswordHash(w.PasswordHash.Reveal()),
		PasswordSetAt: w.PasswordSetAt,
		WizardNamedAt: w.WizardNamedAt,
		WizardDoneAt:  w.WizardDoneAt,
	}
}

func (a webAdmin) UpdateAdmin(fn func(*web.AdminRecord) error) error {
	return a.store.Update(func(s *state.State) error {
		rec := adminRecord(s.WebAdmin)
		if err := fn(&rec); err != nil {
			return err
		}
		s.WebAdmin = state.WebAdmin{
			PasswordHash:  state.SecretString(rec.PasswordHash.Reveal()),
			PasswordSetAt: rec.PasswordSetAt,
			WizardNamedAt: rec.WizardNamedAt,
			WizardDoneAt:  rec.WizardDoneAt,
		}
		return nil
	})
}

// effectiveWebListen is the address the web UI listens on in this run and
// where it came from: what startWeb resolved, or, before Run, the
// resolution now.
func (d *Daemon) effectiveWebListen(st *state.State) (listen, source string) {
	d.web.mu.Lock()
	listen, source = d.web.listen, d.web.source
	d.web.mu.Unlock()
	if listen == "" {
		listen, source = d.webListen(st)
	}
	return listen, source
}

// startWeb creates and runs the web UI when the configuration asks for
// it (Config.WebUI and a listen address that is not "off"). It never
// fails bwfd: an error is logged, recorded as an event and reported by
// GET /v1/web. The returned function stops it and waits.
func (d *Daemon) startWeb(ctx context.Context) (stop func()) {
	addr, source := d.webListen(d.store.Get())
	d.web.mu.Lock()
	d.web.listen, d.web.source = addr, source
	d.web.mu.Unlock()
	if !d.cfg.WebUI || addr == state.WebListenOff {
		return func() {}
	}
	// A device serves its own pages (contracts §24.13.2), on loopback by
	// default (§24.13.1); Let's Encrypt is a box's feature only. On
	// loopback a device serves plain HTTP (§25.1.1); on another address,
	// which only --web-allow-remote admits (checked in New), HTTPS as a
	// box does, with a warning at every start.
	role, acme := web.RoleBox, func() web.ACMEConfig { return d.webACME(d.store.Get()) }
	plain := false
	if d.isDevice() {
		role, acme = web.RoleDevice, nil
		plain = state.IsLoopbackListen(addr)
		if !plain {
			d.log.Warn("the client's web UI is reachable from the network because of --web-allow-remote", "addr", addr)
			d.event(evWeb, "", "", "The client's web UI is reachable from the network on %s because of --web-allow-remote.", addr)
		}
	}
	srv, err := web.New(web.Config{
		Listen:       addr,
		ListenSource: source,
		CertDir:      filepath.Join(d.cfg.DataDir, "web"),
		API:          localapi.NewClient(d.socketPath),
		Admin:        webAdmin{store: d.store},
		AllowedHosts: func() []string { return d.store.Get().Settings.Web.AllowedHosts },
		Event:        func(msg string) { d.event(evWeb, "", "", "%s", msg) },
		Logger:       d.log,
		Software:     d.software,
		Now:          d.cfg.Now,
		Hostname:     d.cfg.WebHostname,
		KDF:          d.cfg.WebKDF,
		// Let's Encrypt (contracts §21.12; web_acme.go).
		ACME:           acme,
		ACMEHTTPClient: d.webACMEHTTPClient(),
		Role:           role,
		PlainHTTP:      plain,
		// An HTTPS UI also serves this computer's own browser over plain
		// HTTP on loopback, so a sign-in link opens without a certificate
		// warning (DECISIONS.md "Plain HTTP on loopback for servers").
		LocalPlainHTTP: !plain,
	})
	if err != nil {
		d.log.Error("web UI: cannot start", "err", err)
		d.event(evWeb, "", "", "The web UI cannot start: %s", err.Error())
		d.web.mu.Lock()
		d.web.err = err.Error()
		d.web.mu.Unlock()
		return func() {}
	}
	d.web.mu.Lock()
	d.web.srv = srv
	d.web.mu.Unlock()
	webCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Run(webCtx)
	}()
	return func() {
		cancel()
		<-done
		d.web.mu.Lock()
		d.web.srv = nil
		d.web.mu.Unlock()
	}
}

// webServer returns the running web UI, or nil.
func (d *Daemon) webServer() *web.Server {
	d.web.mu.Lock()
	defer d.web.mu.Unlock()
	return d.web.srv
}

// webStatus builds GET /v1/web. The daemon fills listen, source, enabled,
// password_set and setup_complete from its own state; the server supplies
// only what it knows (no local API call from inside a handler).
func (d *Daemon) webStatus() localapi.WebStatus {
	st := d.store.Get()
	d.web.mu.Lock()
	srv, startErr := d.web.srv, d.web.err
	d.web.mu.Unlock()
	listen, source := d.effectiveWebListen(st)
	ws := localapi.WebStatus{
		Enabled:      d.cfg.WebUI && listen != state.WebListenOff,
		Listen:       listen,
		ListenSource: source,
		Addresses:    []string{},
		URLs:         []string{},
		Error:        startErr,
		PasswordSet:  !st.WebAdmin.PasswordHash.IsZero(),
		SetupComplete: web.SetupComplete(st.WebAdmin.WizardDoneAt,
			len(st.Sets) > 0 || !st.Recovery.HouseholdKey.IsZero(),
			!st.Recovery.SheetConfirmedAt.IsZero(), len(st.Pairings)),
		AllowedHosts: []string{},
	}
	if st.IsDevice() {
		// The device wizard (contracts §24.13.2): enrolled (or removed
		// by its box) and folders chosen.
		l := st.DeviceLink
		ws.SetupComplete = l != nil && (l.State == state.LinkRevoked ||
			(l.State == state.LinkActive && st.Device != nil && len(st.Device.Sources) > 0))
	}
	if srv != nil {
		in := srv.Info()
		ws.Addresses, ws.URLs, ws.Error = in.Addresses, in.URLs, in.Error
		ws.CertSHA256, ws.CertNotAfter, ws.CertSelfSigned = in.CertSHA256, in.CertNotAfter, in.CertSelfSigned
		ws.Sessions, ws.AllowedHosts = in.Sessions, in.AllowedHosts
		ws.ACME = in.ACME
		ws.Scheme = in.Scheme
	}
	// allow_remote reports what is served, not only the flag: a device
	// started with --web-allow-remote whose address is loopback anyway
	// serves plain HTTP on this computer only (contracts §25.1.1).
	ws.AllowRemote = d.cfg.WebAllowRemote && st.IsDevice() && ws.Enabled && !state.IsLoopbackListen(listen)
	if !d.cfg.WebUI && ws.Error == "" {
		ws.Error = "this bwfd does not serve the web UI"
	}
	return ws
}

// webOff is the 409 of the socket-only calls while the UI is not served.
func (d *Daemon) webOff() error {
	return conflict("the web UI is off (bwfd --web off, BWF_WEB=off or the setting); turn it on with: bwf settings --web-listen \"\", then restart bwfd")
}

func (d *Daemon) handleWeb(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return d.webStatus(), nil
}

// handleWebSetupToken is POST /v1/web/setup-token: the token while no
// password is set (bwf web token).
func (d *Daemon) handleWebSetupToken(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req struct{}
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	srv := d.webServer()
	if srv == nil {
		return nil, d.webOff()
	}
	tok, ok := srv.SetupToken()
	if !ok {
		return nil, conflict("an admin password is set; replace it with: bwf web password")
	}
	return localapi.WebSetupTokenAnswer{Token: tok}, nil
}

// handleWebPassword is POST /v1/web/password: set or replace the admin
// password from the socket. It works with the UI off too (it only stores
// the hash).
func (d *Daemon) handleWebPassword(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.WebPasswordRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	if srv := d.webServer(); srv != nil {
		if err := srv.SetPassword(req.Password); err != nil {
			return nil, badRequest(err.Error())
		}
	} else {
		h, err := web.HashPassword(req.Password, d.cfg.WebKDF)
		if err != nil {
			return nil, badRequest(err.Error())
		}
		now := d.now()
		if err := (webAdmin{store: d.store}).UpdateAdmin(func(a *web.AdminRecord) error {
			a.PasswordHash, a.PasswordSetAt = h, now
			return nil
		}); err != nil {
			return nil, err
		}
	}
	d.log.Info("web UI: the admin password was set from the command line")
	d.event(evWeb, "", "", "The web UI admin password was set from the command line; every web session was signed out.")
	return d.webStatus(), nil
}

// handleWebLogoutAll is POST /v1/web/logout-all.
func (d *Daemon) handleWebLogoutAll(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req struct{}
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	srv := d.webServer()
	if srv == nil {
		return nil, d.webOff()
	}
	n := srv.LogoutAll()
	d.event(evWeb, "", "", "Every web UI session was signed out (%d).", n)
	return localapi.WebLogoutAllAnswer{SignedOut: n}, nil
}

// peerUIDKey is the request context key of the local API caller's user
// id (-1 when unknown), set by the API server's ConnContext.
type peerUIDKey struct{}

// handleWebSignInLink is POST /v1/web/signin-link (contracts §26.8.1,
// §28.2.1): a one-time link that signs a browser on this computer in to
// the web UI, or, while no admin password exists, leads it to choosing
// one (a setup link). The body may name the page to open afterwards. The
// socket is the trust boundary: its caller can already read the setup
// token and replace the admin password. The answer's URL is never logged.
func (d *Daemon) handleWebSignInLink(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.WebSignInLinkRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	if !localapi.ValidLinkNext(req.Next) {
		return nil, badRequest(localapi.BadLinkNextText)
	}
	srv := d.webServer()
	if srv == nil {
		return nil, &apiError{http.StatusConflict, localapi.CodeWebOff, d.webOff().Error()}
	}
	// The link is for a browser of the account that asked (the socket's
	// peer), which need not be bwfd's own (a service account).
	uid, ok := r.Context().Value(peerUIDKey{}).(int)
	if !ok {
		uid = -1
	}
	url, expires, setup, err := srv.NewSignInLinkFor(uid, req.Next)
	switch {
	case errors.Is(err, web.ErrBadNext):
		return nil, badRequest(localapi.BadLinkNextText)
	case errors.Is(err, web.ErrNotLocal):
		listen := strings.Join(srv.Info().Addresses, ", ")
		return nil, &apiError{http.StatusConflict, localapi.CodeWebNotLocal,
			"the web UI listens only on " + listen + ", not on this computer's loopback address; open it there and sign in with the password"}
	case errors.Is(err, web.ErrNotListening):
		msg := "the web UI is not listening now"
		if e := srv.Info().Error; e != "" {
			msg += ": " + e
		}
		return nil, conflict(msg)
	case err != nil:
		return nil, err
	}
	return localapi.WebSignInLink{URL: url, ExpiresAt: expires, Setup: setup}, nil
}

// checkWebSettings validates and normalises the web part of PUT
// /v1/settings before anything changes.
func checkWebSettings(w *localapi.WebSettings) (listen *string, hosts *[]string, err error) {
	if w.Listen != nil {
		l := *w.Listen
		if err := state.CheckWebListen(l); err != nil {
			return nil, nil, badRequest(err.Error())
		}
		if l != "" && l != state.WebListenOff {
			// Normalise "[::]:8420" and friends.
			host, port, _ := net.SplitHostPort(l)
			l = net.JoinHostPort(host, port)
		}
		listen = &l
	}
	if w.AllowedHosts != nil {
		if len(*w.AllowedHosts) > state.MaxWebAllowedHosts {
			return nil, nil, badRequest("at most " + strconv.Itoa(state.MaxWebAllowedHosts) + " allowed host names")
		}
		out := []string{}
		seen := map[string]bool{}
		for _, h := range *w.AllowedHosts {
			n, err := state.NormalizeWebHost(h)
			if err != nil {
				return nil, nil, badRequest(err.Error())
			}
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		hosts = &out
	}
	return listen, hosts, nil
}
