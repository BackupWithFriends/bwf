package web

import (
	"net/http"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The dashboard, friends, invites and accepting an invite (product-model
// §3 C, plan §10, §12.1).

type dashboardData struct {
	Status      localapi.Status
	Alerts      localapi.AlertList
	AlertsError string
	// HomeOnly are the sets (the box's and devices') kept on this box
	// only, listed while the box has an active friend (contracts
	// §26.2.3). Information, not a warning.
	HomeOnly []localapi.Set
}

// homeOnlySets lists the home-only sets of a box that has at least one
// active friend; none otherwise.
func homeOnlySets(st localapi.Status) []localapi.Set {
	active := false
	for _, p := range st.Partners {
		active = active || p.Status == localapi.StatusActive
	}
	if !active {
		return nil
	}
	var out []localapi.Set
	for _, set := range st.Sets {
		if homeOnly(set) {
			out = append(out, set)
		}
	}
	return out
}

func (s *Server) dashboardPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "")
		return
	}
	if !s.wizard(st).Complete {
		s.redirect(w, r, "/welcome")
		return
	}
	d := dashboardData{Status: st, HomeOnly: homeOnlySets(st)}
	if d.Alerts, err = s.api.Alerts(ctx); err != nil {
		_, d.AlertsError = apiMessage(err)
	}
	p := s.newPage(c, "Home", "home")
	s.withStatus(p, st)
	p.Data = d
	s.render(w, http.StatusOK, "dashboard.html", p)
}

func (s *Server) friendsPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	p := s.newPage(c, "Friends", "friends")
	s.withStatus(p, st)
	p.Data = dashboardData{Status: st}
	s.render(w, http.StatusOK, "friends.html", p)
}

type friendData struct {
	P   localapi.Partner
	BYO BYO
	// Recent: paired in the last day; the page asks to compare the
	// verification phrase (the one-time "Paired" message is gone after
	// the first reload).
	Recent bool
}

func (s *Server) friendPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Partner(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends")
		return
	}
	p := s.newPage(c, pt.Name, "friends")
	if pt.Connection == localapi.Connecting {
		s.autoRefresh(p, r, refreshConnecting)
	}
	p.Script = true
	p.Data = friendData{P: pt, BYO: BYOCommands(pt), Recent: s.now().Sub(pt.CreatedAt) < 24*time.Hour}
	s.render(w, http.StatusOK, "friend.html", p)
}

type inviteFormData struct {
	Quota  string
	Wizard bool
	Space  spaceInfo // contracts §32.3
}

func (s *Server) inviteNewPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	sp := s.spaceOf(ctx)
	p := s.newPage(c, "Invite a friend", "friends")
	p.Data = inviteFormData{Quota: sp.quotaDefault(), Space: sp}
	s.render(w, http.StatusOK, "invite_new.html", p)
}

type inviteCreatedData struct {
	Invite localapi.InviteInfo
	// Replaces is the friend a replace invite is for ("" for a pairing
	// invite).
	Replaces string
	// Link and Message: the share link and the ready-to-send message of
	// a pairing invite (contracts §34); empty for a replace invite.
	Link, Message string
}

// newInviteCreated is the page data for a new pairing invite, with its
// link and message (contracts §34).
func newInviteCreated(inv localapi.InviteInfo) inviteCreatedData {
	return inviteCreatedData{
		Invite:  inv,
		Link:    localapi.InviteLink(inv.Invite),
		Message: localapi.InviteMessage(inv.Invite, inv.QuotaBytes, "on "+inv.ExpiresAt.Local().Format("2006-01-02 15:04 MST")),
	}
}

// invitePost creates an invite and shows its string once, in this
// answer (no-store; never in a URL or a later GET).
func (s *Server) invitePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	quotaText := r.PostFormValue("quota")
	wizard := r.PostFormValue("wizard") == "1"
	ctx, cancel := apiCtx(r, apiInvite)
	defer cancel()
	sp := s.spaceOf(ctx)
	fail := func(status int, msg string) {
		if wizard {
			p := s.newPage(c, "Invite a friend", "")
			p.Error = msg
			p.Data = welcomeFriendData{Step: 4, Quota: quotaText, AcceptQuota: sp.quotaDefault(), Space: sp, InviteOver: sp.Over}
			s.render(w, status, "welcome_friend.html", p)
			return
		}
		p := s.newPage(c, "Invite a friend", "friends")
		p.Error = msg
		p.Data = inviteFormData{Quota: quotaText, Space: sp}
		s.render(w, status, "invite_new.html", p)
	}
	quota, err := localapi.ParseQuota(quotaText)
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	if overFree(r, sp, quota) {
		sp.Over = true
		fail(http.StatusConflict, overFreeMessage(sp))
		return
	}
	inv, err := s.api.CreateInvite(ctx, quota)
	if err != nil {
		fail(apiMessage(err))
		return
	}
	if wizard {
		s.finishWizardIfReady(r)
	}
	p := s.newPage(c, "Invite created", "friends")
	p.Script = true
	p.Data = newInviteCreated(inv)
	s.render(w, http.StatusOK, "invite_created.html", p)
}

