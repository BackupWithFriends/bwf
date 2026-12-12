package web

import (
	"context"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

// Routes (contracts §20.8) and the per-route part of the pipeline: body
// limits, session, CSRF token, first-run gate and auth.

// access is a route's auth requirement.
type access int

const (
	// accessPublic: no session needed (static files).
	accessPublic access = iota
	// accessFirstRun: only in S0 (no admin password yet); POST needs the
	// anonymous session's CSRF token.
	accessFirstRun
	// accessLogin: the sign-in page (S1); POST needs the anonymous
	// session's token.
	accessLogin
	// accessAdmin: signed in.
	accessAdmin
)

// reqCtx is what a handler gets besides the request.
type reqCtx struct {
	sess *session // nil when there is none
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, c *reqCtx)

// routes registers every route of the server's role. Every POST needs the
// CSRF token; no GET changes anything. Both roles share the sign-in
// pages, the restore job pages, the network, web and password settings
// and diagnostics; the rest is the role's own (contracts §24.13.1: a
// route of the other role is a 404).
func (s *Server) routes(mux *http.ServeMux) {
	h := func(pattern string, acc access, fn handlerFunc) {
		mux.Handle(pattern, s.route(acc, fn))
	}
	h("GET /static/{file}", accessPublic, s.serveStatic)

	h("GET /setup", accessFirstRun, s.setupPage)
	h("POST /setup", accessFirstRun, s.setupPost)
	h("GET /login", accessLogin, s.loginPage)
	h("POST /login", accessLogin, s.loginPost)
	h("POST /logout", accessAdmin, s.logoutPost)
	// The one-time sign-in link (contracts §26.8.3): public, its own
	// checks are its authentication.
	h("GET /signin", accessPublic, s.signinPage)

	h("GET /restores/{id}", accessAdmin, s.restoreJobPage)
	h("POST /restores/{id}/cancel", accessAdmin, s.restoreCancelPost)
	h("GET /settings", accessAdmin, s.settingsPage)
	h("POST /settings/network", accessAdmin, s.settingsNetworkPost)
	h("POST /settings/web", accessAdmin, s.settingsWebPost)
	h("POST /settings/password", accessAdmin, s.settingsPasswordPost)
	h("GET /diagnostics", accessAdmin, s.diagnosticsPage)
	// The sizes of the folder picker, for app.js (contracts §32.5).
	h("GET /folders/sizes", accessAdmin, s.foldersSizesJSON)

	if s.device {
		s.deviceRoleRoutes(h)
		return
	}
	s.boxRoutes(h)
}

// boxRoutes registers the box role's own pages.
func (s *Server) boxRoutes(h func(string, access, handlerFunc)) {
	h("GET /welcome", accessAdmin, s.welcomePage)
	h("GET /welcome/role", accessAdmin, s.welcomeRolePage)
	h("POST /welcome/role", accessAdmin, s.welcomeRolePost)
	h("GET /welcome/name", accessAdmin, s.welcomeNamePage)
	h("POST /welcome/name", accessAdmin, s.welcomeNamePost)
	h("GET /welcome/folders", accessAdmin, s.welcomeFoldersPage)
	h("POST /welcome/folders", accessAdmin, s.welcomeFoldersPost)
	h("POST /welcome/folders/skip", accessAdmin, s.welcomeSkipPost)
	h("GET /welcome/sheet", accessAdmin, s.welcomeSheetPage)
	h("GET /welcome/friend", accessAdmin, s.welcomeFriendPage)
	h("POST /welcome/finish", accessAdmin, s.welcomeFinishPost)

	h("GET /{$}", accessAdmin, s.dashboardPage)
	h("GET /friends", accessAdmin, s.friendsPage)
	h("GET /friends/{id}", accessAdmin, s.friendPage)
	h("POST /friends/{id}/rename", accessAdmin, s.friendRenamePost)
	// The delete hold (contracts §21.11).
	h("POST /friends/{id}/hold", accessAdmin, s.holdPost)
	h("GET /friends/{id}/hold/approve", accessAdmin, s.holdApprovePage)
	h("POST /friends/{id}/hold/approve", accessAdmin, s.holdApprovePost)
	h("POST /friends/{id}/hold/freeze", accessAdmin, s.holdFreezePost(true))
	h("POST /friends/{id}/hold/unfreeze", accessAdmin, s.holdFreezePost(false))
	h("POST /friends/{id}/hold/put-back", accessAdmin, s.holdPutBackPost)
	h("POST /friends/{id}/sets/{set_id}/purge", accessAdmin, s.friendSetPurgePost)
	h("POST /friends/{id}/sets/{set_id}/purge/cancel", accessAdmin, s.friendSetPurgeCancelPost)
	h("GET /invite", accessAdmin, s.inviteNewPage)
	h("POST /invite", accessAdmin, s.invitePost)
	h("GET /invites/{id}", accessAdmin, s.invitePage)
	h("POST /invites/{id}/cancel", accessAdmin, s.inviteCancelPost)
	h("GET /accept", accessAdmin, s.acceptPage)
	// Where an invite link's page sends the browser (contracts §34.4):
	// public, sets no cookie, and only loads app.js, which goes on to
	// /accept with the fragment.
	h("GET /accept/link", accessPublic, s.acceptLinkPage)
	h("POST /accept", accessAdmin, s.acceptPost)

	h("GET /sets", accessAdmin, s.setsPage)
	h("GET /sets/new", accessAdmin, s.setNewPage)
	h("POST /sets/new", accessAdmin, s.setNewPost)
	h("GET /sets/{id}", accessAdmin, s.setPage)
	h("GET /sets/{id}/edit", accessAdmin, s.setEditPage)
	h("POST /sets/{id}/edit", accessAdmin, s.setEditPost)
	h("GET /sets/{id}/delete", accessAdmin, s.setDeletePage)
	h("POST /sets/{id}/delete", accessAdmin, s.setDeletePost)
	h("POST /sets/{id}/run", accessAdmin, s.setRunPost)
	h("POST /sets/{id}/resume", accessAdmin, s.setResumePost)
	h("GET /sets/{id}/snapshots", accessAdmin, s.snapshotsPage)
	h("GET /sets/{id}/restore", accessAdmin, s.restoreFormPage)
	h("POST /sets/{id}/restore", accessAdmin, s.restorePost)

	h("GET /recovery", accessAdmin, s.recoveryPage)
	h("POST /recovery/sheet", accessAdmin, s.recoverySheetPost)
	h("POST /recovery/challenge", accessAdmin, s.recoveryChallengePost)
	h("POST /recovery/confirm", accessAdmin, s.recoveryConfirmPost)
	h("GET /recovery/import", accessAdmin, s.recoveryImportPage)
	h("POST /recovery/import", accessAdmin, s.recoveryImportPost)
	h("GET /recovery/remote-sets", accessAdmin, s.recoveryRemotePage)
	h("POST /recovery/adopt", accessAdmin, s.recoveryAdoptPost)

	h("POST /settings/server", accessAdmin, s.settingsBoxPost)
	h("POST /settings/box", accessAdmin, s.settingsBoxPost) // earlier path
	h("POST /settings/forwarder", accessAdmin, s.settingsForwarderPost)
	h("POST /settings/storing", accessAdmin, s.settingsStoringPost)
	h("POST /settings/alerts", accessAdmin, s.settingsAlertsPost)
	h("POST /settings/alerts/test", accessAdmin, s.settingsAlertTestPost)
	h("POST /settings/web/acme", accessAdmin, s.settingsACMEPost)
	h("POST /settings/clients", accessAdmin, s.settingsDevicesPost)
	h("POST /settings/devices", accessAdmin, s.settingsDevicesPost) // earlier path

	// The lifecycle (contracts §22.13).
	s.lifecycleRoutes(h)
	// Devices (contracts §24.13.3).
	s.devicesRoutes(h)
}

// route wraps a handler with the per-route checks, in the order of
// contracts §20.4: body, session, CSRF token, first-run gate, auth. A
// POST that fails the session or token check is a 403 even where a GET
// would be redirected by the gate.
func (s *Server) route(acc access, fn handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if acc == accessPublic {
			fn(w, r, nil)
			return
		}
		sess := s.sessionOf(r)
		post := r.Method == http.MethodPost
		if post && !s.checkBody(w, r, sess) {
			return
		}
		first := s.firstRun()
		authed := sess != nil && sess.authenticated
		// A POST is refused (403, no effect) before any redirect: without
		// a signed-in session on an admin route, then without the
		// session's CSRF token on any route.
		if post {
			if acc == accessAdmin && !first && !authed {
				p := s.newPage(nil, "Session ended", "")
				p.Data = errorData{Status: http.StatusForbidden, Message: "Your session has ended. Sign in again.", Login: true}
				s.render(w, http.StatusForbidden, "error.html", p)
				return
			}
			if !csrfOK(sess, r.PostFormValue("csrf")) {
				s.renderError(w, r, sess, http.StatusForbidden, "This form has expired. Go back, reload the page and try again.")
				return
			}
		}
		switch acc {
		case accessFirstRun:
			if !first {
				s.redirect(w, r, "/login")
				return
			}
		case accessLogin:
			if first {
				s.redirect(w, r, "/setup")
				return
			}
		case accessAdmin:
			if first {
				s.redirect(w, r, "/setup")
				return
			}
			if !authed {
				s.redirect(w, r, "/login")
				return
			}
		}
		fn(w, r, &reqCtx{sess: sess})
	})
}

