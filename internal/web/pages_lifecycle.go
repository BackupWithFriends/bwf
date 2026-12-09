package web

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/localapi"
)

// The lifecycle pages (contracts §22.13): unpair, undo, delete now,
// forget, replace and its confirmation, block, fetch jobs and the grace
// period setting. Every change is a POST with the CSRF token; the admin
// password guards unpair, delete now, replace, confirm, block and the
// grace setting. A replace invite is shown once, in the POST's answer.

// lifecycleRoutes registers the lifecycle routes.
func (s *Server) lifecycleRoutes(h func(string, access, handlerFunc)) {
	h("GET /friends/{id}/unpair", accessAdmin, s.unpairPage)
	h("POST /friends/{id}/unpair", accessAdmin, s.unpairPost)
	h("POST /friends/{id}/unpair/undo", accessAdmin, s.undoUnpairPost)
	h("GET /friends/{id}/unpair/delete", accessAdmin, s.deleteNowPage)
	h("POST /friends/{id}/unpair/delete", accessAdmin, s.deleteNowPost)
	h("POST /friends/{id}/forget", accessAdmin, s.forgetPost)
	h("POST /friends/{id}/removal/dismiss", accessAdmin, s.removalDismissPost)
	h("GET /friends/{id}/replace", accessAdmin, s.replacePage)
	h("POST /friends/{id}/replace", accessAdmin, s.replacePost)
	h("GET /friends/{id}/replace/confirm", accessAdmin, s.replaceConfirmPage)
	h("POST /friends/{id}/replace/confirm", accessAdmin, s.replaceConfirmPost)
	h("POST /friends/{id}/replace/decline", accessAdmin, s.replaceDeclinePost)
	h("POST /friends/{id}/block", accessAdmin, s.blockPost)
	h("POST /friends/{id}/unblock", accessAdmin, s.unblockPost)
	h("POST /sets/{id}/fetch", accessAdmin, s.fetchPost)
	h("GET /fetches/{id}", accessAdmin, s.fetchJobPage)
	h("POST /fetches/{id}/cancel", accessAdmin, s.fetchCancelPost)
	h("POST /settings", accessAdmin, s.settingsGracePost)
}

// lifecycleData is the data of the lifecycle pages.
type lifecycleData struct {
	P localapi.Partner
	// Sets are the labels of the sets that lose the friend; NoOffsite
	// those left without any friend (unpair page).
	Sets, NoOffsite []string
	GraceDays       int
	// Through is the hold view's as_of (delete now page).
	Through string
	// Warnings are contracts §23.2.8's texts (delete now page).
	Warnings []string
}

// loadPartner fetches the friend of the page or answers the error.
func (s *Server) loadPartner(w http.ResponseWriter, r *http.Request, c *reqCtx) (localapi.Partner, bool) {
	id, ok := s.friendID(w, r)
	if !ok {
		return localapi.Partner{}, false
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Partner(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends")
		return localapi.Partner{}, false
	}
	return pt, true
}

// backToFriend redirects to the friend page with a flash.
func (s *Server) backToFriend(w http.ResponseWriter, r *http.Request, c *reqCtx, id, msg string) {
	if msg != "" {
		s.flash(c, msg)
	}
	s.redirect(w, r, "/friends/"+id+"#lifecycle")
}

// ---- unpair

func (s *Server) unpairPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderUnpair(w, r, c, http.StatusOK, "")
}

func (s *Server) renderUnpair(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string) {
	pt, ok := s.loadPartner(w, r, c)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	d := lifecycleData{P: pt, GraceDays: 30}
	if set, err := s.api.Settings(ctx); err == nil && set.UnpairGraceDays != nil {
		d.GraceDays = *set.UnpairGraceDays
	}
	if sets, err := s.api.Sets(ctx); err == nil {
		d.Sets, d.NoOffsite = setsLosing(sets, pt.ID)
	}
	p := s.newPage(c, "End the pairing with "+pt.Name, "friends")
	p.Error = msg
	p.Data = d
	s.render(w, status, "unpair.html", p)
}

func (s *Server) unpairPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderUnpair(w, r, c, status, msg) }
	if r.PostFormValue("confirm") == "" {
		fail(http.StatusBadRequest, "Tick the box to confirm that you want to end the pairing.")
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Unpair(ctx, id)
	if err != nil {
		fail(apiMessage(err))
		return
	}
	if pt.ID == "" { // never connected: removed at once
		s.flash(c, "The pairing never connected; it is removed.")
		s.redirect(w, r, "/friends")
		return
	}
	s.backToFriend(w, r, c, id, "The pairing with "+pt.Name+" has ended. You can undo it until the data is deleted.")
}

