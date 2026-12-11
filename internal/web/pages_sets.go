package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Backup sets: list, create, edit, delete, run now, snapshots, restore
// (contracts §19.4, §19.9, §19.12).

// everyChoices are the schedule intervals the set form offers.
var everyChoices = []string{"1h", "2h", "3h", "4h", "6h", "8h", "12h", "24h", "2d", "3d", "4d", "5d", "6d", "7d"}

// parseEvery turns "6h", "2d" or "5400s" into seconds.
func parseEvery(v string) (int64, bool) {
	if len(v) < 2 {
		return 0, false
	}
	n, err := strconv.ParseInt(v[:len(v)-1], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	switch v[len(v)-1] {
	case 's':
		return n, true
	case 'h':
		return n * 3600, true
	case 'd':
		return n * 86400, true
	}
	return 0, false
}

// everyOf is the form value of an interval in seconds.
func everyOf(sec int64) string {
	switch {
	case sec%86400 == 0 && sec/86400 > 1:
		return fmt.Sprintf("%dd", sec/86400)
	case sec%3600 == 0:
		return fmt.Sprintf("%dh", sec/3600)
	}
	return fmt.Sprintf("%ds", sec)
}

type setsData struct {
	Sets     []localapi.Set
	Recovery localapi.RecoveryStatus
}

func (s *Server) setsPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	l, err := s.api.Sets(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	p := s.newPage(c, "Backup sets", "sets")
	if l.Recovery.Warning != "" {
		p.RecoveryWarning = sheetNotConfirmed
	}
	p.Data = setsData{Sets: l.Sets, Recovery: l.Recovery}
	s.render(w, http.StatusOK, "sets.html", p)
}

// setForm is the set form's values (create and edit).
type setForm struct {
	// AskLocalOnly: the edit removes every friend; the form asks to
	// confirm that with the confirm_local_only box.
	AskLocalOnly bool
	Edit         bool
	ID           string
	Label        string
	Sources      string
	Excludes     string
	AllFriends   bool
	Friends      []friendChoice
	Every        string
	Choices      []string
	At           string
	JitterMin    string
	KeepDaily    string
	KeepWeekly   string
	KeepMonth    string
	KeepYear     string
	Paused       bool
	// The folder picker, presets and sizes (contracts §32), and how long
	// to keep as a preset.
	FormExtras
	KeepSel keepArg
	// nav and preset: the post only browsed or applied a preset; the
	// form is shown again and nothing is saved.
	nav, preset string
}

// keepArg is the keep-select partial's argument.
type keepArg struct {
	Keep    string // a preset id or "custom"
	Presets []localapi.KeepPreset
}

func keepSel(id string) keepArg { return keepArg{Keep: id, Presets: localapi.KeepPresets} }

// keepFromForm reads "how long to keep" (contracts §32.2): a preset
// chosen in the list gives its numbers; the numbers typed count when the
// list says Custom, or when the list was left as the page showed it and
// the numbers were changed. It returns the preset id in effect and
// writes the numbers to show into the four fields.
func keepFromForm(r *http.Request, daily, weekly, monthly, yearly *string) string {
	id, was := r.PostFormValue("keep"), r.PostFormValue("keep_was")
	ret, ok := localapi.KeepPresetRetention(id)
	if !ok {
		return localapi.KeepCustom
	}
	if id == was {
		typed := []string{*daily, *weekly, *monthly, *yearly}
		preset := []int{ret.KeepDaily, ret.KeepWeekly, ret.KeepMonthly, ret.KeepYearly}
		for i, v := range typed {
			if n, ok := atoi(strings.TrimSpace(v)); !ok || n != preset[i] {
				return localapi.KeepCustom
			}
		}
	}
	*daily, *weekly = strconv.Itoa(ret.KeepDaily), strconv.Itoa(ret.KeepWeekly)
	*monthly, *yearly = strconv.Itoa(ret.KeepMonthly), strconv.Itoa(ret.KeepYearly)
	return id
}

type friendChoice struct {
	ID, Name string
	Checked  bool
}

// choicesWith returns everyChoices plus v when it is not one of them.
func choicesWith(v string) []string {
	for _, c := range everyChoices {
		if c == v {
			return everyChoices
		}
	}
	return append(append([]string{}, everyChoices...), v)
}

// preselected is the destinations a form starts with: the sole friend,
// ticked, when this server has exactly one (the person can untick);
// nothing otherwise. Only forms that choose destinations use it, never
// the edit of an existing set.
func preselected(partners []localapi.Partner) map[string]bool {
	if p, ok := localapi.SoleFriend(partners); ok {
		return map[string]bool{p.ID: true}
	}
	return nil
}

// friendChoices lists the partners, checking those in dest.
func friendChoices(partners []localapi.Partner, dest map[string]bool) []friendChoice {
	out := make([]friendChoice, 0, len(partners))
	for _, p := range partners {
		out = append(out, friendChoice{ID: p.ID, Name: p.Name, Checked: dest[p.ID]})
	}
	return out
}

func (s *Server) setNewPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/sets")
		return
	}
	// Nothing is ticked, except the only friend when there is exactly one
	// (the person can untick); "Every friend" is an explicit choice
	// (contracts §26.2.1).
	std, _ := localapi.KeepPresetRetention(localapi.KeepStandard)
	f := setForm{
		Every: "24h", Choices: everyChoices,
		KeepDaily: strconv.Itoa(std.KeepDaily), KeepWeekly: strconv.Itoa(std.KeepWeekly),
		KeepMonth: strconv.Itoa(std.KeepMonthly), KeepYear: strconv.Itoa(std.KeepYearly),
		KeepSel: keepSel(localapi.KeepStandard),
		Friends: friendChoices(st.Partners, preselected(st.Partners)),
	}
	f.FormExtras = s.extras(ctx, "/sets/new", "", nil)
	p := s.newPage(c, "New backup set", "sets")
	s.withStatus(p, st)
	p.Script = true
	p.Data = f
	s.render(w, http.StatusOK, "set_form.html", p)
}

