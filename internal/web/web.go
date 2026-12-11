// Package web is bwfd's web UI (plan §12.1, contracts §20): server-rendered
// HTML pages over HTTPS on a LAN port, for people who do not use the
// command line.
//
// The UI is a thin client. Every box operation goes through the local API
// with localapi.Client over bwfd's unix socket, the same calls the bwf
// command makes; this package holds no backup, pairing or set logic. What
// it owns is what only a browser front end needs: TLS (a self-signed
// certificate, tls.go, and optionally Let's Encrypt, acme.go), the request
// guards (guard.go), the admin password
// (auth.go, ratelimit.go), sessions and CSRF tokens (session.go), the
// setup token and first-run wizard (setup.go), the templates (render.go,
// templates/) and the bring-your-own restic command text (commands.go).
// Its only persistent record, the password hash and the wizard markers,
// goes through the AdminStore interface, which the daemon implements.
//
// Secrets (the admin password and its hash, session cookies, CSRF tokens,
// the certificate key, invite strings, sheet words, alert secrets) are
// never logged, never put in a URL and never re-filled into a form. The
// one exception is the setup token's single log line, which plan §12.1
// requires (contracts §20.7, §20.14).
package web

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// DefaultPort is the web UI's default port (a copy of
// state.DefaultWebPort; this package imports no state package).
const DefaultPort = 8420

// Timing of the listener and the certificate (contracts §20.2, §20.3).
var (
	listenRetry     = 30 * time.Second
	renewalInterval = 24 * time.Hour
	shutdownTimeout = 2 * time.Second
)

// Config configures a Server.
type Config struct {
	// Listen is the resolved address, e.g. ":8420" or "127.0.0.1:0";
	// never "" or "off".
	Listen string
	// CertDir holds the certificate files: <data>/web.
	CertDir string
	// API is the local API over the unix socket, as bwf uses it.
	API *localapi.Client
	// Admin stores the password hash and the wizard markers.
	Admin AdminStore
	// AllowedHosts returns settings.web.allowed_hosts; read per request.
	// nil: none.
	AllowedHosts func() []string
	// Event records an event of kind "web"; nil: none.
	Event func(msg string)
	// Logger receives the UI's logs; nil discards them.
	Logger *slog.Logger
	// Software is shown in the footer, e.g. "bwf/0.6.0".
	Software string
	// ListenSource is where Listen came from ("flag", "env", "config",
	// "state" or "default"), shown on the Settings page.
	ListenSource string
	// ACME returns the resolved Let's Encrypt setting (contracts §21.12);
	// read by New, then changed with SetACME. nil: off.
	ACME func() ACMEConfig
	// Role is bwfd's role (contracts §24.2): RoleBox ("" means box) or
	// RoleDevice. It chooses the route table (§24.13): a device serves
	// its own pages and none of the box's, and a box none of the device's.
	// A data directory's role never changes while bwfd runs.
	Role string
	// PlainHTTP serves plain HTTP instead of HTTPS (contracts §25.1): no
	// certificate is made or loaded, no Let's Encrypt, the session cookie
	// is bwf_session without Secure, and only localhost and loopback IP
	// literals pass the Host allow-list. Only a device whose UI listens on
	// a loopback address may set it (New refuses it otherwise; a test's
	// Listener is not checked).
	PlainHTTP bool
	// LocalPlainHTTP (a box serving HTTPS): a connection whose both ends
	// are loopback addresses and that does not start a TLS handshake is
	// served the pages over plain HTTP/1.1 instead of being redirected to
	// https (DECISIONS.md "Plain HTTP on loopback for servers"), so that
	// a browser on this computer opens a sign-in link without a
	// certificate warning. Only for a Host of localhost or a loopback IP
	// literal; any other Host is redirected as before. Such a request
	// gets the plain mode's cookie (bwf_session) and Host rules. Ignored
	// with PlainHTTP.
	LocalPlainHTTP bool

	// Test hooks; zero values mean production.

	// Listener, if set, is served instead of listening on Listen.
	Listener net.Listener
	// Now is the clock for sessions, expiry and "ago"; default time.Now.
	Now func() time.Time
	// Hostname is used for the Host allow-list, the certificate's names
	// and the URLs; "" means os.Hostname().
	Hostname string
	// KDF are the Argon2id parameters; nil means the production ones.
	KDF *KDFParams
	// ACMEHTTPClient's Transport carries the requests to the ACME
	// directory (a test trusts a fake directory with it); nil: a default
	// transport.
	ACMEHTTPClient *http.Client
	// ACMERetry, ACMERetryMax and ACMERecheck replace the obtainer's 30
	// min, 24 h and 12 h; ACMERenewBefore is autocert's RenewBefore.
	ACMERetry, ACMERetryMax, ACMERecheck, ACMERenewBefore time.Duration
	// SignInPeerCheck replaces the system's check that a sign-in link's
	// browser runs as the account uid that asked for the link (negative:
	// bwfd's own; contracts §26.8.3 step 5); a non-nil error refuses the
	// link. The loopback check is always done.
	SignInPeerCheck func(remote, local netip.AddrPort, uid int) error
}

