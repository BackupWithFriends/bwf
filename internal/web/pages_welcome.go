package web

import (
	"net/http"
	"strings"

	"github.com/bwf/bwf/internal/localapi"
)

// The first-run wizard, product-model §3 A (contracts §20.7): name the
// box, choose folders (or recover), save and confirm the recovery sheet,
// invite or accept a friend. Every step is derived from the box's state.

// welcomePage redirects to the first step not done.
func (s *Server) welcomePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	s.redirect(w, r, s.wizard(st).next())
}

type welcomeNameData struct {
	Step int
	Name string
}

func (s *Server) welcomeNamePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	set, err := s.api.Settings(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	name := deref(set.DisplayName)
	s.box.set(name)
	p := s.newPage(c, "Name this box", "")
	p.SetupUnfinished = false
	p.Data = welcomeNameData{Step: 1, Name: name}
	s.render(w, http.StatusOK, "welcome_name.html", p)
}

func (s *Server) welcomeNamePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	name := r.PostFormValue("display_name")
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.UpdateSettings(ctx, localapi.Settings{DisplayName: &name}); err != nil {
		status, msg := apiMessage(err)
		p := s.newPage(c, "Name this box", "")
		p.Error = msg
		p.Data = welcomeNameData{Step: 1, Name: name}
		s.render(w, status, "welcome_name.html", p)
		return
	}
	s.box.set(strings.TrimSpace(name))
	if err := s.markWizard(false); err != nil {
		s.renderError(w, r, c.sess, http.StatusInternalServerError, "The setup step could not be stored: "+err.Error())
		return
	}
	s.redirect(w, r, "/welcome")
}

type welcomeFoldersData struct {
	Step          int
	Label         string
	Sources       string
	AllFriends    bool
	ImportOffered bool // no household key and no set yet
	ImportLink    bool // the error says old set repositories need the sheet
}

func (s *Server) welcomeFoldersPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	p := s.newPage(c, "Choose folders", "")
	s.withStatus(p, st)
	p.SetupUnfinished = false
	p.Data = welcomeFoldersData{
		Step: 2, Label: "Home", AllFriends: true,
		ImportOffered: !st.Recovery.Initialized && len(st.Sets) == 0,
	}
	s.render(w, http.StatusOK, "welcome_folders.html", p)
}

func (s *Server) welcomeFoldersPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	label := r.PostFormValue("label")
	sources := splitLines(r.PostFormValue("sources"))
	all := r.PostFormValue("all_friends") != ""
	req := localapi.SetRequest{Label: &label, Sources: &sources, AllFriends: &all}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	set, err := s.api.CreateSet(ctx, req)
	if err != nil {
		status, msg := apiMessage(err)
		p := s.newPage(c, "Choose folders", "")
		p.Error = msg
		p.Data = welcomeFoldersData{
			Step: 2, Label: label, Sources: r.PostFormValue("sources"), AllFriends: all,
			ImportLink: status == http.StatusConflict,
		}
		s.render(w, status, "welcome_folders.html", p)
		return
	}
	// The first backup starts now, not at the next scheduled time (up to
	// a day away). A failure here (restic missing, say) shows on the set
	// page and must not stop the wizard.
	_, _ = s.api.RunSet(ctx, set.ID)
	s.redirect(w, r, "/welcome")
}

// welcomeSkipPost: "I only want to store a friend's backups". A household
// key is still made, so that the sheet step means something.
func (s *Server) welcomeSkipPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	rec, err := s.api.Recovery(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	if !rec.Initialized {
		if _, err := s.api.RecoveryInit(ctx); err != nil {
			status, msg := apiMessage(err)
			p := s.newPage(c, "Choose folders", "")
			p.Error = msg
			p.Data = welcomeFoldersData{Step: 2, Label: "Home", AllFriends: true, ImportLink: status == http.StatusConflict}
			s.render(w, status, "welcome_folders.html", p)
			return
		}
	}
	s.redirect(w, r, "/welcome")
}

type welcomeSheetData struct {
	Step        int
	AskPassword bool
	Initialized bool
}

func (s *Server) welcomeSheetPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	p := s.newPage(c, "Save your recovery sheet", "")
	p.Data = welcomeSheetData{Step: 3, AskPassword: !s.wizardExempt(c, st), Initialized: st.Recovery.Initialized}
	s.render(w, http.StatusOK, "welcome_sheet.html", p)
}

// recentlyAuthed: the session entered a password or the setup token at
// most 5 minutes ago (the wizard's sheet exemption, contracts §20.6).
func (s *Server) recentlyAuthed(c *reqCtx) bool {
	return c != nil && c.sess != nil && !c.sess.authAt.IsZero() && s.now().Sub(c.sess.authAt) <= recentAuth
}

type welcomeFriendData struct {
	Step  int
	Quota string
}

func (s *Server) welcomeFriendPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	// Step 4 only after the earlier steps: the sheet step is mandatory.
	if ws := s.wizard(st); !ws.Complete && ws.next() != stepFriend {
		s.redirect(w, r, ws.next())
		return
	}
	p := s.newPage(c, "Invite a friend", "")
	s.withStatus(p, st)
	p.SetupUnfinished = false
	p.Data = welcomeFriendData{Step: 4, Quota: "500G"}
	s.render(w, http.StatusOK, "welcome_friend.html", p)
}

func (s *Server) welcomeFinishPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	ws := s.wizard(st)
	if !ws.ready() {
		s.renderErrorBack(w, c.sess, http.StatusConflict,
			"Finish the earlier setup steps first: name the box, choose folders, and save and confirm the recovery sheet.", ws.next())
		return
	}
	if err := s.markWizard(true); err != nil {
		s.renderError(w, r, c.sess, http.StatusInternalServerError, "The setup step could not be stored: "+err.Error())
		return
	}
	s.redirect(w, r, "/")
}

// finishWizardIfReady marks the wizard done after an invite or accept
// made from step 4, only when the earlier steps are done (an invite made
// by posting to /invite directly must not skip the sheet).
func (s *Server) finishWizardIfReady(r *http.Request) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err == nil && s.wizard(st).ready() {
		_ = s.markWizard(true)
	}
}

// apiError renders a local API failure as the error page, with a link
// back.
func (s *Server) apiError(w http.ResponseWriter, r *http.Request, c *reqCtx, err error, back string) {
	status, msg := apiMessage(err)
	s.renderErrorBack(w, c.sess, status, msg, back)
}

// splitLines splits a textarea into its non-blank lines, trimmed.
func splitLines(v string) []string {
	out := []string{}
	for _, l := range strings.Split(v, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
