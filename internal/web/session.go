package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Sessions (contracts §20.6), all in memory: a restart signs everyone out,
// and no session activity ever writes state.json.
//
// Only signed-in sessions are stored. The anonymous session that carries
// the CSRF token of the sign-in and setup forms is stateless: its cookie
// is a random nonce and the time it was made, signed with a key bwfd
// makes at start, and its CSRF token is derived from the nonce. So a
// client that fetches /login many times cannot push another browser's
// sign-in form out of a store (M6 review).

const (
	// cookieName is the session cookie over HTTPS; plainCookieName over
	// plain HTTP (a device's UI on loopback, contracts §25.1.2), where a
	// browser refuses a Secure or __Host- cookie.
	cookieName      = "__Host-bwf_session"
	plainCookieName = "bwf_session"

	anonAbsolute = time.Hour
	authIdle     = 30 * time.Minute
	authAbsolute = 12 * time.Hour
	maxAuth      = 32
	// recentAuth is how long after entering the password the wizard shows
	// the recovery sheet without asking again.
	recentAuth = 5 * time.Minute
	// sheetGrantTTL and maxGrantChallenges bound the sheet confirmation: a
	// session that passed the sheet's gate (the password, or the wizard
	// exemption) may ask for confirmation words for 30 minutes (a
	// challenge's own lifetime), at most 3 times; then the password is
	// asked again. The confirm answer marks each wrong word, so without
	// this bound a signed-in session could guess the key word by word.
	sheetGrantTTL      = 30 * time.Minute
	maxGrantChallenges = 3
)

var janitorInterval = time.Minute

// session is one browser session. The cookie value itself is not kept:
// the store is keyed by its SHA-256.
type session struct {
	key           [32]byte
	authenticated bool
	createdAt     time.Time
	lastSeenAt    time.Time
	authAt        time.Time // last time a password or the setup token was entered
	csrf          string    // 32 random bytes, base64url
	flash         string    // at most one pending message
	// The recovery sheet's gate (contracts §20.6).
	sheetGrantAt    time.Time // when the session last passed the sheet's gate
	grantChallenges int       // challenges asked for since then
	challengeID     string    // the confirmation challenge given to this session
	// plain: made over plain HTTP; used only over plain HTTP (and an
	// HTTPS session only over HTTPS), see sessionOf.
	plain bool
}

type sessionStore struct {
	mu   sync.Mutex
	now  func() time.Time
	byID map[[32]byte]*session // signed-in sessions only
	// anonKey signs anonymous cookies and derives their CSRF tokens.
	anonKey [32]byte
	// links are the unexpired one-time sign-in links, oldest first
	// (contracts §26.8.2; signin.go). Only their SHA-256 is kept.
	links []signInLink
	// grants are the setup grants made by setup links, keyed by the
	// anonymous session's key (contracts §28.2.3; signin.go).
	grants map[[32]byte]setupGrant
}

func newSessionStore(now func() time.Time) *sessionStore {
	st := &sessionStore{now: now, byID: map[[32]byte]*session{}}
	if _, err := rand.Read(st.anonKey[:]); err != nil {
		panic("web: crypto/rand failed: " + err.Error())
	}
	return st
}

// anonPrefix starts an anonymous cookie: "a.<nonce and time>.<mac>".
const anonPrefix = "a."

func (st *sessionStore) mac(parts ...[]byte) []byte {
	m := hmac.New(sha256.New, st.anonKey[:])
	for _, p := range parts {
		m.Write(p)
		m.Write([]byte{0})
	}
	return m.Sum(nil)
}

// newAnon makes an anonymous session and its cookie value.
func (st *sessionStore) newAnon() (*session, string) {
	var body [24]byte // 16 bytes nonce, 8 bytes unix seconds
	if _, err := rand.Read(body[:16]); err != nil {
		panic("web: crypto/rand failed: " + err.Error())
	}
	binary.BigEndian.PutUint64(body[16:], uint64(st.now().Unix()))
	b64 := base64.RawURLEncoding
	cookie := anonPrefix + b64.EncodeToString(body[:]) + "." + b64.EncodeToString(st.mac([]byte("cookie"), body[:]))
	return st.anon(cookie), cookie
}

