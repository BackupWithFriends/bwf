package web

import (
	"net/http"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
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
	if st.RoleChoice {
		s.redirect(w, r, stepRole)
		return
	}
	s.redirect(w, r, s.wizard(st).next())
}

// welcomeRolePage asks a new system install whether this computer is a
// server or a client (contracts §35.7), before the wizard's first step.
// Server goes on to the name; the question is asked until the server is
// named.
func (s *Server) welcomeRolePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	if !st.RoleChoice {
		s.redirect(w, r, "/welcome")
		return
	}
	p := s.newPage(c, "Server or client?", "")
	p.SetupUnfinished = false
	s.render(w, http.StatusOK, "welcome_role.html", p)
}

// welcomeRolePost makes this computer a client (POST /v1/role). bwfd
// then starts again as a client, whose web UI listens elsewhere: the
// answer is a last page that says how to open it again.
func (s *Server) welcomeRolePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	if r.PostFormValue("role") != "client" {
		s.redirect(w, r, stepName)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	res, err := s.api.SetRole(ctx, "device")
	if err != nil {
		s.apiError(w, r, c, err, stepRole)
		return
	}
	if !res.Restarting {
		s.redirect(w, r, "/")
		return
	}
	p := s.newPage(c, "This computer is a client", "")
	p.SetupUnfinished = false
	s.render(w, http.StatusOK, "welcome_role_client.html", p)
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
	p := s.newPage(c, "Name this server", "")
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
		p := s.newPage(c, "Name this server", "")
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
	Step       int
	Label      string
	Sources    string
	AllFriends bool
	// Friends are the box's friends (a box set up with the command line
	// may have some already), none ticked at first (contracts §26.2.2).
	Friends       []friendChoice
	ImportOffered bool // no household key and no set yet
	ImportLink    bool // the error says old set repositories need the sheet
	// The folder picker, presets and sizes, what to leave out, and how
	// long to keep (contracts §32).
	FormExtras
	Excludes string
	KeepSel  keepArg
	nav      string // the picker's navigation of this post
}

// welcomeFoldersAction is the folders step's form action.
const welcomeFoldersAction = "/welcome/folders"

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
	// Nothing ticked, except the only friend when there is exactly one
	// (contracts §26.2.2).
	p.Script = true
	p.Data = welcomeFoldersData{
		Step: 2, Label: "Home", Friends: friendChoices(st.Partners, preselected(st.Partners)),
		ImportOffered: !st.Recovery.Initialized && len(st.Sets) == 0,
		FormExtras:    s.extras(ctx, welcomeFoldersAction, "", nil),
		KeepSel:       keepSel(localapi.KeepStandard),
	}
	s.render(w, http.StatusOK, "welcome_folders.html", p)
}

