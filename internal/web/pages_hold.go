package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The delete hold on a friend's page (contracts §21.11): the setting,
// approval, freeze, put back, and deleting an old set's copy there. Every
// handler is a POST that redirects back to /friends/{id}#hold, except
// the approval's confirm page (a GET that calls only GET endpoints).

// friendID returns the {id} path value, or answers 404.
func (s *Server) friendID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return "", false
	}
	return id, true
}

// backToHold redirects to the friend page's hold section with a flash.
func (s *Server) backToHold(w http.ResponseWriter, r *http.Request, c *reqCtx, id, msg string) {
	if msg != "" {
		s.flash(c, msg)
	}
	s.redirect(w, r, "/friends/"+id+"#hold")
}

// renderFriend shows the friend page again with an error at the top (a
// wrong password in one of its forms).
func (s *Server) renderFriend(w http.ResponseWriter, r *http.Request, c *reqCtx, id string, status int, msg string) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Partner(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends")
		return
	}
	p := s.newPage(c, pt.Name, "friends")
	p.Script = true
	p.Error = msg
	p.Data = friendData{P: pt, BYO: BYOCommands(pt)}
	s.render(w, status, "friend.html", p)
}

// holdPost sets this box's hold setting for the friend: mode "days" with
// days, or "until_approved".
func (s *Server) holdPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	var v localapi.HoldValue
	switch r.PostFormValue("mode") {
	case "until_approved":
		v.UntilApproved = true
	case "days":
		n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("days")))
		if err != nil || n < 7 || n > 365 {
			s.renderFriend(w, r, c, id, http.StatusBadRequest, "Delete protection: use a number of days from 7 to 365.")
			return
		}
		v.Days = n
	default:
		s.renderFriend(w, r, c, id, http.StatusBadRequest, "Delete protection: choose a number of days or approval.")
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	h, err := s.api.SetHold(ctx, id, v)
	if err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	msg := "Your delete protection is " + holdText(h.Mine.Value) + " now."
	if p := h.Mine.Pending; p != nil {
		if p.EffectiveAt != nil {
			msg = "Your delete protection becomes " + holdText(p.Value) + " on " + p.EffectiveAt.Local().Format("2006-01-02 15:04") + " (a shorter period waits for the old one)."
		} else {
			msg = "Your delete protection becomes " + holdText(p.Value) + " at your next approval."
		}
	}
	s.backToHold(w, r, c, id, msg)
}

// holdText is "30 days" or "until approved".
func holdText(v localapi.HoldValue) string {
	if v.UntilApproved {
		return "until approved"
	}
	return fmt.Sprintf("%d days", v.Days)
}

type holdApproveData struct {
	P localapi.Partner
	// Through is the hold view's as_of, sent back with the form: the
	// approval covers only what this page shows (contracts §21.5.2).
	Through string
	// Promotes are the pending shortenings the approval lets take effect.
	Promotes []string
	// Warnings are contracts §23.2.8's texts for this removal.
	Warnings []string
}

// approvalPromotes lists the pending shortenings that an approval on this
// box lets take effect (those waiting for "the next approval").
func approvalPromotes(h localapi.HoldView, name string) []string {
	var out []string
	if p := h.Theirs.Pending; p != nil && p.EffectiveAt == nil {
		out = append(out, fmt.Sprintf("%s's shorter delete protection (%s) takes effect here.", name, holdText(p.Value)))
	}
	if p := h.Mine.Pending; p != nil && p.EffectiveAt == nil {
		out = append(out, fmt.Sprintf("Your shorter delete protection for %s (%s) takes effect here.", name, holdText(p.Value)))
	}
	return out
}

// holdApprovePage asks for the password before held files are deleted.
func (s *Server) holdApprovePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	s.renderApprove(w, r, c, id, http.StatusOK, "")
}

func (s *Server) renderApprove(w http.ResponseWriter, r *http.Request, c *reqCtx, id string, status int, msg string) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Partner(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends")
		return
	}
	p := s.newPage(c, "Delete held files of "+pt.Name, "friends")
	p.Error = msg
	p.Data = holdApproveData{P: pt, Through: pt.Hold.AsOf.UTC().Format(time.RFC3339Nano), Promotes: approvalPromotes(pt.Hold, pt.Name),
		Warnings: heldWarnings(pt)}
	s.render(w, status, "hold_approve.html", p)
}

