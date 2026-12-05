package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/localapi"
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
	p.Data = recoveryData{Recovery: rec, ImportOffered: !rec.Initialized && len(st.Sets) == 0, HasSets: len(st.Sets) > 0}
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

// recoverySheetPost shows the sheet after the admin password (in the
// wizard, a session that entered it at most 5 minutes ago is not asked
// again). The sheet is in this answer only (no-store).
func (s *Server) recoverySheetPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	from := fromWelcome(r)
	if from != "welcome" || !s.recentlyAuthed(c) {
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
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	sh, err := s.api.RecoverySheet(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	p := s.newPage(c, "Recovery sheet", "recovery")
	p.Script = true
	p.Box = sh.Box
	p.Data = buildSheetData(sh, s.now(), from)
	s.render(w, http.StatusOK, "recovery_sheet.html", p)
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
	ChallengeID string
	Positions   string // "7,12,19,30", carried in a hidden field
	Inputs      []confirmInput
	Wrong       []int
	From        string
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

func (s *Server) recoveryChallengePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	ch, err := s.api.RecoveryChallenge(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery")
		return
	}
	p := s.newPage(c, "Confirm the recovery sheet", "recovery")
	p.Data = newConfirmData(ch.ID, ch.Positions, nil, fromWelcome(r))
	s.render(w, http.StatusOK, "recovery_confirm.html", p)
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
	words := make([]string, confirmSize)
	for i := range words {
		words[i] = strings.TrimSpace(r.PostFormValue(fmt.Sprintf("word%d", i+1)))
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	res, err := s.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: id, Words: words})
	if err != nil {
		s.apiError(w, r, c, err, back)
		return
	}
	if !res.Confirmed {
		p := s.newPage(c, "Confirm the recovery sheet", "recovery")
		p.Error = "Some words do not match your sheet. Check the words marked below and try again."
		p.Data = newConfirmData(id, positions, res.Wrong, from)
		s.render(w, http.StatusUnprocessableEntity, "recovery_confirm.html", p)
		return
	}
	s.flash(c, "Your recovery sheet is confirmed.")
	if from == "welcome" {
		s.redirect(w, r, "/welcome")
		return
	}
	s.redirect(w, r, "/recovery")
}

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
	words := strings.Fields(text)
	if len(words) != sheetWords {
		s.renderImport(w, r, c, http.StatusBadRequest,
			fmt.Sprintf("Type all %d words of the sheet (8 rows of 5 words, then the 2 check words); you typed %d.", sheetWords, len(words)), text)
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	rec, err := s.api.RecoveryImport(ctx, words)
	if err != nil {
		status, msg := apiMessage(err)
		s.renderImport(w, r, c, status, msg, text)
		return
	}
	msg := "The household key was brought back from your sheet."
	if len(rec.Miscopied) > 0 && rec.Notice != "" {
		msg += " " + rec.Notice
	}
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
	p.Data = rs
	s.render(w, http.StatusOK, "recovery_remote.html", p)
}

func (s *Server) recoveryAdoptPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	partner, setID := r.PostFormValue("partner"), r.PostFormValue("set_id")
	if !validID(partner) || !validID(setID) {
		s.renderErrorBack(w, c.sess, http.StatusBadRequest, "This form is damaged; reload the page.", "/recovery/remote-sets")
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	set, err := s.api.RecoveryAdopt(ctx, partner, setID)
	if err != nil {
		s.apiError(w, r, c, err, "/recovery/remote-sets")
		return
	}
	s.flash(c, "The set's definition was brought back. Check its folders before the next backup.")
	s.redirect(w, r, "/sets/"+set.ID)
}