// formSet reads the set form into a full SetRequest (every pointer set)
// and the form values to show again on an error. create leaves the
// schedule time and jitter to the API's defaults when they are empty.
func (s *Server) formSet(r *http.Request, create bool) (localapi.SetRequest, setForm, error) {
	f := setForm{
		Label:      r.PostFormValue("label"),
		Sources:    r.PostFormValue("sources"),
		Excludes:   r.PostFormValue("excludes"),
		AllFriends: r.PostFormValue("all_friends") != "",
		Every:      r.PostFormValue("every"),
		At:         strings.TrimSpace(r.PostFormValue("at")),
		JitterMin:  strings.TrimSpace(r.PostFormValue("jitter_min")),
		KeepDaily:  r.PostFormValue("keep_daily"),
		KeepWeekly: r.PostFormValue("keep_weekly"),
		KeepMonth:  r.PostFormValue("keep_monthly"),
		KeepYear:   r.PostFormValue("keep_yearly"),
		Paused:     r.PostFormValue("paused") != "",
	}
	f.Choices = choicesWith(f.Every)
	f.KeepSel = keepSel(keepFromForm(r, &f.KeepDaily, &f.KeepWeekly, &f.KeepMonth, &f.KeepYear))
	dest := []string{}
	for _, d := range r.PostForm["dest"] {
		if validID(d) {
			dest = append(dest, d)
		}
	}
	sources, excludes := splitLines(f.Sources), splitLines(f.Excludes)
	sources, f.nav, f.preset = pickerPost(r, sources)
	if f.preset != "" {
		ctx, cancel := apiCtx(r, apiDefault)
		if l, err := s.api.Presets(ctx); err == nil {
			if p, ok := l.Preset(f.preset); ok {
				sources, excludes = applyPreset(p, sources, excludes)
				f.Note = presetNote(p)
			}
		}
		cancel()
	}
	f.Sources, f.Excludes = strings.Join(sources, "\n"), strings.Join(excludes, "\n")
	req := localapi.SetRequest{
		Label: &f.Label, Sources: &sources, Excludes: &excludes,
		AllFriends: &f.AllFriends, Paused: &f.Paused,
		Schedule:  &localapi.SetScheduleRequest{},
		Retention: &localapi.SetRetentionRequest{},
	}
	// Either every friend or the friends ticked, never both (contracts
	// §26.2.1); nothing ticked is home only.
	if f.AllFriends && len(dest) > 0 {
		return req, f, errBothDestinations
	}
	if !f.AllFriends {
		req.Destinations = &dest
	}
	every, ok := parseEvery(f.Every)
	if !ok {
		return req, f, fmt.Errorf("choose how often the set is backed up")
	}
	req.Schedule.IntervalS = &every
	if f.At != "" || !create {
		at := f.At
		req.Schedule.At = &at
	}
	if f.JitterMin != "" || !create {
		n, ok := atoi(f.JitterMin)
		if !ok || n > 60 {
			return req, f, fmt.Errorf("random delay: use a number of minutes from 0 to 60")
		}
		j := int64(n) * 60
		req.Schedule.JitterS = &j
	}
	keeps := []struct {
		v   string
		dst **int
	}{
		{f.KeepDaily, &req.Retention.KeepDaily}, {f.KeepWeekly, &req.Retention.KeepWeekly},
		{f.KeepMonth, &req.Retention.KeepMonthly}, {f.KeepYear, &req.Retention.KeepYearly},
	}
	for _, k := range keeps {
		n, ok := atoi(strings.TrimSpace(k.v))
		if !ok {
			return req, f, fmt.Errorf("snapshots to keep: use whole numbers (0 or more)")
		}
		*k.dst = &n
	}
	return req, f, nil
}