func (s *Server) undoUnpairPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.UndoUnpair(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.backToFriend(w, r, c, id, "Asked "+pt.Name+"'s server to resume the pairing; this page shows its answer.")
}

// ---- delete now

func (s *Server) deleteNowPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderDeleteNow(w, r, c, http.StatusOK, "")
}

func (s *Server) renderDeleteNow(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string) {
	pt, ok := s.loadPartner(w, r, c)
	if !ok {
		return
	}
	d := lifecycleData{P: pt, Through: pt.Hold.AsOf.UTC().Format(time.RFC3339Nano)}
	title := "Delete " + pt.Name + "'s data now"
	if pt.Unpair == nil {
		// An active pairing: end and delete (contracts §23.2.4).
		title = "Remove " + pt.Name + "'s data from this server"
		ctx, cancel := apiCtx(r, apiDefault)
		defer cancel()
		if sets, err := s.api.Sets(ctx); err == nil {
			d.Sets, d.NoOffsite = setsLosing(sets, pt.ID)
		}
	}
	d.Warnings = areaWarnings(pt, d.Sets, d.NoOffsite)
	p := s.newPage(c, title, "friends")
	p.Error = msg
	p.Data = d
	s.render(w, status, "unpair_delete.html", p)
}

// setsLosing are the labels of this box's sets that go to friend id (not
// all_friends ones) and of those left without a friend if it goes.
func setsLosing(sets localapi.SetList, id string) (lose, alone []string) {
	for _, b := range sets.Sets {
		if b.AllFriends {
			continue // goes on to the other friends
		}
		for _, dst := range b.Destinations {
			if dst.PartnerID == id {
				lose = append(lose, b.Label)
				if len(b.Destinations) == 1 {
					alone = append(alone, b.Label)
				}
			}
		}
	}
	return lose, alone
}

func (s *Server) deleteNowPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	pt, ok := s.loadPartner(w, r, c)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderDeleteNow(w, r, c, status, msg) }
	if msg := removalGuard(pt, r); msg != "" {
		fail(http.StatusBadRequest, msg)
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	through, err := time.Parse(time.RFC3339Nano, r.PostFormValue("through"))
	if err != nil || through.IsZero() {
		fail(http.StatusBadRequest, "This page was out of date. Look again before you delete.")
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	res, err := s.api.DeleteNow(ctx, pt.ID, localapi.DeleteNowRequest{Through: &through, ConfirmBurst: r.PostFormValue("confirm_burst") == "yes",
		OverrideFreeze: r.PostFormValue("override_freeze") == "yes"})
	if err != nil {
		fail(apiMessage(err))
		return
	}
	if res.Partner.ID == "" {
		// 204: a pairing that never connected and stored nothing is
		// removed at once (contracts §23.2.4).
		s.flash(c, "The pairing with "+pt.Name+" never connected and stored nothing; it is removed.")
		s.redirect(w, r, "/friends")
		return
	}
	s.backToFriend(w, r, c, pt.ID, "Deleted "+localapi.FormatQuota(uint64(res.DeletedBytes))+" of "+pt.Name+"'s data on this server; "+pt.Name+"'s server is being told.")
}

func (s *Server) forgetPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	// A removal the friend has not been told about yet: forgetting stops
	// the telling, so it needs its own confirmation (contracts §23.2.5).
	if pt, err := s.api.Partner(ctx, id); err == nil && pendingRemoval(pt) && r.PostFormValue("confirm_untold") != "yes" {
		s.renderFriend(w, r, c, id, http.StatusBadRequest, pt.Name+" has not been told yet that you removed their data. Tick the box to remove the pairing anyway.")
		return
	}
	if err := s.api.Forget(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.flash(c, "The ended pairing is removed.")
	s.redirect(w, r, "/friends")
}

// ---- replace

func (s *Server) replacePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderReplace(w, r, c, http.StatusOK, "")
}

func (s *Server) renderReplace(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string) {
	pt, ok := s.loadPartner(w, r, c)
	if !ok {
		return
	}
	p := s.newPage(c, "Replace "+pt.Name+"'s server", "friends")
	p.Error = msg
	p.Data = lifecycleData{P: pt}
	s.render(w, status, "replace.html", p)
}