func (s *Server) invitePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	inv, err := s.api.Invite(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends")
		return
	}
	p := s.newPage(c, "Invite", "friends")
	if inv.State == localapi.InviteWaiting {
		s.autoRefresh(p, r, refreshInvite)
	}
	inv.Invite = "" // never in a GET (the API leaves it out anyway)
	p.Data = inv
	s.render(w, http.StatusOK, "invite.html", p)
}

func (s *Server) inviteCancelPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if err := s.api.CancelInvite(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/invites/"+id)
		return
	}
	s.flash(c, "The invite was cancelled.")
	s.redirect(w, r, "/friends")
}

type acceptData struct {
	Quota  string
	Wizard bool
	Space  spaceInfo // contracts §32.3
}

func (s *Server) acceptPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	sp := s.spaceOf(ctx)
	p := s.newPage(c, "Accept an invite", "friends")
	p.Script = true // app.js fills the invite from the address's fragment (contracts §34)
	p.Data = acceptData{Quota: sp.quotaDefault(), Space: sp}
	s.render(w, http.StatusOK, "accept.html", p)
}

// acceptLinkPage is the first stop of an invite link (contracts §34.4):
// the page at backupwithfriends.com/i opens /accept/link#INVITE. That
// navigation comes from another site, so the browser does not send the
// SameSite=Strict session cookie with it; this page reads no session and
// sets no cookie (so a signed-in browser keeps its own), and app.js
// navigates on to /accept with the fragment. That navigation starts on
// this site, so the cookie goes with it. The fragment never reaches the
// server.
func (s *Server) acceptLinkPage(w http.ResponseWriter, r *http.Request, _ *reqCtx) {
	p := s.newPage(nil, "Accept an invite", "")
	p.Script = true
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, http.StatusOK, "accept_link.html", p)
}

// acceptPost pairs with a friend's invite. The invite string is never
// re-filled into the form after an error.
func (s *Server) acceptPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	quotaText := r.PostFormValue("quota")
	wizard := r.PostFormValue("wizard") == "1"
	ctx, cancel := apiCtx(r, apiAccept)
	defer cancel()
	sp := s.spaceOf(ctx)
	fail := func(status int, msg string) {
		if wizard {
			p := s.newPage(c, "Invite a friend", "")
			p.Error = msg
			p.Data = welcomeFriendData{Step: 4, Quota: sp.quotaDefault(), AcceptQuota: quotaText, Space: sp, AcceptOver: sp.Over}
			s.render(w, status, "welcome_friend.html", p)
			return
		}
		p := s.newPage(c, "Accept an invite", "friends")
		p.Error = msg
		p.Data = acceptData{Quota: quotaText, Space: sp}
		s.render(w, status, "accept.html", p)
	}
	quota, err := localapi.ParseQuota(quotaText)
	if err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	if overFree(r, sp, quota) {
		sp.Over = true
		fail(http.StatusConflict, overFreeMessage(sp))
		return
	}
	pt, err := s.api.AcceptWith(ctx, localapi.AcceptRequest{Invite: r.PostFormValue("invite"), QuotaBytes: quota,
		WithoutProof: r.PostFormValue("without_proof") == "yes"})
	if err != nil {
		fail(apiMessage(err))
		return
	}
	if pt.Kind == "replace" {
		// The friend confirms on its box after comparing the six words
		// (contracts §22.5.4).
		s.flash(c, "This invite replaces your server at "+pt.Name+"'s. Read these six words to "+pt.Name+": "+pt.VerificationPhrase)
		s.redirect(w, r, "/friends/"+pt.ID)
		return
	}
	if wizard {
		s.finishWizardIfReady(r)
	}
	s.flash(c, "Paired with "+pt.Name+". Compare the verification phrase with your friend.")
	s.redirect(w, r, "/friends/"+pt.ID)
}