// errBothDestinations: "Every friend" and some friends were ticked
// together (the set form, the wizard's folders step, the device form).
var errBothDestinations = errors.New("Tick either \"Every friend\" or some friends, not both.")

// renderSetForm shows the set form again with an error.
func (s *Server) renderSetForm(w http.ResponseWriter, r *http.Request, c *reqCtx, f setForm, status int, msg string) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	checked := map[string]bool{}
	for _, d := range r.PostForm["dest"] {
		checked[d] = true
	}
	if st, err := s.api.Status(ctx); err == nil {
		f.Friends = friendChoices(st.Partners, checked)
	}
	title, action := "New backup set", "/sets/new"
	if f.Edit {
		title, action = "Edit backup set", "/sets/"+f.ID+"/edit"
	}
	note := f.Note
	f.FormExtras = s.extras(ctx, action, f.nav, splitLines(f.Sources))
	f.Note = note
	p := s.newPage(c, title, "sets")
	p.Error = msg
	p.Script = true
	p.Data = f
	s.render(w, status, "set_form.html", p)
}

func (s *Server) setNewPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	req, f, err := s.formSet(r, true)
	if f.nav != "" || f.preset != "" {
		// Browsing or a preset: the form again, nothing saved.
		s.renderSetForm(w, r, c, f, http.StatusOK, "")
		return
	}
	if err != nil {
		s.renderSetForm(w, r, c, f, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	set, err := s.api.CreateSet(ctx, req)
	if err != nil {
		status, msg := apiMessage(err)
		s.renderSetForm(w, r, c, f, status, msg)
		return
	}
	s.flash(c, "Backup set created.")
	s.redirect(w, r, "/sets/"+set.ID)
}

type setData struct {
	Set      localapi.Set
	Former   []friendChoice        // friends that still hold a copy but are no longer destinations
	Restores []localapi.RestoreJob // restores started from the UI, newest first
	// GrowOn names the destinations whose bwf cannot delete yet (no
	// delete hold): the copies there only grow (contracts §21.11).
	GrowOn []string
}

// restoreLog remembers the restore jobs started through the UI, the last
// few per set, so that the set page can link to them (the local API has
// no list of jobs; jobs live in bwfd's memory only).
type restoreLog struct {
	mu    sync.Mutex
	bySet map[string][]string // newest last
}

const restoresPerSet = 5

func (l *restoreLog) add(setID, jobID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bySet == nil {
		l.bySet = map[string][]string{}
	}
	ids := append(l.bySet[setID], jobID)
	if len(ids) > restoresPerSet {
		ids = ids[len(ids)-restoresPerSet:]
	}
	l.bySet[setID] = ids
}

func (l *restoreLog) of(setID string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.bySet[setID])
}

// setActive: the set page refreshes while something is moving.
func setActive(set localapi.Set) bool {
	if set.Run.State == localapi.RunRunning || set.Run.State == localapi.RunWaiting {
		return true
	}
	for _, d := range set.Destinations {
		if d.Mirror.State == localapi.MirrorCopying {
			return true
		}
	}
	return false
}

// getSet loads the set of the {id} path value; on failure it answered.
func (s *Server) getSet(w http.ResponseWriter, r *http.Request, c *reqCtx) (localapi.Set, bool) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return localapi.Set{}, false
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	set, err := s.api.Set(ctx, id)
	if err != nil {
		s.apiError(w, r, c, err, "/sets")
		return localapi.Set{}, false
	}
	return set, true
}

