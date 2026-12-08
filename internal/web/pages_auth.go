package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"
)

// First-run setup, sign-in and sign-out (contracts §20.5 to §20.7).

// failLog throttles the failed sign-in Warn line: at most one per source
// per 10 minutes.
type failLog struct {
	loggedAt time.Time
	count    int
}

const failLogEvery = 10 * time.Minute

// noteFailure counts a failed password or token attempt and logs it at
// most once per source per 10 minutes. Never the password or token.
func (s *Server) noteFailure(src string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	now := s.now()
	f := s.failLogs[src]
	f.count++
	if f.loggedAt.IsZero() || now.Sub(f.loggedAt) >= failLogEvery {
		s.log.Warn("web UI: failed sign-in attempts", "from", src, "count", f.count)
		f.loggedAt, f.count = now, 0
	}
	if len(s.failLogs) > maxSources {
		clear(s.failLogs)
	}
	s.failLogs[src] = f
}

// charge takes one attempt from the rate limits; when they are empty it
// answers 429 and returns false. It runs before any password or token is
// checked or hashed.
func (s *Server) charge(w http.ResponseWriter, r *http.Request, c *reqCtx) (string, bool) {
	src := sourceKey(r.RemoteAddr)
	ok, wait := s.limits.take(src)
	if ok {
		return src, true
	}
	secs := int(math.Ceil(wait.Seconds()))
	mins := int(math.Ceil(wait.Minutes()))
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	var sess *session
	if c != nil {
		sess = c.sess
	}
	s.renderError(w, r, sess, http.StatusTooManyRequests, fmt.Sprintf(
		"Too many attempts. Try again in %s. If someone else is trying passwords on your network, set a new password on the box with: bwf web password",
		plural(max(mins, 1), "minute")))
	return src, false
}

// ensureAnon returns the request's session, making an anonymous one (and
// setting its cookie) when there is none, so that the form can carry a
// CSRF token.
func (s *Server) ensureAnon(w http.ResponseWriter, c *reqCtx) *reqCtx {
	if c.sess != nil {
		return c
	}
	sess, cookie := s.sessions.newAnon()
	s.setCookie(w, cookie)
	return &reqCtx{sess: sess}
}

// signIn replaces the request's session by a new signed-in one (new cookie
// and CSRF token: no session fixation).
func (s *Server) signIn(w http.ResponseWriter, c *reqCtx) *reqCtx {
	s.sessions.delete(c.sess)
	sess, cookie := s.sessions.create(s.now())
	s.setCookie(w, cookie)
	return &reqCtx{sess: sess}
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	c = s.ensureAnon(w, c)
	p := s.newPage(c, "Set up this box", "")
	s.render(w, http.StatusOK, "setup.html", p)
}

func (s *Server) setupPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	fail := func(status int, msg string) {
		p := s.newPage(c, "Set up this box", "")
		p.Error = msg
		s.render(w, status, "setup.html", p)
	}
	// The password policy first: it checks no secret, so a too-short or
	// mismatched password costs no attempt (only the token check is
	// charged, §20.5).
	pw := r.PostFormValue("password")
	if err := checkPolicy(pw, r.PostFormValue("password2")); err != nil {
		fail(http.StatusBadRequest, err.Error()+".")
		return
	}
	src, ok := s.charge(w, r, c)
	if !ok {
		return
	}
	if !s.setupTokenOK(r.PostFormValue("token")) {
		s.noteFailure(src)
		fail(http.StatusForbidden, "The setup token is not right. Copy it from the bwfd log, or run: bwf web token")
		return
	}
	h, err := s.hash(r.Context(), pw)
	if err != nil {
		s.renderError(w, r, c.sess, http.StatusServiceUnavailable, "The box is busy; try again in a moment.")
		return
	}
	now := s.now()
	err = s.admin.UpdateAdmin(func(a *AdminRecord) error {
		if a.PasswordHash != "" {
			return errPasswordExists
		}
		a.PasswordHash, a.PasswordSetAt = h, now
		return nil
	})
	if errors.Is(err, errPasswordExists) {
		s.redirect(w, r, "/login")
		return
	}
	if err != nil {
		fail(http.StatusInternalServerError, "The password could not be stored: "+err.Error())
		return
	}
	s.voidSetupToken()
	s.limits.succeeded(src)
	s.event("The web UI admin password was set.")
	s.log.Info("web UI sign-in", "from", src)
	s.signIn(w, c)
	s.redirect(w, r, "/welcome")
}

var errPasswordExists = errors.New("an admin password is already set")

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	if c.sess != nil && c.sess.authenticated {
		s.redirect(w, r, "/")
		return
	}
	c = s.ensureAnon(w, c)
	p := s.newPage(c, "Sign in", "")
	s.render(w, http.StatusOK, "login.html", p)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	src, ok := s.charge(w, r, c)
	if !ok {
		return
	}
	good, err := s.checkPassword(r.Context(), r.PostFormValue("password"))
	if err != nil {
		s.renderError(w, r, c.sess, http.StatusServiceUnavailable, "The box is busy; try again in a moment.")
		return
	}
	if !good {
		s.noteFailure(src)
		p := s.newPage(c, "Sign in", "")
		p.Error = "That password is not right."
		s.render(w, http.StatusForbidden, "login.html", p)
		return
	}
	s.limits.succeeded(src)
	s.log.Info("web UI sign-in", "from", src)
	s.signIn(w, c)
	s.redirect(w, r, s.afterSignIn())
}

// afterSignIn is where a new signed-in session goes first: the wizard
// while it is not done, else Home (the password sign-in and the one-time
// link, contracts §26.8.3).
func (s *Server) afterSignIn() string {
	if s.admin.Admin().WizardDoneAt.IsZero() {
		return "/welcome"
	}
	return "/"
}

func (s *Server) logoutPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.sessions.delete(c.sess)
	s.clearCookie(w)
	s.log.Info("web UI sign-out", "from", sourceKey(r.RemoteAddr))
	s.redirect(w, r, "/login")
}

// reauth checks the admin password typed again into a form (field
// "password" or the named one). It charges the rate limits first. On
// failure it has answered with the page from fail, or a 429/503.
func (s *Server) reauth(w http.ResponseWriter, r *http.Request, c *reqCtx, field string, fail func(status int, msg string)) bool {
	src, ok := s.charge(w, r, c)
	if !ok {
		return false
	}
	good, err := s.checkPassword(r.Context(), r.PostFormValue(field))
	if err != nil {
		s.renderError(w, r, c.sess, http.StatusServiceUnavailable, "The box is busy; try again in a moment.")
		return false
	}
	if !good {
		s.noteFailure(src)
		fail(http.StatusForbidden, "That admin password is not right.")
		return false
	}
	s.limits.succeeded(src)
	return true
}
