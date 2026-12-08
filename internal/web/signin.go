package web

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// The one-time sign-in link (contracts §26.8): the daemon mints a link for
// a caller of its owner-only socket (bwf-tray's "Open bwf", bwf web open),
// and GET /signin?token=... exchanges it, once, for a signed-in session.
//
// The token is 32 random bytes; only its SHA-256 is kept, in memory, next
// to the sessions; it lives 60 seconds, works once, is bound to the UI's
// own loopback origin and, on Linux, to a browser of bwfd's own account.
// The token, the URL that carries it and the query string are never
// logged, recorded in an event, put in an error or shown on a page.

// SignInLinkLifetime is how long a sign-in link can be used after it was
// made.
const SignInLinkLifetime = 60 * time.Second

// maxSignInLinks bounds the unexpired links; minting another drops the
// oldest.
const maxSignInLinks = 4

// tokenLen is the length of a token: 32 bytes as base64url without
// padding.
const tokenLen = 43

// Errors of NewSignInLink; the daemon maps them to the local API codes
// web_setup_needed, web_not_local and conflict (contracts §26.8.1).
var (
	// ErrSetupNeeded: no admin password is set yet (first run); the setup
	// page needs the setup token instead.
	ErrSetupNeeded = errors.New("the web UI has no admin password yet")
	// ErrNotLocal: the UI does not listen on a loopback or wildcard
	// address, so no browser on this computer can open a loopback link.
	ErrNotLocal = errors.New("the web UI does not listen on this computer's loopback address")
	// ErrNotListening: the UI is served but not listening now (its
	// address is taken, say); there is no address to put in a link.
	ErrNotListening = errors.New("the web UI is not listening now")
)

// errOtherAccount: the link came from a browser of another account.
var errOtherAccount = errors.New("the browser runs as another account")

// signInLink is one unexpired link: the token's hash, the origin it is
// bound to ("http://127.0.0.1:8420"), the account that asked for it and
// its expiry.
type signInLink struct {
	hash    [32]byte
	origin  string
	uid     int // the requesting account's user id; -1: bwfd's own
	expires time.Time
}

// Refusal reasons of GET /signin, logged (never shown: the page has one
// text for every reason).
const (
	refusedExpired    = "expired_or_used"
	refusedNotNav     = "not_navigation"
	refusedOrigin     = "origin"
	refusedShape      = "shape"
	refusedNotLocal   = "not_loopback"
	refusedOtherAcct  = "other_account"
	signInRefusalText = "This sign-in link has expired or was already used. Sign in with your password, or choose Open bwf in the tray again."
)

// signInLogEvery throttles the refusal log line (per reason) and the
// other-account event.
const signInLogEvery = 10 * time.Minute

// NewSignInLink makes a one-time sign-in link (contracts §26.8.2) for a
// browser of bwfd's own account. The returned URL is a secret: the caller
// hands it to a browser and keeps it nowhere else.
func (s *Server) NewSignInLink() (url string, expires time.Time, err error) {
	return s.NewSignInLinkFor(-1)
}

// NewSignInLinkFor is NewSignInLink for a link that only a browser of the
// account uid may use: the account that asked for it over the local API
// (its socket peer). bwfd may run as a service account of its own, while
// the person and the browser run as theirs. A negative uid means bwfd's
// own account. Only Linux checks the browser's account (peer_linux.go).
func (s *Server) NewSignInLinkFor(uid int) (url string, expires time.Time, err error) {
	if s.firstRun() {
		return "", time.Time{}, ErrSetupNeeded
	}
	origin, err := s.linkOrigin()
	if err != nil {
		return "", time.Time{}, err
	}
	tok := randomToken()
	expires = s.now().Add(SignInLinkLifetime)
	s.sessions.addLink(signInLink{hash: sha256.Sum256([]byte(tok)), origin: origin, uid: uid, expires: expires})
	s.log.Info("web UI: a one-time sign-in link was made", "expires_at", expires.UTC().Format(time.RFC3339))
	return origin + "/signin?token=" + tok, expires, nil
}

// linkOrigin is the origin a link is bound to: the server's scheme and the
// address it listens on now, when that is a loopback literal; a wildcard
// address (":8420", "0.0.0.0", "[::]") becomes 127.0.0.1, which such a
// listener accepts.
func (s *Server) linkOrigin() (string, error) {
	s.listenMu.Lock()
	var addr string
	if len(s.addresses) > 0 {
		addr = s.addresses[0]
	}
	s.listenMu.Unlock()
	if addr == "" {
		return "", ErrNotListening
	}
	host, err := loopbackHost(addr)
	if err != nil {
		return "", err
	}
	return s.scheme() + "://" + host, nil
}