func (s *Server) setPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	set, ok := s.getSet(w, r, c)
	if !ok {
		return
	}
	p := s.newPage(c, set.Label, "sets")
	if setActive(set) {
		s.autoRefresh(p, r, refreshSet)
	}
	d := setData{Set: set}
	_, d.Former = s.copyHolders(r, set)
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if hasWarningCode(set.Warnings, localapi.WarnMirrorsGrow) {
		if list, err := s.api.Hold(ctx); err == nil {
			for _, dst := range set.Destinations {
				for _, hp := range list.Partners {
					if hp.PartnerID == dst.PartnerID && !hp.Hold.There.Supported {
						d.GrowOn = append(d.GrowOn, dst.Partner)
					}
				}
			}
		}
	}
	ids := s.restores.of(set.ID)
	for i := len(ids) - 1; i >= 0; i-- {
		// A job bwfd no longer knows (it restarted) is left out.
		if job, err := s.api.RestoreStatus(ctx, ids[i]); err == nil {
			d.Restores = append(d.Restores, job)
		}
	}
	p.Data = d
	s.render(w, http.StatusOK, "set.html", p)
}

func (s *Server) setEditPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	set, ok := s.getSet(w, r, c)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/sets/"+set.ID)
		return
	}
	dest := map[string]bool{}
	if !set.AllFriends {
		for _, d := range set.Destinations {
			dest[d.PartnerID] = true
		}
	}
	every := everyOf(set.Schedule.IntervalS)
	f := setForm{
		Edit: true, ID: set.ID, Label: set.Label,
		Sources: strings.Join(set.Sources, "\n"), Excludes: strings.Join(set.Excludes, "\n"),
		AllFriends: set.AllFriends, Friends: friendChoices(st.Partners, dest),
		Every: every, Choices: choicesWith(every), At: set.Schedule.At,
		JitterMin:  strconv.FormatInt(set.Schedule.JitterS/60, 10),
		KeepDaily:  strconv.Itoa(set.Retention.KeepDaily),
		KeepWeekly: strconv.Itoa(set.Retention.KeepWeekly),
		KeepMonth:  strconv.Itoa(set.Retention.KeepMonthly),
		KeepYear:   strconv.Itoa(set.Retention.KeepYearly),
		Paused:     set.Paused,
		KeepSel:    keepSel(localapi.KeepPresetOf(set.Retention)),
	}
	f.FormExtras = s.extras(ctx, "/sets/"+set.ID+"/edit", "", set.Sources)
	p := s.newPage(c, "Edit "+set.Label, "sets")
	s.withStatus(p, st)
	p.Script = true
	p.Data = f
	s.render(w, http.StatusOK, "set_form.html", p)
}

// setEditPost sends every field, so that the result is exactly what the
// form shows.
func (s *Server) setEditPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	req, f, err := s.formSet(r, false)
	f.Edit, f.ID = true, id
	if f.nav != "" || f.preset != "" {
		s.renderSetForm(w, r, c, f, http.StatusOK, "")
		return
	}
	if err != nil {
		s.renderSetForm(w, r, c, f, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	// Taking every friend off a set that goes to friends is confirmed
	// first: one unticked box would otherwise stop all off-site copies.
	if !f.AllFriends && req.Destinations != nil && len(*req.Destinations) == 0 && r.PostFormValue("confirm_local_only") == "" {
		cur, err := s.api.Set(ctx, id)
		if err != nil {
			s.apiError(w, r, c, err, "/sets")
			return
		}
		if cur.AllFriends || len(cur.Destinations) > 0 {
			f.AskLocalOnly = true
			s.renderSetForm(w, r, c, f, http.StatusConflict, fmt.Sprintf(
				"With no friend ticked, %s will no longer be copied to any friend's server (the copies already there stay). Tick \"Keep this set on this server only\" below and save again to confirm.", strconv.Quote(cur.Label)))
			return
		}
	}
	if _, err := s.api.UpdateSet(ctx, id, req); err != nil {
		status, msg := apiMessage(err)
		s.renderSetForm(w, r, c, f, status, msg)
		return
	}
	s.flash(c, "Backup set saved.")
	s.redirect(w, r, "/sets/"+id)
}

func (s *Server) setDeletePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	set, ok := s.getSet(w, r, c)
	if !ok {
		return
	}
	p := s.newPage(c, "Delete "+set.Label, "sets")
	p.Data = setDeleteData{Set: set, Holds: s.destinationHolds(r, set)}
	s.render(w, http.StatusOK, "set_delete.html", p)
}