// AdminRecord is the web UI's persistent record (state's web_admin).
type AdminRecord struct {
	PasswordHash  PasswordHash // "" = first run (contracts §20.7)
	PasswordSetAt time.Time
	WizardNamedAt time.Time
	WizardDoneAt  time.Time
}

// AdminStore persists the AdminRecord. The daemon implements it over
// state.Store.
type AdminStore interface {
	Admin() AdminRecord
	// UpdateAdmin applies fn to a copy and persists it in one
	// state.Store.Update; on error nothing changes.
	UpdateAdmin(fn func(*AdminRecord) error) error
}

// Info is what the daemon's GET /v1/web reports from the server (no local
// API call is made to build it).
type Info struct {
	Addresses      []string
	URLs           []string
	Error          string
	CertSHA256     string
	CertNotAfter   time.Time
	CertSelfSigned bool
	Sessions       int
	AllowedHosts   []string
	// ACME is the Let's Encrypt part; nil while off (acme.go).
	ACME *localapi.ACMEStatus
	// Scheme is "http" over plain HTTP (contracts §25.1), else "https".
	Scheme string
}

// Roles (a copy of state's role names; this package imports no state
// package).
const (
	RoleBox    = "box"
	RoleDevice = "device"
)

// Server is the web UI. Make it with New and serve it with Run.
type Server struct {
	cfg    Config
	device bool // Config.Role is RoleDevice: the device's route table
	plain  bool // Config.PlainHTTP: plain HTTP on loopback (contracts §25.1)
	// localPlain: Config.LocalPlainHTTP on an HTTPS server: loopback
	// connections without TLS are served plain (reqPlain).
	localPlain bool
	log        *slog.Logger
	api        *localapi.Client
	admin      AdminStore
	now        func() time.Time
	kdf        KDFParams
	hostname   string // lowercase

	cert       atomic.Pointer[certificate] // the self-signed or own certificate (tls.go)
	certMu     sync.Mutex                  // serialises renewals
	acme       *acmeRunner                 // Let's Encrypt (acme.go)
	tlsConfig  *tls.Config
	pages      map[string]*template.Template // by template file name (render.go)
	standalone *template.Template            // host_refused.html
	handler    http.Handler

	box      nameCache     // this box's name, for page headers (render.go)
	restores restoreLog    // restore jobs started through the UI (pages_sets.go)
	sessions *sessionStore // session.go
	limits   *limiter      // ratelimit.go
	hashSem  chan struct{} // one password hash at a time (auth.go)
	// hashCount counts Argon2id computations (a test hook: the rate
	// limit is checked before hashing).
	hashCount atomic.Int64
	// damagedLogged makes "the stored admin password hash is damaged" an
	// Error log line once.
	damagedLogged atomic.Bool

	setupMu    sync.Mutex
	setupToken string // "" once a password exists (setup.go)
	tokenShown bool   // the token's one log line was written

	failMu     sync.Mutex
	failLogs   map[string]failLog   // failed sign-in log throttle, by source
	signInLogs map[string]time.Time // refused sign-in link log throttle, by reason (signin.go)

	listenMu  sync.Mutex
	addresses []string
	listenErr string
}