// anon returns the anonymous session of a cookie value, or nil when the
// value is not one this server signed or is older than an hour.
func (st *sessionStore) anon(cookie string) *session {
	rest, ok := strings.CutPrefix(cookie, anonPrefix)
	if !ok {
		return nil
	}
	bodyText, macText, ok := strings.Cut(rest, ".")
	if !ok {
		return nil
	}
	b64 := base64.RawURLEncoding
	body, err1 := b64.DecodeString(bodyText)
	got, err2 := b64.DecodeString(macText)
	if err1 != nil || err2 != nil || len(body) != 24 || !hmac.Equal(got, st.mac([]byte("cookie"), body)) {
		return nil
	}
	created := time.Unix(int64(binary.BigEndian.Uint64(body[16:])), 0)
	now := st.now()
	if now.Sub(created) >= anonAbsolute || created.After(now.Add(time.Minute)) {
		return nil
	}
	return &session{
		key:        keyOf(cookie),
		createdAt:  created,
		lastSeenAt: now,
		csrf:       b64.EncodeToString(st.mac([]byte("csrf"), body[:16])),
	}
}

// randomToken returns 32 random bytes as base64url without padding (43
// characters).
func randomToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("web: crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func keyOf(cookie string) [32]byte { return sha256.Sum256([]byte(cookie)) }

// expired reports whether a stored (signed-in) session has passed its
// idle or absolute limit.
func (sess *session) expired(now time.Time) bool {
	return now.Sub(sess.lastSeenAt) >= authIdle || now.Sub(sess.createdAt) >= authAbsolute
}

// get returns the live session for a cookie value and marks it seen; nil
// if there is none. An anonymous cookie gives its stateless session.
func (st *sessionStore) get(cookie string) *session {
	if cookie == "" {
		return nil
	}
	if strings.HasPrefix(cookie, anonPrefix) {
		return st.anon(cookie)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	k := keyOf(cookie)
	sess, ok := st.byID[k]
	if !ok {
		return nil
	}
	if sess.expired(now) {
		delete(st.byID, k)
		return nil
	}
	sess.lastSeenAt = now
	cp := *sess
	return &cp
}

// create makes a signed-in session and returns it with its cookie value.
// authAt is when a password or the setup token was entered for it; zero
// for a session opened by a one-time sign-in link, in which no password
// was typed (contracts §26.8.3 step 7). The least recently used session
// is evicted beyond the cap.
func (st *sessionStore) create(authAt time.Time, plain bool) (*session, string) {
	cookie := randomToken()
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	var oldest *session
	for _, s := range st.byID {
		if oldest == nil || s.lastSeenAt.Before(oldest.lastSeenAt) {
			oldest = s
		}
	}
	if len(st.byID) >= maxAuth && oldest != nil {
		delete(st.byID, oldest.key)
	}
	sess := &session{
		key:           keyOf(cookie),
		authenticated: true,
		createdAt:     now,
		lastSeenAt:    now,
		authAt:        authAt,
		csrf:          randomToken(),
		plain:         plain,
	}
	st.byID[sess.key] = sess
	cp := *sess
	return &cp, cookie
}

// delete removes a session.
func (st *sessionStore) delete(sess *session) {
	if sess == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.byID, sess.key)
}

// revokeAll removes every session and returns how many were signed in.
func (st *sessionStore) revokeAll() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	n := 0
	for _, s := range st.byID {
		if s.authenticated && !s.expired(st.now()) {
			n++
		}
	}
	st.byID = map[[32]byte]*session{}
	return n
}

// revokeOthers removes every signed-in session but keep.
func (st *sessionStore) revokeOthers(keep *session) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for k, s := range st.byID {
		if s.authenticated && (keep == nil || k != keep.key) {
			delete(st.byID, k)
		}
	}
}

// signedIn counts the live signed-in sessions.
func (st *sessionStore) signedIn() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	n := 0
	now := st.now()
	for _, s := range st.byID {
		if s.authenticated && !s.expired(now) {
			n++
		}
	}
	return n
}

// setFlash stores a message for the session's next page.
func (st *sessionStore) setFlash(sess *session, msg string) {
	if sess == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if s, ok := st.byID[sess.key]; ok {
		s.flash = msg
	}
}

