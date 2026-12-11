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

	"github.com/backupwithfriends/bwf/internal/localapi"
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
// web_not_local, conflict and bad_request (contracts §26.8.1, §28.2.1).
var (
	// ErrBadNext: the link's destination is not a page of this web UI
	// (localapi.ValidLinkNext).
	ErrBadNext = errors.New(localapi.BadLinkNextText)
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
// bound to ("http://127.0.0.1:8420"), the account that asked for it, its
// expiry, its kind and its destination.
type signInLink struct {
	hash    [32]byte
	origin  string
	uid     int // the requesting account's user id; -1: bwfd's own
	expires time.Time
	// setup: minted while no admin password existed (state S0); it leads
	// to choosing the first password, never to a signed-in session
	// (contracts §28.2.2). Fixed at minting.
	setup bool
	// next: the page to open afterwards ("" for the default), checked
	// with localapi.ValidLinkNext. It is never in the URL.
	next string
}

// SetupGrantLifetime is how long a setup grant (made by a setup link)
// lets its browser choose the first password without the setup token
// (contracts §28.2.3).
const SetupGrantLifetime = 10 * time.Minute

// maxSetupGrants bounds the stored grants; making another drops the one
// that ends first.
const maxSetupGrants = 4

// setupGrant lets one anonymous session choose the first admin password
// without the setup token. Anonymous sessions are stateless (session.go),
// so grants are kept in the session store, keyed by the hash of the
// anonymous cookie.
type setupGrant struct {
	until time.Time
	next  string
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
	// setupRefusalText is the refusal while no password exists (S0): the
	// page then is the setup page, with the token field.
	setupRefusalText = "This link has expired or was already used. Choose Open bwf in the tray again, or enter the setup token."
)

// signInLogEvery throttles the refusal log line (per reason) and the
// other-account event.
const signInLogEvery = 10 * time.Minute

// NewSignInLink makes a one-time link (contracts §26.8.2, §28.2.2) for a
// browser of bwfd's own account, to the default page. The returned URL is
// a secret: the caller hands it to a browser and keeps it nowhere else.
func (s *Server) NewSignInLink() (url string, expires time.Time, setup bool, err error) {
	return s.NewSignInLinkFor(-1, "")
}

// NewSignInLinkFor is NewSignInLink for a link that only a browser of the
// account uid may use: the account that asked for it over the local API
// (its socket peer). bwfd may run as a service account of its own, while
// the person and the browser run as theirs. A negative uid means bwfd's
// own account. Only Linux checks the browser's account (peer_linux.go).
//
// next is the page to open afterwards ("" for the default); it must pass
// localapi.ValidLinkNext, else ErrBadNext. While no admin password exists
// (S0) the link is a setup link (setup true): it leads to choosing the
// first password. The kind is fixed now: a link made after a password
// exists can never choose one (contracts §28.2.6).
func (s *Server) NewSignInLinkFor(uid int, next string) (url string, expires time.Time, setup bool, err error) {
	if !localapi.ValidLinkNext(next) {
		return "", time.Time{}, false, ErrBadNext
	}
	origin, err := s.linkOrigin()
	if err != nil {
		return "", time.Time{}, false, err
	}
	setup = s.firstRun()
	tok := randomToken()
	expires = s.now().Add(SignInLinkLifetime)
	s.sessions.addLink(signInLink{hash: sha256.Sum256([]byte(tok)), origin: origin, uid: uid, expires: expires, setup: setup, next: next})
	if setup {
		s.log.Info("web UI: a one-time setup link was made", "expires_at", expires.UTC().Format(time.RFC3339))
	} else {
		s.log.Info("web UI: a one-time sign-in link was made", "expires_at", expires.UTC().Format(time.RFC3339))
	}
	return origin + "/signin?token=" + tok, expires, setup, nil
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
	scheme := s.scheme()
	if s.localPlain {
		// A box's link opens over its loopback plain HTTP: no
		// certificate warning (Config.LocalPlainHTTP).
		scheme = "http"
	}
	return scheme + "://" + host, nil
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

// takeLink uses up the unexpired link with this hash and returns it;
// false when there is none (expired, used, voided or never made). Of two
// requests with the same token, one wins.
func (st *sessionStore) takeLink(h [32]byte) (signInLink, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropExpiredLinks(st.now())
	for i, l := range st.links {
		if l.hash == h {
			st.links = append(st.links[:i:i], st.links[i+1:]...)
			return l, true
		}
	}
	return signInLink{}, false
}

// voidLinks forgets every link and every setup grant (any password set,
// logout-all, the server stopping; contracts §28.2.2).
func (st *sessionStore) voidLinks() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.links = nil
	st.grants = nil
}

// addGrant gives the anonymous session with this key a setup grant
// until the given time. Beyond the bound the grant that ends first is
// dropped; a grant whose cookie can no longer be valid (older than an
// anonymous session lives) is dropped too. An expired grant is otherwise
// kept, so that /setup can say the link has expired.
func (st *sessionStore) addGrant(key [32]byte, g setupGrant) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.grants == nil {
		st.grants = map[[32]byte]setupGrant{}
	}
	now := st.now()
	for k, old := range st.grants {
		if now.Sub(old.until) >= anonAbsolute {
			delete(st.grants, k)
		}
	}
	for len(st.grants) >= maxSetupGrants {
		var first [32]byte
		var firstUntil time.Time
		for k, old := range st.grants {
			if firstUntil.IsZero() || old.until.Before(firstUntil) {
				first, firstUntil = k, old.until
			}
		}
		delete(st.grants, first)
	}
	st.grants[key] = g
}