func (s *Server) replacePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	pt, ok := s.loadPartner(w, r, c)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderReplace(w, r, c, status, msg) }
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	// The checkbox is offered only without a stored identity; the daemon
	// refuses it otherwise.
	withoutProof := r.PostFormValue("without_proof") == "yes" && !pt.RecoveryIdentity.Here
	ctx, cancel := apiCtx(r, apiInvite)
	defer cancel()
	inv, err := s.api.Replace(ctx, pt.ID, localapi.ReplaceRequest{WithoutProof: withoutProof})
	if err != nil {
		fail(apiMessage(err))
		return
	}
	p := s.newPage(c, "Replace invite for "+pt.Name, "friends")
	p.Script = true
	p.Data = inviteCreatedData{Invite: inv, Replaces: pt.Name}
	s.render(w, http.StatusOK, "invite_created.html", p)
}

func (s *Server) replaceConfirmPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderReplaceConfirm(w, r, c, http.StatusOK, "")
}

func (s *Server) renderReplaceConfirm(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string) {
	pt, ok := s.loadPartner(w, r, c)
	if !ok {
		return
	}
	p := s.newPage(c, "Confirm the replacement of "+pt.Name+"'s server", "friends")
	p.Error = msg
	p.Data = lifecycleData{P: pt}
	s.render(w, status, "replace_confirm.html", p)
}

func (s *Server) replaceConfirmPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderReplaceConfirm(w, r, c, status, msg) }
	if r.PostFormValue("words_match") == "" {
		fail(http.StatusBadRequest, "Tick the box only once your friend has read you the six words and they match.")
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.ConfirmReplace(ctx, id, localapi.ReplaceConfirmRequest{PublicKey: r.PostFormValue("public_key"), WordsMatch: true})
	if err != nil {
		fail(apiMessage(err))
		return
	}
	s.backToFriend(w, r, c, id, pt.Name+"'s server is replaced. The old server can no longer connect.")
}

func (s *Server) replaceDeclinePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.DeclineReplace(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.backToFriend(w, r, c, id, "The replacement was declined.")
}

// ---- block

func (s *Server) blockPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	fail := func(status int, msg string) { s.renderFriend(w, r, c, id, status, msg) }
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Block(ctx, id)
	if err != nil {
		fail(apiMessage(err))
		return
	}
	s.backToFriend(w, r, c, id, pt.Name+"'s server is blocked. Its data here is kept.")
}

func (s *Server) unblockPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.Unblock(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.backToFriend(w, r, c, id, pt.Name+"'s server is unblocked.")
}

// ---- fetch

func (s *Server) fetchPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	from := r.PostFormValue("from")
	if !validID(id) || !validID(from) {
		s.renderErrorBack(w, c.sess, http.StatusBadRequest, "This form is damaged; reload the page.", "/sets")
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	job, err := s.api.FetchSet(ctx, id, from)
	if err != nil {
		s.apiError(w, r, c, err, "/sets/"+id)
		return
	}
	s.redirect(w, r, "/fetches/"+job.ID)
}

type fetchJobData struct {
	Job   localapi.FetchJob
	Label string
	From  string
}

func (s *Server) fetchJobPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	job, err := s.api.FetchJob(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/sets")
		return
	}
	p := s.newPage(c, "Bringing a backup set home", "sets")
	if job.State == localapi.FetchRunning {
		s.autoRefresh(p, r, refreshRestore)
	}
	d := fetchJobData{Job: job, Label: job.SetID, From: job.From}
	if set, err := s.api.Set(ctx, job.SetID); err == nil {
		d.Label = set.Label
	}
	if pt, err := s.api.Partner(ctx, job.From); err == nil {
		d.From = pt.Name
	}
	p.Data = d
	s.render(w, http.StatusOK, "fetch_job.html", p)
}

func (s *Server) fetchCancelPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.CancelFetch(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/fetches/"+id)
		return
	}
	s.flash(c, "The fetch is stopping; what it brought home is kept and the next one goes on from there.")
	s.redirect(w, r, "/fetches/"+id)
}

// ---- the grace period setting

// settingsGracePost is the grace period field of the settings page.
func (s *Server) settingsGracePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	fail := func(status int, msg string) { s.renderSettings(w, r, c, status, msg, nil) }
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("unpair_grace_days")))
	if err != nil || n < 7 || n > 365 {
		fail(http.StatusBadRequest, "Grace period: use a number of days from 7 to 365.")
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	s.putSettings(w, r, c, localapi.Settings{UnpairGraceDays: &n}, "The grace period was saved; it applies to pairings ended from now on.", nil)
}