// takeFlash returns and clears the session's pending message.
func (st *sessionStore) takeFlash(sess *session) string {
	if sess == nil {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.byID[sess.key]
	if !ok {
		return ""
	}
	msg := s.flash
	s.flash = ""
	return msg
}

// grantSheet records that the session passed the sheet's gate now.
func (st *sessionStore) grantSheet(sess *session) {
	st.update(sess, func(s *session) {
		s.sheetGrantAt, s.grantChallenges = st.now(), 0
	})
}

// canChallenge reports whether the session may ask for confirmation words
// without the password (its grant is live and not used up).
func (st *sessionStore) canChallenge(sess *session) bool {
	ok := false
	st.update(sess, func(s *session) { ok = s.grantLive(st.now()) })
	return ok
}

// takeChallenge uses one challenge of the session's grant; false when
// there is none left.
func (st *sessionStore) takeChallenge(sess *session) bool {
	ok := false
	st.update(sess, func(s *session) {
		if s.grantLive(st.now()) {
			s.grantChallenges++
			ok = true
		}
	})
	return ok
}

func (sess *session) grantLive(now time.Time) bool {
	return !sess.sheetGrantAt.IsZero() && now.Sub(sess.sheetGrantAt) <= sheetGrantTTL && sess.grantChallenges < maxGrantChallenges
}

// setChallenge records the challenge given to the session.
func (st *sessionStore) setChallenge(sess *session, id string) {
	st.update(sess, func(s *session) { s.challengeID = id })
}

// ownsChallenge reports, in constant time, whether id is the challenge
// given to the session.
func (st *sessionStore) ownsChallenge(sess *session, id string) bool {
	ok := false
	st.update(sess, func(s *session) {
		ok = s.challengeID != "" && subtle.ConstantTimeCompare([]byte(s.challengeID), []byte(id)) == 1
	})
	return ok
}

// update applies fn to the stored session, if it still exists.
func (st *sessionStore) update(sess *session, fn func(*session)) {
	if sess == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if s, ok := st.byID[sess.key]; ok {
		fn(s)
	}
}

// sweep removes expired sessions and expired sign-in links.
func (st *sessionStore) sweep() {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	for k, s := range st.byID {
		if s.expired(now) {
			delete(st.byID, k)
		}
	}
	st.dropExpiredLinks(now)
}

// startJanitor sweeps every minute until the returned stop is called.
func (st *sessionStore) startJanitor() (stop func()) {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(janitorInterval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				st.sweep()
			}
		}
	}()
	return func() { close(done) }
}

// csrfOK compares a form's token with the session's in constant time.
func csrfOK(sess *session, token string) bool {
	return sess != nil && token != "" && subtle.ConstantTimeCompare([]byte(sess.csrf), []byte(token)) == 1
}

// sessionCookie is the session cookie name for r: __Host-bwf_session
// over HTTPS, bwf_session over plain HTTP (contracts §25.1.2; a box's
// loopback plain HTTP too). Only this name is read, so a cookie of the
// other mode is ignored.
func (s *Server) sessionCookie(r *http.Request) string {
	if s.reqPlain(r) {
		return plainCookieName
	}
	return cookieName
}

// setCookie sends the session cookie: HttpOnly, SameSite=Strict,
// host-only, for /, without Expires (a browser-session cookie). Over
// HTTPS it is also Secure, and the __Host- prefix makes the browser
// refuse it otherwise. Over plain HTTP (on loopback) it cannot be
// Secure: a browser drops a Secure cookie set over HTTP.
func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: s.sessionCookie(r), Value: value, Path: "/",
		Secure: !s.reqPlain(r), HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// clearCookie expires the session cookie.
func (s *Server) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: s.sessionCookie(r), Value: "", Path: "/", MaxAge: -1,
		Secure: !s.reqPlain(r), HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// newSession makes a signed-in session in r's mode (plain or HTTPS).
func (s *Server) newSession(r *http.Request, authAt time.Time) (*session, string) {
	return s.sessions.create(authAt, s.reqPlain(r))
}

// sessionOf returns the request's live session, or nil. A signed-in
// session is used only in the mode it was made in: a box's plain-HTTP
// session (loopback) never signs in an HTTPS request, nor the reverse.
func (s *Server) sessionOf(r *http.Request) *session {
	c, err := r.Cookie(s.sessionCookie(r))
	if err != nil {
		return nil
	}
	sess := s.sessions.get(c.Value)
	if sess != nil && sess.authenticated && sess.plain != s.reqPlain(r) {
		return nil
	}
	return sess
}