// Local API call timeouts (contracts §20.8).
const (
	apiDefault  = 30 * time.Second
	apiAccept   = 90 * time.Second
	apiInvite   = 60 * time.Second
	apiSlow     = 150 * time.Second // snapshots, import, adopt
	apiRemote   = 5 * time.Minute   // remote sets
	apiDiagnose = 30 * time.Second
	apiDoctor   = 5 * time.Second // the daemon answers within 3 s (contracts §28.7.2)
)

// apiCtx is a context for one local API call.
func apiCtx(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

// validID reports whether id is 32 lowercase hex characters (pairing, set,
// invite and restore job ids).
func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	b, err := hex.DecodeString(id)
	return err == nil && hex.EncodeToString(b) == id
}

// snapshotRE matches a restic snapshot id.
var snapshotRE = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// validFrom: "local" or a pairing id.
func validFrom(from string) bool { return from == "local" || validID(from) }

// validSnapshot: "latest" or a snapshot id.
func validSnapshot(snap string) bool { return snap == "latest" || snapshotRE.MatchString(snap) }

// flash stores a message for the next page.
func (s *Server) flash(c *reqCtx, msg string) { s.sessions.setFlash(c.sess, msg) }

// atoi parses a non-negative form integer; ok false when malformed.
func atoi(v string) (int, bool) {
	n, err := strconv.Atoi(v)
	return n, err == nil && n >= 0
}