func (s *Server) holdApprovePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderApprove(w, r, c, id, status, msg) }
	// The typed name, and the override box while frozen, come first
	// (contracts §23.11): without them nothing is changed.
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Partner(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends")
		return
	}
	if msg := removalGuard(pt, r); msg != "" {
		fail(http.StatusBadRequest, msg)
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	through, err := time.Parse(time.RFC3339Nano, r.PostFormValue("through"))
	if err != nil || through.IsZero() {
		fail(http.StatusBadRequest, "This page was out of date. Look at what is held again before you approve.")
		return
	}
	res, err := s.api.ApproveHold(ctx, id, localapi.HoldApprove{Through: through, ConfirmBurst: r.PostFormValue("confirm_burst") == "yes",
		OverrideFreeze: r.PostFormValue("override_freeze") == "yes"})
	if err != nil {
		fail(apiMessage(err)) // 409 while frozen: shown on the page
		return
	}
	s.backToHold(w, r, c, id, res.Message)
}

// whereField is the form's "where" (here or there).
func whereField(r *http.Request) (string, bool) {
	switch v := r.PostFormValue("where"); v {
	case localapi.WhereHere, localapi.WhereThere:
		return v, true
	}
	return "", false
}

// holdFreezePost freezes (on) or unfreezes one side.
func (s *Server) holdFreezePost(on bool) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request, c *reqCtx) {
		id, ok := s.friendID(w, r)
		if !ok {
			return
		}
		where, ok := whereField(r)
		if !ok {
			s.renderFriend(w, r, c, id, http.StatusBadRequest, "Choose this server or the friend's server.")
			return
		}
		ctx, cancel := apiCtx(r, apiDefault)
		defer cancel()
		var err error
		if on {
			_, err = s.api.FreezeHold(ctx, id, where)
		} else {
			_, err = s.api.UnfreezeHold(ctx, id, where)
		}
		if err != nil {
			s.apiError(w, r, c, err, "/friends/"+id)
			return
		}
		msg := "Frozen: no held file is deleted until you unfreeze it."
		switch {
		case on && where == localapi.WhereThere:
			msg = "Freeze asked: your friend's server keeps every held file of yours until you unfreeze it."
		case !on:
			msg = "Unfrozen (your own freeze only; a freeze by the other side stays)."
		}
		s.backToHold(w, r, c, id, msg)
	}
}

// holdPutBackPost puts held files back (needs a freeze and the password).
func (s *Server) holdPutBackPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	where, ok := whereField(r)
	if !ok {
		s.renderFriend(w, r, c, id, http.StatusBadRequest, "Choose this server or the friend's server.")
		return
	}
	fail := func(status int, msg string) { s.renderFriend(w, r, c, id, status, msg) }
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	res, err := s.api.PutBack(ctx, id, where, nil)
	if err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.backToHold(w, r, c, id, res.Message)
}

// setID returns the {set_id} path value, or answers 404.
func (s *Server) setIDOf(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("set_id")
	if !validID(id) {
		s.notFound(w, r)
		return "", false
	}
	return id, true
}

// friendSetPurgePost starts deleting an old set's copy on this friend's
// box (with the password).
func (s *Server) friendSetPurgePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	sid, ok := s.setIDOf(w, r)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderFriend(w, r, c, id, status, msg) }
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.PurgeSet(ctx, sid, []string{id}); err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.flash(c, "The copy is being deleted on your friend's server; it is held there for the delete protection period, then removed.")
	s.redirect(w, r, "/friends/"+id)
}

// friendSetPurgeCancelPost stops it.
func (s *Server) friendSetPurgeCancelPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	sid, ok := s.setIDOf(w, r)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.CancelSetPurge(ctx, sid, id); err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.flash(c, "Stopped. What was deleted already stays in your friend's hold until it expires; put it back from there while frozen if needed.")
	s.redirect(w, r, "/friends/"+id)
}

// hasWarningCode reports whether ws has a warning with the code.
func hasWarningCode(ws []localapi.Warning, code string) bool {
	for _, w := range ws {
		if w.Code == code {
			return true
		}
	}
	return false
}

// holdArgs is the friend page's "hold" template argument: the page (for
// the CSRF token) and the friend.
type holdArgs struct {
	Page *page
	P    localapi.Partner
}

// holdSettingText describes a setting with its pending change.
func holdSettingText(s localapi.HoldSetting) string {
	out := holdText(s.Value)
	if !s.Known {
		out += " (not known yet; the default is assumed)"
	}
	if p := s.Pending; p != nil {
		if p.EffectiveAt != nil {
			out += ", becoming " + holdText(p.Value) + " on " + p.EffectiveAt.Local().Format("2006-01-02 15:04")
		} else {
			out += ", becoming " + holdText(p.Value) + " at the next approval"
		}
	}
	return out
}