// setDeleteData is the set delete page: the set, and for the checkbox
// "also delete its copies on friends' boxes" how long each destination
// holds what is deleted there (contracts §21.11).
type setDeleteData struct {
	Set   localapi.Set
	Holds []string // "30 days with Bob"; empty when unknown
}

// destinationHolds describes the delete hold that applies on each of the
// set's destinations ("until approved by Bob", "30 days with Bob"). A
// failure leaves it empty: the page then names no period.
func (s *Server) destinationHolds(r *http.Request, set localapi.Set) []string {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	list, err := s.api.Hold(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, d := range set.Destinations {
		for _, p := range list.Partners {
			if p.PartnerID != d.PartnerID {
				continue
			}
			switch a := p.Hold.There; {
			case !a.Supported:
				out = append(out, "not yet with "+p.Partner+" (an older version: it waits)")
			case a.Effective.UntilApproved:
				out = append(out, "until "+p.Partner+" approves")
			default:
				out = append(out, strconv.Itoa(a.Effective.Days)+" days with "+p.Partner)
			}
		}
	}
	return out
}

func (s *Server) setDeletePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if r.PostFormValue("purge_friends") != "" {
		res, err := s.api.DeleteSetPurgingFriends(ctx, id)
		if err != nil {
			s.apiError(w, r, c, err, "/sets/"+id)
			return
		}
		msg := "Set deleted; its data is kept on this server."
		if len(res.Purges) > 0 {
			msg += " Its copies on your friends' servers are being deleted; they are held there for the delete protection period, then removed (see each friend's page)."
		}
		s.flash(c, msg)
		s.redirect(w, r, "/sets")
		return
	}
	if _, err := s.api.DeleteSet(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/sets/"+id)
		return
	}
	s.flash(c, "Set deleted; its data is kept, here and on your friends' servers.")
	s.redirect(w, r, "/sets")
}

func (s *Server) setRunPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.RunSet(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/sets/"+id)
		return
	}
	s.flash(c, "Backup started.")
	s.redirect(w, r, "/sets/"+id)
}

// setResumePost turns a paused set's schedule on again (the same change as
// unticking Paused on the edit form).
func (s *Server) setResumePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	paused := false
	if _, err := s.api.UpdateSet(ctx, id, localapi.SetRequest{Paused: &paused}); err != nil {
		s.apiError(w, r, c, err, "/sets/"+id)
		return
	}
	s.flash(c, "Backups of this set run on their schedule again.")
	s.redirect(w, r, "/sets/"+id)
}

type snapshotsData struct {
	Set      localapi.Set
	From     string // "local" or a pairing id
	FromName string
	List     localapi.SnapshotList
}

func (s *Server) snapshotsPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	from := r.URL.Query().Get("from")
	if from == "" {
		from = "local"
	}
	if !validFrom(from) {
		s.notFound(w, r)
		return
	}
	set, ok := s.getSet(w, r, c)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	l, err := s.api.Snapshots(ctx, set.ID, from)
	if err != nil {
		s.apiError(w, r, c, err, "/sets/"+set.ID)
		return
	}
	p := s.newPage(c, "Snapshots of "+set.Label, "sets")
	p.Data = snapshotsData{Set: set, From: from, FromName: fromName(set, from), List: l}
	s.render(w, http.StatusOK, "snapshots.html", p)
}

// fromName is "this box" or the friend's name.
func fromName(set localapi.Set, from string) string {
	if from == "local" {
		return "this server"
	}
	for _, d := range set.Destinations {
		if d.PartnerID == from {
			return d.Partner
		}
	}
	return from
}

type restoreFormData struct {
	Set      localapi.Set
	Holders  []friendChoice // friends that hold a copy: destinations, then former ones
	From     string
	Snapshot string
	Target   string
	Include  string
	// NeedForce: the target is in a container and not on a mounted folder;
	// the form offers the "I understand" tick.
	NeedForce bool
	// Folders: where each backed-up folder goes, after "Show where the
	// files go" (contracts §19.12.1).
	Folders []restoreFolderRow
}

// copyHolders lists the friends that hold a copy of set: its
// destinations, then friends whose report still lists the set's
// repository although the set no longer goes there (the copy stays until
// deletion is supported, and a restore from it works).
func (s *Server) copyHolders(r *http.Request, set localapi.Set) (all, former []friendChoice) {
	seen := map[string]bool{}
	for _, d := range set.Destinations {
		all = append(all, friendChoice{ID: d.PartnerID, Name: d.Partner})
		seen[d.PartnerID] = true
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		return all, nil
	}
	for _, p := range st.Partners {
		if seen[p.ID] {
			continue
		}
		for _, repo := range p.MyData.Repositories {
			if repo.ID == set.ID {
				fc := friendChoice{ID: p.ID, Name: p.Name}
				all = append(all, fc)
				former = append(former, fc)
				break
			}
		}
	}
	return all, former
}