// grantState is a session's setup grant: live (ok), expired, or none.
type grantState int

const (
	grantNone grantState = iota
	grantLive
	grantExpired
)

// grantOf returns the session's setup grant and its state.
func (st *sessionStore) grantOf(sess *session) (setupGrant, grantState) {
	if sess == nil {
		return setupGrant{}, grantNone
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	g, ok := st.grants[sess.key]
	switch {
	case !ok:
		return setupGrant{}, grantNone
	case st.now().Before(g.until):
		return g, grantLive
	}
	return g, grantExpired
}

// dropGrant forgets the session's setup grant.
func (st *sessionStore) dropGrant(sess *session) {
	if sess == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.grants, sess.key)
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

// signInDoneData is signin_done.html's Data. Setup: a setup link was
// used, and Next is /setup.
type signInDoneData struct {
	Next  string
	Setup bool
}

// signinPage is GET /signin?token=... (contracts §26.8.3). It is a public
// route: the checks below are its authentication. It charges no
// rate-limit bucket: a 256-bit token cannot be guessed, and charging would
// let any page that makes the browser load the URL delay the owner's
// password sign-in.
func (s *Server) signinPage(w http.ResponseWriter, r *http.Request, _ *reqCtx) {
	// 1. (Removed by contracts §28.2.3: in first run a setup link exists.)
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
	// The transport itself: a box's local plain-HTTP connection has no
	// TLS, its TLS connections always have.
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
	link, ok := s.sessions.takeLink(h)
	if !ok {
		refuse(refusedExpired)
		return
	}
	if link.setup {
		s.useSetupLink(w, r, link, from)
		return
	}
	// 7. A new signed-in session (new cookie and CSRF token), with no
	// "password just entered" credit: actions that need the password
	// still ask for it.
	s.sessions.delete(s.sessionOf(r))
	sess, cookie := s.newSession(r, time.Time{})
	s.setCookie(w, r, cookie)
	s.log.Info("web UI sign-in with a one-time link", "from", from)
	// 8. 200 with an immediate refresh, not a 303: the refresh is a
	// navigation the page starts, so the new SameSite=Strict cookie is
	// sent with it in every browser. No Referer leaves this page, whose
	// URL holds the spent token.
	next := link.next
	if next == "" {
		next = s.afterSignIn()
	}
	p := s.newPage(&reqCtx{sess: sess}, "Signed in", "")
	p.RefreshTo = next
	p.Data = signInDoneData{Next: next}
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, http.StatusOK, "signin_done.html", p)
}

// useSetupLink is step 7 of contracts §28.2.3: a setup link, minted while
// no password existed. If one exists now (a race with the setup token or
// bwf web password, which also void the links), the link is refused.
// Otherwise a new anonymous session (new cookie and CSRF token) gets a
// setup grant: it may choose the first password on /setup without the
// token. It is not signed in.
func (s *Server) useSetupLink(w http.ResponseWriter, r *http.Request, link signInLink, from string) {
	if !s.firstRun() {
		s.refuseSignIn(w, r, refusedExpired, from)
		return
	}
	old := s.sessionOf(r)
	s.sessions.delete(old)
	s.sessions.dropGrant(old)
	sess, cookie := s.sessions.newAnon()
	s.sessions.addGrant(sess.key, setupGrant{until: s.now().Add(SetupGrantLifetime), next: link.next})
	s.setCookie(w, r, cookie)
	s.log.Info("web UI: a one-time setup link was used", "from", from)
	p := s.newPage(&reqCtx{sess: sess}, "Choose a password", "")
	p.RefreshTo = "/setup"
	p.Data = signInDoneData{Next: "/setup", Setup: true}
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
	c := s.ensureAnon(w, r, &reqCtx{sess: sess})
	if s.firstRun() {
		// No password yet: the setup page with the token field.
		s.renderSetup(w, http.StatusForbidden, c, false, "", setupRefusalText)
		return
	}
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
