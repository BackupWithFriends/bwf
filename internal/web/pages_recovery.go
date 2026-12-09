package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// The household key's recovery sheet: show (after the admin password),
// confirm, import, and sets friends hold (contracts §19.2, §19.12).

// Sheet layout (contracts §19.2.4): 8 rows of 4 key words and a check
// word, then 2 final check words; 42 words, 32 of them the key.
const (
	sheetRows   = 8
	keyPerRow   = 4
	sheetWords  = 42
	keyWords    = 32
	confirmSize = 4
)

type recoveryData struct {
	Recovery      localapi.RecoveryStatus
	ImportOffered bool
	HasSets       bool
	// NeedPassword: the confirm form must carry the admin password.
	NeedPassword bool
}

func (s *Server) recoveryPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderRecovery(w, r, c, http.StatusOK, "")
}

// renderRecovery shows the recovery page, with an error when status is
// not 200.
func (s *Server) renderRecovery(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	rec, err := s.api.Recovery(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	p := s.newPage(c, "Recovery sheet", "recovery")
	s.withStatus(p, st)
	p.Error = msg
	p.Data = recoveryData{Recovery: rec, ImportOffered: !rec.Initialized && len(st.Sets) == 0, HasSets: len(st.Sets) > 0,
		NeedPassword: !s.sessions.canChallenge(c.sess)}
	s.render(w, status, "recovery.html", p)
}

// sheetWord is one word on the sheet with its positions.
type sheetWord struct {
	Word     string
	SheetPos int // 1..42
	KeyPos   int // 1..32; 0 for a check word
}

type sheetRow struct {
	N     int
	Key   []sheetWord
	Check sheetWord
}

type sheetData struct {
	Sheet   localapi.RecoverySheet
	Rows    []sheetRow
	Final   []sheetWord
	Printed time.Time
	From    string
}

// buildSheetData numbers the sheet's words.
func buildSheetData(sh localapi.RecoverySheet, now time.Time, from string) sheetData {
	d := sheetData{Sheet: sh, Printed: now, From: from}
	pos := 1
	for i, row := range sh.Rows {
		sr := sheetRow{N: i + 1}
		for j, word := range row {
			if j < keyPerRow {
				sr.Key = append(sr.Key, sheetWord{Word: word, SheetPos: pos, KeyPos: i*keyPerRow + j + 1})
			} else {
				sr.Check = sheetWord{Word: word, SheetPos: pos}
			}
			pos++
		}
		d.Rows = append(d.Rows, sr)
	}
	for _, word := range sh.Final {
		d.Final = append(d.Final, sheetWord{Word: word, SheetPos: pos})
		pos++
	}
	return d
}

// recoverySheetPost shows the sheet after the admin password, or under
// the wizard's exemption (sheetExempt). The sheet is in this answer only
// (no-store). Showing it grants the session a few confirmation challenges
// without the password (session.go).
func (s *Server) recoverySheetPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	from := fromWelcome(r)
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	if !s.sheetExempt(r, c, st) {
		fail := func(status int, msg string) {
			if from == "welcome" {
				p := s.newPage(c, "Save your recovery sheet", "")
				p.Error = msg
				p.Data = welcomeSheetData{Step: 3, AskPassword: true, Initialized: true}
				s.render(w, status, "welcome_sheet.html", p)
				return
			}
			s.renderRecovery(w, r, c, status, msg)
		}
		if !s.reauth(w, r, c, "password", fail) {
			return
		}
	}
	sh, err := s.api.RecoverySheet(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	s.sessions.grantSheet(c.sess)
	p := s.newPage(c, "Recovery sheet", "recovery")
	p.Script = true
	p.Box = sh.Box
	p.Data = buildSheetData(sh, s.now(), from)
	s.render(w, http.StatusOK, "recovery_sheet.html", p)
}

// wizardExempt is the wizard's exemption from typing the admin password
// again for the recovery sheet (contracts §20.6), taken from the box's
// state and never from the form alone: the wizard is not finished, the
// sheet is not confirmed yet, and the session entered a password or the
// setup token at most 5 minutes ago.
func (s *Server) wizardExempt(c *reqCtx, st localapi.Status) bool {
	return s.recentlyAuthed(c) && !s.wizard(st).Complete && !st.Recovery.Confirmed
}

// sheetExempt: the form comes from the wizard and wizardExempt holds.
func (s *Server) sheetExempt(r *http.Request, c *reqCtx, st localapi.Status) bool {
	return fromWelcome(r) == "welcome" && s.wizardExempt(c, st)
}

// fromWelcome is the form's "from": "welcome" or "".
func fromWelcome(r *http.Request) string {
	if r.PostFormValue("from") == "welcome" {
		return "welcome"
	}
	return ""
}

type confirmInput struct {
	Field string // word1..word4
	Pos   int
	Label string // "Word 7 (row 2, word 3)"
	Wrong bool
}

type confirmData struct {
	ChallengeID string // "": no valid challenge, only the new-words form
	Positions   string // "7,12,19,30", carried in a hidden field
	Inputs      []confirmInput
	Wrong       []int
	From        string
	// NeedPassword: the new-words form must carry the admin password (the
	// session's grant is used up or expired).
	NeedPassword bool
}

// newConfirmData labels the challenge's positions.
func newConfirmData(id string, positions []int, wrong []int, from string) confirmData {
	d := confirmData{ChallengeID: id, Wrong: wrong, From: from}
	strs := make([]string, len(positions))
	for i, pos := range positions {
		strs[i] = strconv.Itoa(pos)
		in := confirmInput{
			Field: fmt.Sprintf("word%d", i+1), Pos: pos,
			Label: fmt.Sprintf("Word %d (row %d, word %d)", pos, (pos-1)/keyPerRow+1, (pos-1)%keyPerRow+1),
		}
		for _, wp := range wrong {
			if wp == pos {
				in.Wrong = true
			}
		}
		d.Inputs = append(d.Inputs, in)
	}
	d.Positions = strings.Join(strs, ",")
	return d
}

// recoveryChallengePost asks the daemon for four confirmation words. It
// needs the session's sheet grant (from showing the sheet) or the admin
// password typed into the form; a signed-in session alone gets no
// challenge (contracts §20.6).
func (s *Server) recoveryChallengePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	from := fromWelcome(r)
	if !s.sessions.takeChallenge(c.sess) {
		fail := func(status int, msg string) {
			s.renderNewWords(w, c, status, "Confirm the recovery sheet", msg, from)
		}
		if !s.reauth(w, r, c, "password", fail) {
			return
		}
		s.sessions.grantSheet(c.sess)
		s.sessions.takeChallenge(c.sess)
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	ch, err := s.api.RecoveryChallenge(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	s.sessions.setChallenge(c.sess, ch.ID)
	p := s.newPage(c, "Confirm the recovery sheet", "recovery")
	d := newConfirmData(ch.ID, ch.Positions, nil, from)
	d.NeedPassword = !s.sessions.canChallenge(c.sess)
	p.Data = d
	s.render(w, http.StatusOK, "recovery_confirm.html", p)
}

// renderNewWords shows the confirm page without a challenge: a message and
// the form that asks for new words (with the password field when the
// session's grant is used up).
func (s *Server) renderNewWords(w http.ResponseWriter, c *reqCtx, status int, title, msg, from string) {
	p := s.newPage(c, title, "recovery")
	p.Error = msg
	p.Data = confirmData{From: from, NeedPassword: !s.sessions.canChallenge(c.sess)}
	s.render(w, status, "recovery_confirm.html", p)
}

// parsePositions reads the hidden positions field: 4 numbers 1..32.
func parsePositions(v string) ([]int, bool) {
	parts := strings.Split(v, ",")
	if len(parts) != confirmSize {
		return nil, false
	}
	out := make([]int, 0, confirmSize)
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > keyWords {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func (s *Server) recoveryConfirmPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	from := fromWelcome(r)
	back := "/recovery"
	if from == "welcome" {
		back = "/welcome/sheet"
	}
	id := r.PostFormValue("challenge_id")
	positions, ok := parsePositions(r.PostFormValue("positions"))
	if !validID(id) || !ok {
		s.renderErrorBack(w, c.sess, http.StatusBadRequest, "This confirmation form is damaged; ask for a new one.", back)
		return
	}
	// Only the challenge this session was given: a challenge made by
	// "bwf recovery confirm" or another session is not usable here.
	if !s.sessions.ownsChallenge(c.sess, id) {
		s.renderNewWords(w, c, http.StatusConflict, "Confirmation expired", expiredWords, from)
		return
	}
	words := make([]string, confirmSize)
	for i := range words {
		words[i] = strings.TrimSpace(r.PostFormValue(fmt.Sprintf("word%d", i+1)))
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	res, err := s.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: id, Words: words})
	if err != nil {
		if status, _ := apiMessage(err); status == http.StatusConflict {
			s.sessions.setChallenge(c.sess, "")
			s.renderNewWords(w, c, http.StatusConflict, "Confirmation expired", expiredWords, from)
			return
		}
		s.apiError(w, r, c, err, back)
		return
	}
	if !res.Confirmed {
		p := s.newPage(c, "Confirm the recovery sheet", "recovery")
		p.Error = "Some words do not match your sheet. Check the words marked below and try again."
		d := newConfirmData(id, positions, res.Wrong, from)
		d.NeedPassword = !s.sessions.canChallenge(c.sess)
		p.Data = d
		s.render(w, http.StatusUnprocessableEntity, "recovery_confirm.html", p)
		return
	}
	s.sessions.setChallenge(c.sess, "")
	s.flash(c, "Your recovery sheet is confirmed.")
	if from == "welcome" {
		s.redirect(w, r, "/welcome")
		return
	}
	s.redirect(w, r, "/recovery")
}

// afterImport says what a box with an imported key can and cannot do in
// this version: the friends replace the old box (contracts §22.5).
const afterImport = "Now ask each friend to replace your old server: they send you a replace invite from their friend page, you accept it here and read them six words. Do not pair again with the same friend to get your old data back; a new pairing starts empty."

// expiredWords is the message when the confirmation words can no longer
// be used.
const expiredWords = "These words can no longer be used: they are valid for 30 minutes and for 5 tries, and newer words replace them. Ask for new words below."

type importData struct {
	Offered  bool
	Recovery localapi.RecoveryStatus
	HasSets  bool
	Words    string // re-filled after an error, deliberately (contracts §20.8)
}

func (s *Server) recoveryImportPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderImport(w, r, c, http.StatusOK, "", "")
}

func (s *Server) renderImport(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg, words string) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	rec, err := s.api.Recovery(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	l, err := s.api.Sets(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	p := s.newPage(c, "Recover from a sheet", "recovery")
	p.Error = msg
	p.Data = importData{Offered: !rec.Initialized && len(l.Sets) == 0, Recovery: rec, HasSets: len(l.Sets) > 0, Words: words}
	s.render(w, status, "recovery_import.html", p)
}

func (s *Server) recoveryImportPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	text := r.PostFormValue("words")
	words := sheetTokens(text)
	if len(words) != sheetWords {
		s.renderImport(w, r, c, http.StatusBadRequest,
			fmt.Sprintf("Type all %d words of the sheet: the 8 rows of 4 key words and a check word, then the 2 check words at the end. Numbers and the headings Row, Key words and Check may be typed or left out. This has %s.",
				sheetWords, plural(len(words), "word")), text)
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	rec, err := s.api.RecoveryImport(ctx, words)
	if err != nil {
		status, msg := apiMessage(err)
		if status == http.StatusBadRequest {
			msg = explainSheetError(msg)
		}
		s.renderImport(w, r, c, status, msg, text)
		return
	}
	msg := "The household key was brought back from your sheet."
	if n := importNotice(rec.Miscopied, rec.Notice); n != "" {
		msg += " " + n
	}
	msg += " " + afterImport
	s.flash(c, msg)
	s.redirect(w, r, "/recovery")
}

func (s *Server) recoveryRemotePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiRemote)
	defer cancel()
	rs, err := s.api.RecoveryRemoteSets(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	p := s.newPage(c, "Sets your friends hold for you", "recovery")
	d := remoteSetsData{RemoteSets: rs, Holders: map[string][]localapi.RemotePartnerSets{}}
	for _, ps := range rs.Partners {
		for _, set := range ps.Sets {
			d.Holders[set.ID] = append(d.Holders[set.ID], localapi.RemotePartnerSets{PartnerID: ps.PartnerID, Partner: ps.Partner})
		}
	}
	p.Data = d
	s.render(w, http.StatusOK, "recovery_remote.html", p)
}

// remoteSetsData is the remote sets page: Holders lists, per set id, the
// friends that hold it (the adopt form's "to" checkboxes, all ticked;
// contracts §22.13).
type remoteSetsData struct {
	localapi.RemoteSets
	Holders map[string][]localapi.RemotePartnerSets
}

func (s *Server) recoveryAdoptPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	partner, setID := r.PostFormValue("partner"), r.PostFormValue("set_id")
	if !validID(partner) || !validID(setID) {
		s.renderErrorBack(w, c.sess, http.StatusBadRequest, "This form is damaged; reload the page.", "/recovery/remote-sets")
		return
	}
	// The friends the set goes to (M7): the ticked holders; none ticked
	// is refused rather than read as "the default".
	r.ParseForm()
	to := r.PostForm["to"]
	for _, id := range to {
		if !validID(id) {
			s.renderErrorBack(w, c.sess, http.StatusBadRequest, "This form is damaged; reload the page.", "/recovery/remote-sets")
			return
		}
	}
	if _, sent := r.PostForm["to_sent"]; sent && len(to) == 0 {
		s.renderErrorBack(w, c.sess, http.StatusBadRequest, "Tick at least one friend the set goes to.", "/recovery/remote-sets")
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	set, err := s.api.RecoveryAdoptWith(ctx, localapi.AdoptRequest{Partner: partner, SetID: setID, Partners: to})
	if err != nil {
		s.apiError(w, r, c, err, "/recovery/remote-sets")
		return
	}
	msg := "The set's definition was brought back. It is paused so that you can check its folders first: check them below (Edit to change them), then press Resume backups."
	if set.FetchNeeded {
		msg = "The set's definition was brought back. Bring its copy home from a friend below first; then check its folders (Edit to change them) and press Resume backups."
	}
	s.flash(c, msg)
	s.redirect(w, r, "/sets/"+set.ID)
}
