package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

// Sessions (contracts §20.6), all in memory: a restart signs everyone out,
// and no session activity ever writes state.json.

const (
	cookieName = "__Host-bwf_session"

	anonIdle     = 15 * time.Minute
	anonAbsolute = time.Hour
	maxAnon      = 256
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
}

type sessionStore struct {
	mu   sync.Mutex
	now  func() time.Time
	byID map[[32]byte]*session
}

func newSessionStore(now func() time.Time) *sessionStore {
	return &sessionStore{now: now, byID: map[[32]byte]*session{}}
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

// expired reports whether sess has passed its idle or absolute limit.
func (sess *session) expired(now time.Time) bool {
	idle, abs := anonIdle, anonAbsolute
	if sess.authenticated {
		idle, abs = authIdle, authAbsolute
	}
	return now.Sub(sess.lastSeenAt) >= idle || now.Sub(sess.createdAt) >= abs
}

// get returns the live session for a cookie value and marks it seen; nil
// if there is none.
func (st *sessionStore) get(cookie string) *session {
	if cookie == "" {
		return nil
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

// create makes a session and returns it with its cookie value. The least
// recently used session of the same kind is evicted beyond the cap.
func (st *sessionStore) create(authenticated bool) (*session, string) {
	cookie := randomToken()
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	limit := maxAnon
	if authenticated {
		limit = maxAuth
	}
	n := 0
	var oldest *session
	for _, s := range st.byID {
		if s.authenticated == authenticated {
			n++
			if oldest == nil || s.lastSeenAt.Before(oldest.lastSeenAt) {
				oldest = s
			}
		}
	}
	if n >= limit && oldest != nil {
		delete(st.byID, oldest.key)
	}
	sess := &session{
		key:           keyOf(cookie),
		authenticated: authenticated,
		createdAt:     now,
		lastSeenAt:    now,
		csrf:          randomToken(),
	}
	if authenticated {
		sess.authAt = now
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

// sweep removes expired sessions.
func (st *sessionStore) sweep() {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	for k, s := range st.byID {
		if s.expired(now) {
			delete(st.byID, k)
		}
	}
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

// setCookie sends the session cookie: Secure, HttpOnly, SameSite=Strict,
// host-only, for /, without Expires (a browser-session cookie). The
// __Host- prefix makes the browser refuse it otherwise.
func setCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/",
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// clearCookie expires the session cookie.
func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// sessionOf returns the request's live session, or nil.
func (s *Server) sessionOf(r *http.Request) *session {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	return s.sessions.get(c.Value)
}