// loopbackHost turns a listening address into the host:port of a loopback
// URL, or ErrNotLocal.
func loopbackHost(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", ErrNotLocal
	}
	if host == "" {
		return net.JoinHostPort("127.0.0.1", port), nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" {
		return "", ErrNotLocal
	}
	ip = ip.Unmap()
	switch {
	case ip.IsUnspecified():
		return net.JoinHostPort("127.0.0.1", port), nil
	case ip.IsLoopback():
		return net.JoinHostPort(ip.String(), port), nil
	}
	return "", ErrNotLocal
}

// requestOrigin is the origin a request was sent to, in the form a link
// stores ("scheme://host:port"): the Host header lower-cased, with the
// scheme's default port added when the header has none. Browsers and
// curl leave the default port out of Host (a UI on 127.0.0.1:443 or
// 127.0.0.1:80 is sent "Host: 127.0.0.1"), while a link's origin always
// names its port. A Host that does not parse gives "", which matches no
// link.
func requestOrigin(scheme, hostHeader string) string {
	h := strings.ToLower(hostHeader)
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		// No port: "127.0.0.1" or "[::1]".
		host, port = h, "80"
		if scheme == "https" {
			port = "443"
		}
		switch {
		case strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]"):
			host = host[1 : len(host)-1]
		case strings.Contains(host, ":"):
			return "" // an IPv6 address without brackets
		}
	}
	if host == "" || port == "" || strings.ContainsAny(host, "[]") {
		return ""
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// addLink stores a link, dropping expired ones and, beyond the bound, the
// oldest.
func (st *sessionStore) addLink(l signInLink) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropExpiredLinks(st.now())
	if len(st.links) >= maxSignInLinks {
		st.links = st.links[len(st.links)-maxSignInLinks+1:]
	}
	st.links = append(st.links, l)
}

// linkOrigin returns the origin and the requesting account of the
// unexpired link with this hash, without using it up.
func (st *sessionStore) linkOrigin(h [32]byte) (string, int, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropExpiredLinks(st.now())
	for _, l := range st.links {
		if l.hash == h {
			return l.origin, l.uid, true
		}
	}
	return "", 0, false
}

// takeLink uses up the unexpired link with this hash; false when there is
// none (expired, used, voided or never made). Of two requests with the
// same token, one wins.
func (st *sessionStore) takeLink(h [32]byte) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropExpiredLinks(st.now())
	for i, l := range st.links {
		if l.hash == h {
			st.links = append(st.links[:i:i], st.links[i+1:]...)
			return true
		}
	}
	return false
}

// voidLinks forgets every link (a password change, logout-all, the
// server stopping).
func (st *sessionStore) voidLinks() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.links = nil
}

// dropExpiredLinks removes the links whose expiry has passed. The caller
// holds st.mu.
func (st *sessionStore) dropExpiredLinks(now time.Time) {
	kept := st.links[:0]
	for _, l := range st.links {
		if now.Before(l.expires) {
			kept = append(kept, l)
		}
	}
	clear(st.links[len(kept):])
	st.links = kept
}

// signInDoneData is signin_done.html's Data.
type signInDoneData struct{ Next string }