// New loads or creates the certificate, parses the templates and makes
// the setup token when no admin password is set. It listens on nothing;
// Run does.
func New(cfg Config) (*Server, error) {
	if cfg.API == nil || cfg.Admin == nil {
		return nil, errors.New("web: Config.API and Config.Admin are required")
	}
	if cfg.CertDir == "" {
		return nil, errors.New("web: Config.CertDir is required")
	}
	if cfg.Role != "" && cfg.Role != RoleBox && cfg.Role != RoleDevice {
		return nil, fmt.Errorf("web: unknown role %q", cfg.Role)
	}
	if cfg.PlainHTTP {
		// Plain HTTP only for a device's pages on this computer
		// (contracts §25.1.1).
		if cfg.Role != RoleDevice {
			return nil, errors.New("web: plain HTTP is only for a client")
		}
		if cfg.Listener == nil && !isLoopbackAddr(cfg.Listen) {
			return nil, fmt.Errorf("web: plain HTTP only on a loopback address, not %q", cfg.Listen)
		}
	}
	s := &Server{
		cfg:        cfg,
		device:     cfg.Role == RoleDevice,
		plain:      cfg.PlainHTTP,
		localPlain: cfg.LocalPlainHTTP && !cfg.PlainHTTP,
		log:        cfg.Logger,
		api:        cfg.API,
		admin:      cfg.Admin,
		now:        cfg.Now,
		kdf:        DefaultKDF,
		hashSem:    make(chan struct{}, 1),
		failLogs:   map[string]failLog{},
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.now == nil {
		s.now = time.Now
	}
	if cfg.KDF != nil {
		s.kdf = *cfg.KDF
	}
	s.hostname = strings.ToLower(cfg.Hostname)
	if s.hostname == "" {
		if h, err := os.Hostname(); err == nil {
			s.hostname = strings.ToLower(h)
		}
	}
	s.sessions = newSessionStore(s.now)
	s.limits = newLimiter(s.now)
	if err := s.parseTemplates(); err != nil {
		return nil, err
	}
	// New never contacts a certificate authority: Run starts the Let's
	// Encrypt obtainer once the listener accepts connections.
	s.acme = newACMERunner(s)
	if !s.plain {
		// Over plain HTTP nothing is written under CertDir.
		if err := s.loadCertificate(); err != nil {
			return nil, err
		}
		s.tlsConfig = &tls.Config{
			MinVersion:         tls.VersionTLS12,
			GetCertificate:     s.getCertificate,
			GetConfigForClient: s.getConfigForClient,
		}
	}
	if s.admin.Admin().PasswordHash == "" {
		tok, err := newSetupToken()
		if err != nil {
			return nil, err
		}
		s.setupToken = tok
	}
	s.handler = s.buildHandler()
	return s, nil
}

// Handler returns the whole request chain of contracts §20.4, for
// in-process tests (httptest.NewUnstartedServer with TLSConfig).
func (s *Server) Handler() http.Handler { return s.handler }

// TLSConfig returns the server's TLS configuration (nil over plain HTTP).
func (s *Server) TLSConfig() *tls.Config { return s.tlsConfig.Clone() }

// Certificate returns the certificate served now (nil over plain HTTP).
func (s *Server) Certificate() *x509.Certificate {
	if c := s.cert.Load(); c != nil {
		return c.leaf
	}
	return nil
}

// PlainHTTP reports whether the server serves plain HTTP (contracts
// §25.1).
func (s *Server) PlainHTTP() bool { return s.plain }

// scheme is the URL scheme the server serves: "http" or "https".
func (s *Server) scheme() string {
	if s.plain {
		return "http"
	}
	return "https"
}

// localPlainKey marks the context of a connection the local plain-HTTP
// server accepted (Config.LocalPlainHTTP).
type localPlainKey struct{}

// reqPlain reports whether r came over plain HTTP: always on a plain
// server; on an HTTPS server only through the local plain-HTTP server,
// whose connections are marked (never inferred from r.TLS).
func (s *Server) reqPlain(r *http.Request) bool {
	return s.plain || (s.localPlain && r.Context().Value(localPlainKey{}) != nil)
}

// reqScheme is the URL scheme r came over: "http" or "https".
func (s *Server) reqScheme(r *http.Request) string {
	if s.reqPlain(r) {
		return "http"
	}
	return "https"
}

// isLoopbackAddr reports whether a host:port names a loopback IP literal
// (127.0.0.0/8 or ::1). A copy of state.IsLoopbackListen (this package
// imports no state package).
func isLoopbackAddr(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil || host == "" {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback()
}

// Run listens (retrying every 30 s while that fails), serves, and renews
// the certificate daily, until ctx ends. It returns nil when ctx ends.
func (s *Server) Run(ctx context.Context) error {
	srv := &http.Server{
		Handler:           s.handler,
		TLSConfig:         s.tlsConfig,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      6 * time.Minute,
		IdleTimeout:       30 * time.Second, // idle keep-alives hold a connection slot
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          discardLog,
	}
	stopJanitor := s.sessions.startJanitor()
	defer stopJanitor()
	// A link is for this run of the server only (contracts §26.8.2).
	defer s.sessions.voidLinks()

	var wg sync.WaitGroup
	if !s.plain {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.renewLoop(ctx)
		}()
	}
	defer wg.Wait()

	ln := s.cfg.Listener
	for ln == nil {
		var err error
		ln, err = net.Listen("tcp", s.cfg.Listen)
		if err == nil {
			break
		}
		msg := "cannot listen on " + s.cfg.Listen + ": " + err.Error()
		if s.setListenError(msg) {
			s.log.Error("web UI: cannot listen; retrying every 30 s", "addr", s.cfg.Listen, "err", err)
			s.event("The web UI cannot listen on " + s.cfg.Listen + ": " + err.Error() + ". bwfd retries every 30 seconds.")
		}
		ln = nil
		if !sleepCtx(ctx, listenRetry) {
			return nil
		}
	}
	s.setListening(ln.Addr().String())
	s.logListening(ln.Addr())

	pl := newProtoListener(ln, s)
	errc := make(chan error, 2)
	var localSrv *http.Server
	if s.localPlain {
		// Plain HTTP/1.1 for loopback connections (Config.LocalPlainHTTP),
		// with the same limits; its connections are marked.
		localSrv = &http.Server{
			Handler:           s.localPlainHandler(),
			ReadHeaderTimeout: srv.ReadHeaderTimeout,
			ReadTimeout:       srv.ReadTimeout,
			WriteTimeout:      srv.WriteTimeout,
			IdleTimeout:       srv.IdleTimeout,
			MaxHeaderBytes:    srv.MaxHeaderBytes,
			ErrorLog:          discardLog,
			ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
				return context.WithValue(ctx, localPlainKey{}, true)
			},
		}
		localSrv.Protocols = new(http.Protocols)
		localSrv.Protocols.SetHTTP1(true)
		go func() { errc <- localSrv.Serve(pl.local()) }()
	}
	if s.plain {
		// Plain HTTP/1.1 on loopback (contracts §25.1.1): the connection
		// limits of the listener stay, nothing is sniffed for TLS.
		srv.TLSConfig = nil
		srv.Protocols = new(http.Protocols)
		srv.Protocols.SetHTTP1(true)
		go func() { errc <- srv.Serve(pl) }()
	} else {
		go func() { errc <- srv.ServeTLS(pl, "", "") }()
	}

	// The Let's Encrypt obtainer starts once the listener accepts
	// connections (the TLS-ALPN-01 challenge needs it); it does nothing
	// while the setting is off, and never runs over plain HTTP.
	acmeCtx, stopACME := context.WithCancel(ctx)
	if !s.plain {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.acme.loop(acmeCtx)
		}()
	}
	defer stopACME()

	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.setListenError("the web UI stopped: " + err.Error())
			s.log.Error("web UI: server stopped", "err", err)
		}
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	_ = srv.Shutdown(shutCtx)
	if localSrv != nil {
		_ = localSrv.Shutdown(shutCtx)
	}
	cancel()
	srv.Close()
	if localSrv != nil {
		localSrv.Close()
	}
	pl.Close()
	s.setListening("")
	return nil
}