func (s *Server) restoreFormPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	q := r.URL.Query()
	from, snap := q.Get("from"), q.Get("snapshot")
	if from == "" || !validFrom(from) {
		from = "local"
	}
	if snap == "" || !validSnapshot(snap) {
		snap = "latest"
	}
	set, ok := s.getSet(w, r, c)
	if !ok {
		return
	}
	p := s.newPage(c, "Restore "+set.Label, "sets")
	holders, _ := s.copyHolders(r, set)
	p.Data = restoreFormData{Set: set, Holders: holders, From: from, Snapshot: snap}
	s.render(w, http.StatusOK, "restore_form.html", p)
}

func (s *Server) restorePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	d := restoreFormData{
		From: r.PostFormValue("from"), Snapshot: strings.TrimSpace(r.PostFormValue("snapshot")),
		Target: strings.TrimSpace(r.PostFormValue("target")), Include: r.PostFormValue("include"),
	}
	if d.Snapshot == "" {
		d.Snapshot = "latest"
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	fail := func(status int, msg string) {
		set, err := s.api.Set(ctx, id)
		if err != nil {
			s.apiError(w, r, c, err, "/sets")
			return
		}
		d.Set = set
		d.Holders, _ = s.copyHolders(r, set)
		p := s.newPage(c, "Restore "+set.Label, "sets")
		p.Error = msg
		p.Data = d
		s.render(w, status, "restore_form.html", p)
	}
	if !validFrom(d.From) || !validSnapshot(d.Snapshot) {
		fail(http.StatusBadRequest, "Choose where to restore from and which snapshot.")
		return
	}
	include := splitLines(d.Include)
	var dests map[string]string
	d.Folders, dests = formFolders(r)
	req := localapi.RestoreRequest{From: d.From, Snapshot: d.Snapshot, Target: d.Target, Force: r.PostFormValue("force") != "",
		Destinations: dests, Plan: r.PostFormValue("action") == "plan"}
	if len(include) > 0 {
		req.Include = include
	}
	job, err := s.api.Restore(ctx, id, req)
	if err != nil {
		d.NeedForce = notMounted(err)
		fail(apiMessage(err))
		return
	}
	if job.State == localapi.RestorePlanned {
		d.Folders = planRows(job.Folders)
		fail(http.StatusOK, "")
		return
	}
	s.restores.add(id, job.ID)
	s.redirect(w, r, "/restores/"+job.ID)
}

// restoreJobData is a restore job with what the page says about it.
type restoreJobData struct {
	localapi.RestoreJob
	FromName string // "this server" or the friend's name
}

func (s *Server) restoreJobPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	job, err := s.api.RestoreStatus(ctx, id)
	if err != nil {
		back := "/sets"
		if s.device {
			back = "/snapshots"
		}
		s.apiError(w, r, c, err, back)
		return
	}
	p := s.newPage(c, "Restore", "sets")
	if job.State == localapi.RestoreRunning {
		s.autoRefresh(p, r, refreshRestore)
	}
	// From is "local" or the friend's name (bwfd's partnerName).
	d := restoreJobData{RestoreJob: job, FromName: "this server"}
	switch {
	case s.device:
		// A device restores from its box (contracts §24.9.6).
		p.Nav = "snapshots"
		d.FromName = "your server"
		if self, err := s.api.DeviceSelf(ctx); err == nil {
			if self.Box.Name != "" {
				d.FromName = self.Box.Name
			}
		}
	case job.From != "local":
		d.FromName = job.From
	}
	p.Data = d
	s.render(w, http.StatusOK, "restore_job.html", p)
}

func (s *Server) restoreCancelPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !validID(id) {
		s.notFound(w, r)
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.CancelRestore(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/restores/"+id)
		return
	}
	s.flash(c, "The restore was stopped; the files restored so far stay in the target folder.")
	s.redirect(w, r, "/restores/"+id)
}

// durationText prints an interval in seconds for the sets list.
func durationText(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case sec%86400 == 0:
		return plural(int(d/(24*time.Hour)), "day")
	case sec%3600 == 0:
		return plural(int(d/time.Hour), "hour")
	}
	return plural(int(d/time.Minute), "minute")
}