// signinPage is GET /signin?token=... (contracts §26.8.3). It is a public
// route: the checks below are its authentication. It charges no
// rate-limit bucket: a 256-bit token cannot be guessed, and charging would
// let any page that makes the browser load the URL delay the owner's
// password sign-in.
func (s *Server) signinPage(w http.ResponseWriter, r *http.Request, _ *reqCtx) {
	// 1. First run: no link exists; the setup page asks for the setup
	// token.
	if s.firstRun() {
		s.redirect(w, r, "/setup")
		return
	}
	from := sourceKey(r.RemoteAddr)
	refuse := func(reason string) { s.refuseSignIn(w, r, reason, from) }

	// 2. Only a top-level navigation (a HEAD or a subresource load is
	// refused without using the link up). Sec-Fetch-Site is not checked:
	// a launch from another program should arrive as "none", but no test
	// here can show what each browser sends.
	if r.Method != http.MethodGet {
		refuse(refusedNotNav)
		return
	}
	if m := r.Header.Get("Sec-Fetch-Mode"); m != "" && m != "navigate" {
		refuse(refusedNotNav)
		return
	}
	// 3. Shape: exactly one parameter, token, of 43 base64url characters
	// that decode to 32 bytes.
	q := r.URL.Query()
	toks := q["token"]
	if len(q) != 1 || len(toks) != 1 || !tokenShape(toks[0]) {
		refuse(refusedShape)
		return
	}
	h := sha256.Sum256([]byte(toks[0]))
	// 4. Origin: the request's scheme, host and port are the link's (a
	// Host without a port means the scheme's default port). A missing
	// link is reported as such.
	origin, uid, ok := s.sessions.linkOrigin(h)
	if !ok {
		refuse(refusedExpired)
		return
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if requestOrigin(scheme, r.Host) != origin {
		refuse(refusedOrigin)
		return
	}
	// 5. Peer: both ends of the connection are loopback, and (Linux) the
	// browser runs as the account that asked for the link.
	if reason := s.checkSignInPeer(r, uid); reason != "" {
		refuse(reason)
		return
	}
	// 6. Use the link up; of two concurrent requests one wins.
	if !s.sessions.takeLink(h) {
		refuse(refusedExpired)
		return
	}
	// 7. A new signed-in session (new cookie and CSRF token), with no
	// "password just entered" credit: actions that need the password
	// still ask for it.
	s.sessions.delete(s.sessionOf(r))
	sess, cookie := s.sessions.create(time.Time{})
	s.setCookie(w, cookie)
	s.log.Info("web UI sign-in with a one-time link", "from", from)
	// 8. 200 with an immediate refresh, not a 303: the refresh is a
	// navigation the page starts, so the new SameSite=Strict cookie is
	// sent with it in every browser. No Referer leaves this page, whose
	// URL holds the spent token.
	next := s.afterSignIn()
	p := s.newPage(&reqCtx{sess: sess}, "Signed in", "")
	p.RefreshTo = next
	p.Data = signInDoneData{Next: next}
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, http.StatusOK, "signin_done.html", p)
}

// tokenShape reports whether t is 43 base64url characters encoding 32
// bytes.
func tokenShape(t string) bool {
	if len(t) != tokenLen {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(t)
	return err == nil && len(b) == 32
}

// checkSignInPeer returns "" when the connection may use a link, else the
// refusal reason. The remote and the local address must be loopback (a
// box listens on every address: a LAN client cannot use a link); then
// the peer check of the system, or the test hook, applies.
func (s *Server) checkSignInPeer(r *http.Request, uid int) string {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !remote.Addr().Unmap().IsLoopback() {
		return refusedNotLocal
	}
	la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if la == nil {
		return refusedNotLocal
	}
	local, err := netip.ParseAddrPort(la.String())
	if err != nil || !local.Addr().Unmap().IsLoopback() {
		return refusedNotLocal
	}
	check := samePeerAccount
	if s.cfg.SignInPeerCheck != nil {
		check = s.cfg.SignInPeerCheck
	}
	if err := check(remote, local, uid); err != nil {
		return refusedOtherAcct
	}
	return ""
}

// refuseSignIn answers a refused link: a 303 to Home when the browser is
// signed in already (the back button, a second click), else the sign-in
// page with one text for every reason (403). The reason is logged at most
// once per 10 minutes; another account's attempt is also an event.
func (s *Server) refuseSignIn(w http.ResponseWriter, r *http.Request, reason, from string) {
	s.noteSignInRefusal(reason, from)
	sess := s.sessionOf(r)
	if sess != nil && sess.authenticated {
		s.redirect(w, r, "/")
		return
	}
	c := s.ensureAnon(w, &reqCtx{sess: sess})
	p := s.newPage(c, "Sign in", "")
	p.Error = signInRefusalText
	s.render(w, http.StatusForbidden, "login.html", p)
}

// noteSignInRefusal logs a refusal at most once per reason per 10
// minutes, never with the token or the URL.
func (s *Server) noteSignInRefusal(reason, from string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	now := s.now()
	if s.signInLogs == nil {
		s.signInLogs = map[string]time.Time{}
	}
	if last, ok := s.signInLogs[reason]; ok && now.Sub(last) < signInLogEvery {
		return
	}
	s.signInLogs[reason] = now
	s.log.Warn("web UI: a one-time sign-in link was refused", "reason", reason, "from", from)
	if reason == refusedOtherAcct {
		s.event("A one-time sign-in link was used by another account on this computer and refused.")
	}
}