// logListening writes the start line and, while no password is set, the
// setup token's one log line (contracts §20.7, §20.14).
func (s *Server) logListening(addr net.Addr) {
	urls := s.urls(addr.String())
	first := ""
	if len(urls) > 0 {
		first = urls[0]
	}
	if s.plain {
		s.log.Info("web UI listening (plain HTTP on this computer only)", "addr", addr.String(), "url", first)
	} else {
		s.log.Info("web UI listening", "addr", addr.String(), "url", first, "cert_sha256", s.cert.Load().fingerprint)
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupToken != "" && !s.tokenShown {
		s.tokenShown = true
		setupURL := strings.TrimSuffix(first, "/") + "/setup"
		// The one log line that carries a secret: plan §12.1 asks for the
		// setup token in the log. It is void once a password is set.
		s.log.Info("web UI: no admin password yet; open the web UI and enter this one-time setup token",
			"setup_token", s.setupToken, "url", setupURL)
	}
}

// setListenError records why the UI does not listen. It reports whether
// the message changed (so that it is logged once per change).
func (s *Server) setListenError(msg string) bool {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	changed := s.listenErr != msg
	s.listenErr = msg
	s.addresses = nil
	return changed
}

// setListening records the address listened on ("" when stopped).
func (s *Server) setListening(addr string) {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	s.listenErr = ""
	s.addresses = nil
	if addr != "" {
		s.addresses = []string{addr}
	}
}

// Info reports the listener, the certificate, the sessions and the
// allow-list (no local API call).
func (s *Server) Info() Info {
	s.listenMu.Lock()
	addrs := slices.Clone(s.addresses)
	lerr := s.listenErr
	s.listenMu.Unlock()
	in := Info{
		Addresses:    nonNilStrings(addrs),
		URLs:         []string{},
		Error:        lerr,
		Sessions:     s.sessions.signedIn(),
		AllowedHosts: s.allowList(),
		ACME:         s.acme.status(),
		Scheme:       s.scheme(),
	}
	if c := s.cert.Load(); c != nil { // none over plain HTTP
		in.CertSHA256, in.CertNotAfter, in.CertSelfSigned = c.fingerprint, c.leaf.NotAfter, c.selfSigned
	}
	if len(addrs) > 0 {
		in.URLs = s.urls(addrs[0])
	}
	return in
}

// urls suggests where to open the UI: https://<address>:<port>/ for every
// non-loopback unicast interface address (when listening on every address,
// else the bound one), then https://<host name>:<port>/. Over plain HTTP
// it is http://<the loopback address>:<port>/.
func (s *Server) urls(listenAddr string) []string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return []string{}
	}
	out := []string{}
	if s.plain {
		return []string{"http://" + net.JoinHostPort(host, port) + "/"}
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() {
		for _, a := range interfaceAddrs() {
			if a.IsLoopback() || a.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, "https://"+net.JoinHostPort(a.String(), port)+"/")
		}
		if s.hostname != "" {
			out = append(out, "https://"+net.JoinHostPort(s.hostname, port)+"/")
		}
		if len(out) == 0 {
			out = append(out, "https://"+net.JoinHostPort("127.0.0.1", port)+"/")
		}
		return out
	}
	return append(out, "https://"+net.JoinHostPort(ip.String(), port)+"/")
}