func (s *Server) welcomeFoldersPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	label := r.PostFormValue("label")
	sources, nav, preset := pickerPost(r, splitLines(r.PostFormValue("sources")))
	excludes := splitLines(r.PostFormValue("excludes"))
	keep := r.PostFormValue("keep")
	if _, ok := localapi.KeepPresetRetention(keep); !ok {
		keep = localapi.KeepStandard
	}
	all := r.PostFormValue("all_friends") != ""
	dest := []string{}
	for _, d := range r.PostForm["dest"] {
		if validID(d) {
			dest = append(dest, d)
		}
	}
	note := ""
	if preset != "" {
		ctx, cancel := apiCtx(r, apiDefault)
		if l, err := s.api.Presets(ctx); err == nil {
			if p, ok := l.Preset(preset); ok {
				sources, excludes = applyPreset(p, sources, excludes)
				note = presetNote(p)
			}
		}
		cancel()
	}
	data := welcomeFoldersData{Step: 2, Label: label, Sources: strings.Join(sources, "\n"), AllFriends: all,
		Excludes: strings.Join(excludes, "\n"), KeepSel: keepSel(keep)}
	if nav != "" || preset != "" {
		// Browsing or a preset: the step again, nothing saved.
		data.Note = note
		data.nav = nav
		s.renderFolders(w, r, c, http.StatusOK, "", data)
		return
	}
	// Every friend, the friends ticked, or nothing (home only); never
	// both (contracts §26.2.2).
	if all && len(dest) > 0 {
		s.renderFolders(w, r, c, http.StatusBadRequest, errBothDestinations.Error(), data)
		return
	}
	ret, _ := localapi.KeepPresetRetention(keep)
	req := localapi.SetRequest{Label: &label, Sources: &sources, Excludes: &excludes, AllFriends: &all,
		Retention: &localapi.SetRetentionRequest{KeepDaily: &ret.KeepDaily, KeepWeekly: &ret.KeepWeekly,
			KeepMonthly: &ret.KeepMonthly, KeepYearly: &ret.KeepYearly}}
	if !all {
		req.Destinations = &dest
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	set, err := s.api.CreateSet(ctx, req)
	if err != nil {
		status, msg := apiMessage(err)
		data.ImportLink = status == http.StatusConflict
		s.renderFolders(w, r, c, status, msg, data)
		return
	}
	// The first backup starts now, not at the next scheduled time (up to
	// a day away). A failure here (restic missing, say) shows on the set
	// page and must not stop the wizard.
	_, _ = s.api.RunSet(ctx, set.ID)
	s.redirect(w, r, "/welcome")
}

// renderFolders shows the folders step again with an error and the
// user's input, the friends ticked as they were.
func (s *Server) renderFolders(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string, data welcomeFoldersData) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	checked := map[string]bool{}
	for _, d := range r.PostForm["dest"] {
		checked[d] = true
	}
	if st, err := s.api.Status(ctx); err == nil {
		data.Friends = friendChoices(st.Partners, checked)
	}
	note := data.Note
	data.FormExtras = s.extras(ctx, welcomeFoldersAction, data.nav, splitLines(data.Sources))
	data.Note = note
	if data.KeepSel.Presets == nil {
		data.KeepSel = keepSel(localapi.KeepStandard)
	}
	p := s.newPage(c, "Choose folders", "")
	p.Error = msg
	p.Script = true
	p.Data = data
	s.render(w, status, "welcome_folders.html", p)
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
			s.renderFolders(w, r, c, status, msg, welcomeFoldersData{Step: 2, Label: "Home", ImportLink: status == http.StatusConflict})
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
	// AcceptQuota is the accept form's quota; Space what the forms say
	// about space, and whether each form asks to confirm an offer above
	// the free space (contracts §32.3).
	AcceptQuota            string
	Space                  spaceInfo
	InviteOver, AcceptOver bool
	// HomeOnly: the first of the box's own sets kept on this box only, and
	// how many more there are (contracts §26.2.2, W4).
	HomeOnly     *localapi.Set
	HomeOnlyMore int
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
	sp := s.spaceOf(ctx)
	d := welcomeFriendData{Step: 4, Quota: sp.quotaDefault(), AcceptQuota: sp.quotaDefault(), Space: sp}
	for _, set := range st.Sets {
		if isBoxSet(set) && homeOnly(set) {
			if d.HomeOnly == nil {
				d.HomeOnly = &set
			} else {
				d.HomeOnlyMore++
			}
		}
	}
	p.Data = d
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
			"Finish the earlier setup steps first: name the server, choose folders, and save and confirm the recovery sheet.", ws.next())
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

// homeOnly reports whether a set goes to no friend (contracts §26.1): not
// every friend and no destination. A set for every friend on a box
// without friends has no destination either, and is not home only.
func homeOnly(set localapi.Set) bool { return !set.AllFriends && len(set.Destinations) == 0 }

// isBoxSet reports whether a set is the box's own (not a device's); an
// older daemon sends no source.
func isBoxSet(set localapi.Set) bool { return set.Source == "" || set.Source == "box" }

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