// SetupToken returns the setup token while no admin password is set.
func (s *Server) SetupToken() (string, bool) {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	return s.setupToken, s.setupToken != ""
}

// SetPassword sets or replaces the admin password from the socket (bwf
// web password, contracts §20.11): policy, hash, store, void the setup
// token, sign every session out, refill the rate-limit buckets.
func (s *Server) SetPassword(pw string) error {
	if err := checkPolicy(pw, pw); err != nil {
		return err
	}
	h, err := s.hash(context.Background(), pw)
	if err != nil {
		return err
	}
	now := s.now()
	if err := s.admin.UpdateAdmin(func(a *AdminRecord) error {
		a.PasswordHash = h
		a.PasswordSetAt = now
		return nil
	}); err != nil {
		return err
	}
	s.voidSetupToken()
	s.sessions.revokeAll()
	s.sessions.voidLinks()
	s.limits.refillAll()
	return nil
}

// LogoutAll signs every session out, voids the sign-in links (contracts
// §26.8.2) and returns how many sessions were signed in.
func (s *Server) LogoutAll() int {
	s.sessions.voidLinks()
	return s.sessions.revokeAll()
}

// event records an event of kind "web", if configured.
func (s *Server) event(msg string) {
	if s.cfg.Event != nil {
		s.cfg.Event(msg)
	}
}

// sleepCtx waits for d or until ctx ends; it reports whether d passed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// interfaceAddrs returns the unicast addresses of the interfaces that are
// up.
func interfaceAddrs() []net.IP {
	var out []net.IP
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && !n.IP.IsMulticast() && !n.IP.IsUnspecified() {
				out = append(out, n.IP)
			}
		}
	}
	return out
}

// errBusy is returned when the password hash slot stays taken too long.
var errBusy = fmt.Errorf("the server is busy; try again in a moment")
