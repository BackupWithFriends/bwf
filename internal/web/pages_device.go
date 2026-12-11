package web

import (
	"context"
	"errors"
	"net/http"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/backupwithfriends/bwf/internal/folders"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// A device's own pages (contracts §24.13.2): its first-run wizard (enter
// the box's code, choose folders), home with "Back
// up now", the backup settings, the history, the snapshots with browsing
// and restore, and its settings with "Forget this box". The box's pages
// are not registered on a device, and these are not registered on a box.
//
// The device code is a secret: it is posted once, never put back into a
// form, a URL or a log line.

// deviceRoleRoutes registers a device's own pages.
func (s *Server) deviceRoleRoutes(h func(string, access, handlerFunc)) {
	h("GET /welcome", accessAdmin, s.deviceWelcomePage)
	h("GET /welcome/connect", accessAdmin, s.enrolPage)
	h("POST /welcome/connect", accessAdmin, s.enrolPost)
	h("POST /welcome/connect/cancel", accessAdmin, s.enrolCancelPost)
	// The paths of earlier versions (/welcome/enrol...), for bookmarks and
	// older builds of the tray.
	h("GET /welcome/enrol", accessPublic, movedTo("/welcome/enrol", "/welcome/connect"))
	h("POST /welcome/enrol", accessAdmin, s.enrolPost)
	h("POST /welcome/enrol/cancel", accessAdmin, s.enrolCancelPost)
	h("GET /welcome/folders", accessAdmin, s.deviceFoldersPage)
	h("POST /welcome/folders", accessAdmin, s.deviceFoldersPost)

	h("GET /{$}", accessAdmin, s.deviceHomePage)
	h("POST /backup/now", accessAdmin, s.deviceBackupNowPost)
	h("GET /backup", accessAdmin, s.deviceBackupPage)
	h("POST /backup", accessAdmin, s.deviceBackupPost)
	h("GET /history", accessAdmin, s.deviceHistoryPage)
	h("GET /snapshots", accessAdmin, s.deviceSnapshotsPage)
	h("GET /snapshots/{id}", accessAdmin, s.deviceBrowsePage)
	h("GET /restore", accessAdmin, s.deviceRestorePage)
	h("POST /restore", accessAdmin, s.deviceRestorePost)
	h("POST /settings/forget", accessAdmin, s.deviceForgetPost)
}

// Reload interval of the enrolment page while the device waits for the
// box's confirmation, and of home while a backup runs.
const refreshEnrol = 5

// deviceWizard is a device's first-run progress, derived from its state
// (contracts §24.13.2): D1 the link is active, D2 there are folders. A
// revoked device has finished it: its home says what happened.
type deviceWizard struct {
	enrolled, folders, revoked bool
	complete                   bool
}

func deviceWizardOf(st localapi.Status) deviceWizard {
	var w deviceWizard
	if d := st.Device; d != nil {
		switch d.Link.State {
		case localapi.LinkActive:
			w.enrolled = true
		case localapi.LinkRevoked:
			w.enrolled, w.revoked = true, true
		}
		w.folders = len(d.Sources) > 0
	}
	w.complete = w.revoked || (w.enrolled && w.folders)
	return w
}

// next is the page of the first step not done, or "/".
func (w deviceWizard) next() string {
	switch {
	case w.complete:
		return "/"
	case !w.enrolled:
		return "/welcome/connect"
	}
	return "/welcome/folders"
}

// wizardWarnings are the device warnings the wizard itself stands for;
// they are not repeated as banners.
var wizardWarnings = map[string]bool{"not_enrolled": true, "enrol_pending": true, "no_sources": true}

// deviceBanners are a device's warnings for the banner area: its own and
// the daemon's, each once, without those the wizard shows.
func deviceBanners(st localapi.Status) []localapi.Warning {
	out := []localapi.Warning{}
	seen := map[string]bool{}
	add := func(ws []localapi.Warning) {
		for _, w := range ws {
			key := w.Code
			if key == "" {
				key = w.Message
			}
			if wizardWarnings[w.Code] || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, w)
		}
	}
	if st.Device != nil {
		add(st.Device.Warnings)
	}
	add(st.Warnings)
	return out
}

// deviceStatus fetches the status; on failure it answered.
func (s *Server) deviceStatus(w http.ResponseWriter, r *http.Request, c *reqCtx) (localapi.Status, bool) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	st, err := s.api.Status(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "")
		return st, false
	}
	if st.Device == nil {
		st.Device = &localapi.DeviceSelf{}
	}
	return st, true
}

func (s *Server) deviceWelcomePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	st, ok := s.deviceStatus(w, r, c)
	if !ok {
		return
	}
	s.redirect(w, r, deviceWizardOf(st).next())
}

// ---- D1: enrol

// enrolData is device_enrol.html's data.
type enrolData struct {
	Link localapi.DeviceEnrolment
}

func (s *Server) enrolPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.renderEnrol(w, r, c, http.StatusOK, "", nil)
}

// renderEnrol shows the enrolment step: the code form, or "connecting to
// BOX" with the six words for information (contracts §29). link, when
// given, is the answer of the call just made; otherwise the page asks for
// the link's state.
func (s *Server) renderEnrol(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, msg string, link *localapi.DeviceEnrolment) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if link == nil {
		l, err := s.enrolStatus(ctx)
		if err != nil {
			s.apiError(w, r, c, err, "/")
			return
		}
		link = &l
	}
	if msg == "" && (link.State == localapi.LinkActive || link.State == localapi.LinkRevoked) {
		s.redirect(w, r, "/welcome")
		return
	}
	p := s.newPage(c, "Connect this client to your server", "")
	if st, err := s.api.Status(ctx); err == nil {
		s.withStatus(p, st)
	}
	p.SetupUnfinished = false
	if link.State == localapi.LinkWaitingBox || link.State == localapi.LinkConfirmNeeded {
		s.autoRefresh(p, r, refreshEnrol)
	}
	p.Error = msg
	p.Data = enrolData{Link: *link}
	s.render(w, status, "device_enrol.html", p)
}

// enrolStatus is the device's link; GET /v1/enrol answers 404 when there
// is none (contracts §24.11.3), which is the state "none" here.
func (s *Server) enrolStatus(ctx context.Context) (localapi.DeviceEnrolment, error) {
	l, err := s.api.EnrolStatus(ctx)
	var ae *localapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return localapi.DeviceEnrolment{State: localapi.LinkNone}, nil
	}
	return l, err
}

// enrolPost enters a device code. The answer shows "connecting" and the
// six words for information; the code is never filled back in.
func (s *Server) enrolPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	code := strings.TrimSpace(r.PostFormValue("code"))
	if code == "" {
		s.renderEnrol(w, r, c, http.StatusBadRequest, "Type the connection code your server shows.", &localapi.DeviceEnrolment{State: localapi.LinkNone})
		return
	}
	// Stretching the code and the rendezvous round trips take a while.
	ctx, cancel := apiCtx(r, apiAccept)
	defer cancel()
	link, err := s.api.Enrol(ctx, code)
	if err != nil {
		status, msg := apiMessage(err)
		// The link may exist anyway (502: saved, bwfd keeps trying).
		cur, lerr := s.enrolStatus(ctx)
		if lerr != nil {
			cur = localapi.DeviceEnrolment{State: localapi.LinkNone}
		}
		s.renderEnrol(w, r, c, status, msg, &cur)
		return
	}
	s.renderEnrol(w, r, c, http.StatusOK, "", &link)
}

// enrolCancelPost is "They do not match" (or cancelling while the box has
// not confirmed).
func (s *Server) enrolCancelPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if err := s.api.EnrolCancel(ctx); err != nil {
		status, msg := apiMessage(err)
		s.renderEnrol(w, r, c, status, msg, nil)
		return
	}
	s.flash(c, "Nothing was connected. Ask for a new connection code on your server and enter it here.")
	s.redirect(w, r, "/welcome/connect")
}

// ---- D2: folders

// cachePatterns are the cache and trash folders of this OS that "Skip
// caches and the trash" adds to the excludes, with the paths expanded
// (contracts §24.9.3, §28.3.1). The web UI runs inside bwfd, as the user
// whose files the device backs up.
func cachePatterns() []string { return folders.CachePatterns(runtime.GOOS, folders.RealEnv()) }

// withCaches adds every cache pattern that is missing to excludes (skip)
// or removes them all.
func withCaches(excludes []string, skip bool) []string {
	all := cachePatterns()
	out := slices.DeleteFunc(slices.Clone(excludes), func(e string) bool { return slices.Contains(all, e) })
	if skip {
		out = append(out, all...)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// skipsCaches reports whether excludes hold the patterns of the earlier
// version, so a device saved before §28.3 still shows the box ticked.
func skipsCaches(excludes []string) bool {
	for _, p := range folders.BaseCachePatterns(runtime.GOOS, folders.RealEnv()) {
		if !slices.Contains(excludes, p) {
			return false
		}
	}
	return true
}

// deviceFoldersData is device_folders.html's data.
type deviceFoldersData struct {
	Sources    string
	SkipCaches bool
	Caches     []string
	Schedule   localapi.SetSchedule
	BoxName    string
	Suggested  bool // the list is a suggestion, not saved yet (contracts §28.3.3)
	NoSuggest  bool // there is none: nothing exists to suggest
	// The folder picker, presets and sizes (contracts §32), and the
	// exclusions the presets added (kept in the form until it is saved).
	FormExtras
	Extra []string
}

// presetFor applies the preset of a post (contracts §32.2) to sources and
// excludes; note says what it did ("" when there was none).
func (s *Server) presetFor(r *http.Request, id string, sources, excludes []string) ([]string, []string, string) {
	if id == "" {
		return sources, excludes, ""
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	l, err := s.api.Presets(ctx)
	if err != nil {
		return sources, excludes, ""
	}
	p, ok := l.Preset(id)
	if !ok {
		return sources, excludes, ""
	}
	sources, excludes = applyPreset(p, sources, excludes)
	return sources, excludes, presetNote(p)
}

// withExtras returns the extras of a form, keeping a preset's note.
func (s *Server) withExtras(r *http.Request, action, nav string, sources []string, note string) FormExtras {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	x := s.extras(ctx, action, nav, sources)
	x.Note = note
	return x
}

func (s *Server) deviceFoldersPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	st, ok := s.deviceStatus(w, r, c)
	if !ok {
		return
	}
	self := st.Device
	p := s.newPage(c, "Choose the folders to back up", "")
	s.withStatus(p, st)
	p.SetupUnfinished = false
	d := deviceFoldersData{
		Sources:    strings.Join(self.Sources, "\n"),
		SkipCaches: len(self.Sources) == 0 || skipsCaches(self.Excludes),
		Caches:     cachePatterns(), Schedule: self.Schedule, BoxName: self.Box.Name,
	}
	if len(self.Sources) == 0 {
		// Suggested folders (contracts §28.3.3). An older bwfd answers 404,
		// and the page is as before. Nothing is saved here.
		ctx, cancel := apiCtx(r, apiDefault)
		sg, err := s.api.DeviceSuggestions(ctx)
		cancel()
		if err == nil {
			if len(sg.Sources) > 0 {
				d.Suggested = true
				d.Sources = strings.Join(sg.Sources, "\n")
				d.Caches = sg.Excludes
			} else {
				d.NoSuggest = true
			}
		}
	}
	d.FormExtras = s.withExtras(r, "/welcome/folders", "", splitLines(d.Sources), "")
	p.Script = true
	p.Data = d
	s.render(w, http.StatusOK, "device_folders.html", p)
}

// deviceFoldersPost saves the folders and starts the first backup.
func (s *Server) deviceFoldersPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	sources, nav, preset := pickerPost(r, splitLines(r.PostFormValue("sources")))
	var extra []string
	for _, x := range r.PostForm["extra_excludes"] {
		if x = strings.TrimSpace(x); x != "" && !slices.Contains(extra, x) {
			extra = append(extra, x)
		}
	}
	sources, extra, note := s.presetFor(r, preset, sources, extra)
	skip := r.PostFormValue("skip_caches") != ""
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	self, err := s.api.DeviceSelf(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/welcome")
		return
	}
	again := func(status int, msg string) {
		p := s.newPage(c, "Choose the folders to back up", "")
		p.Error = msg
		p.Script = true
		p.Data = deviceFoldersData{Sources: strings.Join(sources, "\n"), SkipCaches: skip, Caches: cachePatterns(),
			Schedule: self.Schedule, BoxName: self.Box.Name, Extra: extra,
			FormExtras: s.withExtras(r, "/welcome/folders", nav, sources, note)}
		s.render(w, status, "device_folders.html", p)
	}
	if nav != "" || preset != "" {
		// Browsing or a preset: the page again, nothing saved.
		again(http.StatusOK, "")
		return
	}
	excludes := self.Excludes
	for _, x := range extra {
		if !slices.Contains(excludes, x) {
			excludes = append(excludes, x)
		}
	}
	excludes = withCaches(excludes, skip)
	if _, err := s.api.UpdateDeviceSettings(ctx, localapi.DeviceSettingsRequest{Sources: &sources, Excludes: &excludes}); err != nil {
		again(apiMessage(err))
		return
	}
	// The first backup starts now, not at the next scheduled time. A
	// failure (the box not reachable yet, say) shows on home and must not
	// stop the wizard.
	_, _ = s.api.DeviceRunNow(ctx)
	s.flash(c, "The folders were saved. The first backup starts now.")
	s.redirect(w, r, "/")
}

// ---- Home, back up now, backup settings, history

// deviceHomeData is device_home.html's data.
type deviceHomeData struct {
	Self    localapi.DeviceSelf
	Revoked bool
}

func (s *Server) deviceHomePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	st, ok := s.deviceStatus(w, r, c)
	if !ok {
		return
	}
	wz := deviceWizardOf(st)
	if !wz.complete {
		s.redirect(w, r, "/welcome")
		return
	}
	p := s.newPage(c, "Home", "home")
	s.withStatus(p, st)
	if st.Device.Run.State == localapi.DeviceRunRunning || st.Device.Run.State == localapi.DeviceRunWaiting {
		s.autoRefresh(p, r, refreshSet)
	}
	p.Data = deviceHomeData{Self: *st.Device, Revoked: wz.revoked}
	s.render(w, http.StatusOK, "device_home.html", p)
}

// deviceBackupNowPost is "Back up now"; the outcome is the flash on home.
func (s *Server) deviceBackupNowPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	run, err := s.api.DeviceRunNow(ctx)
	switch {
	case err != nil:
		_, msg := apiMessage(err)
		s.flash(c, "No backup was started: "+msg)
	case run.State == localapi.DeviceRunWaiting:
		s.flash(c, "Your server is not connected now. The backup starts as soon as it is.")
	default:
		s.flash(c, "A backup started.")
	}
	s.redirect(w, r, "/")
}

// deviceBackupData is device_backup.html's data (also shown again after
// an error).
type deviceBackupData struct {
	Sources, Excludes string
	Every             string
	Choices           []string
	// At and Until are the backup window, "start between At and Until"
	// (contracts §25.5): the schedule's at and at + jitter.
	At, Until string
	Paused    bool
	// The folder picker, presets and sizes (contracts §32).
	FormExtras
}

func (s *Server) deviceBackupPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	st, ok := s.deviceStatus(w, r, c)
	if !ok {
		return
	}
	self := st.Device
	every := everyOf(self.Schedule.IntervalS)
	if self.Schedule.IntervalS <= 0 {
		every = "24h"
	}
	p := s.newPage(c, "Backup settings", "backup")
	s.withStatus(p, st)
	p.Data = deviceBackupData{
		Sources: strings.Join(self.Sources, "\n"), Excludes: strings.Join(self.Excludes, "\n"),
		Every: every, Choices: choicesWith(every), At: self.Schedule.At,
		Until: localapi.WindowEnd(self.Schedule.At, self.Schedule.JitterS), Paused: self.Paused,
		FormExtras: s.withExtras(r, "/backup", "", self.Sources, ""),
	}
	p.Script = true
	s.render(w, http.StatusOK, "device_backup.html", p)
}

func (s *Server) deviceBackupPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	d := deviceBackupData{
		Sources: r.PostFormValue("sources"), Excludes: r.PostFormValue("excludes"),
		Every: r.PostFormValue("every"), At: strings.TrimSpace(r.PostFormValue("at")),
		Until: strings.TrimSpace(r.PostFormValue("until")), Paused: r.PostFormValue("paused") != "",
	}
	d.Choices = choicesWith(d.Every)
	srcs, nav, preset := pickerPost(r, splitLines(d.Sources))
	srcs, exs, note := s.presetFor(r, preset, srcs, splitLines(d.Excludes))
	d.Sources, d.Excludes = strings.Join(srcs, "\n"), strings.Join(exs, "\n")
	fail := func(status int, msg string) {
		p := s.newPage(c, "Backup settings", "backup")
		p.Error = msg
		p.Script = true
		d.FormExtras = s.withExtras(r, "/backup", nav, srcs, note)
		p.Data = d
		s.render(w, status, "device_backup.html", p)
	}
	if nav != "" || preset != "" {
		// Browsing or a preset: the page again, nothing saved.
		fail(http.StatusOK, "")
		return
	}
	every, ok := parseEvery(d.Every)
	if !ok {
		fail(http.StatusBadRequest, "Choose how often this client backs up.")
		return
	}
	at, jitter, err := localapi.ParseWindow(d.At, d.Until)
	if err != nil {
		fail(http.StatusBadRequest, "Start between: "+err.Error()+".")
		return
	}
	if jitter >= every {
		fail(http.StatusBadRequest, "Start between: the window must be shorter than the time between backups.")
		return
	}
	d.At = at
	sources, excludes := splitLines(d.Sources), splitLines(d.Excludes)
	req := localapi.DeviceSettingsRequest{
		Sources: &sources, Excludes: &excludes, Paused: &d.Paused,
		Schedule: &localapi.SetScheduleRequest{IntervalS: &every, At: &d.At, JitterS: &jitter},
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.UpdateDeviceSettings(ctx, req); err != nil {
		fail(apiMessage(err))
		return
	}
	s.flash(c, "The backup settings were saved.")
	s.redirect(w, r, "/backup")
}

type deviceHistoryData struct {
	Runs []localapi.DeviceRun
}

func (s *Server) deviceHistoryPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	st, ok := s.deviceStatus(w, r, c)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	h, err := s.api.DeviceHistory(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	p := s.newPage(c, "History", "history")
	s.withStatus(p, st)
	p.Data = deviceHistoryData{Runs: h.Runs}
	s.render(w, http.StatusOK, "device_history.html", p)
}

// ---- Snapshots, browse, restore

type deviceSnapshotsData struct {
	List    localapi.SnapshotList
	BoxName string
}

func (s *Server) deviceSnapshotsPage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	st, ok := s.deviceStatus(w, r, c)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	l, err := s.api.DeviceSnapshots(ctx)
	if err != nil {
		s.apiError(w, r, c, err, "/")
		return
	}
	p := s.newPage(c, "Snapshots", "snapshots")
	s.withStatus(p, st)
	p.Data = deviceSnapshotsData{List: l, BoxName: st.Device.Box.Name}
	s.render(w, http.StatusOK, "device_snapshots.html", p)
}

// validSnapPath reports whether p is an absolute path inside a snapshot:
// restic writes them with forward slashes on every OS ("/C/Users/..." on
// Windows). Relative paths, ".." and control characters are refused.
func validSnapPath(p string) bool {
	if !strings.HasPrefix(p, "/") || len(p) > 4096 || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	return path.Clean(p) == p
}

// browseEntry is one entry of a folder in a snapshot.
type browseEntry struct {
	localapi.LsEntry
	Path string // its full path in the snapshot
	Dir  bool
}

type deviceBrowseData struct {
	Snapshot  string
	Path      string
	Up        string // the parent folder, "" at the top
	Entries   []browseEntry
	Truncated bool
}

func (s *Server) deviceBrowsePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	if !snapshotRE.MatchString(id) {
		s.notFound(w, r)
		return
	}
	dir := r.URL.Query().Get("path")
	if dir == "" {
		dir = "/"
	}
	if !validSnapPath(dir) {
		s.renderErrorBack(w, c.sess, http.StatusBadRequest, "Choose a folder by its full path in the snapshot, starting with /.", "/snapshots")
		return
	}
	ctx, cancel := apiCtx(r, apiSlow)
	defer cancel()
	ls, err := s.api.DeviceLs(ctx, id, dir)
	if err != nil {
		s.apiError(w, r, c, err, "/snapshots")
		return
	}
	d := deviceBrowseData{Snapshot: id, Path: dir, Truncated: ls.Truncated}
	if dir != "/" {
		d.Up = path.Dir(dir)
	}
	for _, e := range ls.Entries {
		d.Entries = append(d.Entries, browseEntry{LsEntry: e, Path: path.Join(dir, e.Name), Dir: e.Type == "dir"})
	}
	p := s.newPage(c, "Snapshot "+short(id), "snapshots")
	p.Data = d
	s.render(w, http.StatusOK, "device_browse.html", p)
}

// deviceRestoreData is device_restore.html's data.
type deviceRestoreData struct {
	Snapshot, Target, Include string
	NeedForce                 bool               // see restoreFormData
	Folders                   []restoreFolderRow // see restoreFormData
	Example                   restoreExample
}

func (s *Server) deviceRestorePage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	q := r.URL.Query()
	d := deviceRestoreData{Snapshot: q.Get("snapshot"), Example: thisRestoreExample()}
	if d.Snapshot == "" || !validSnapshot(d.Snapshot) {
		d.Snapshot = "latest"
	}
	var inc []string
	for _, p := range q["include"] {
		if validSnapPath(p) {
			inc = append(inc, p)
		}
	}
	d.Include = strings.Join(inc, "\n")
	p := s.newPage(c, "Restore files", "snapshots")
	p.Data = d
	s.render(w, http.StatusOK, "device_restore.html", p)
}

func (s *Server) deviceRestorePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	d := deviceRestoreData{
		Snapshot: strings.TrimSpace(r.PostFormValue("snapshot")), Target: strings.TrimSpace(r.PostFormValue("target")),
		Include: r.PostFormValue("include"), Example: thisRestoreExample(),
	}
	if d.Snapshot == "" {
		d.Snapshot = "latest"
	}
	fail := func(status int, msg string) {
		p := s.newPage(c, "Restore files", "snapshots")
		p.Error = msg
		p.Data = d
		s.render(w, status, "device_restore.html", p)
	}
	if !validSnapshot(d.Snapshot) {
		fail(http.StatusBadRequest, "Snapshot: use \"latest\" or a snapshot ID.")
		return
	}
	var dests map[string]string
	d.Folders, dests = formFolders(r)
	req := localapi.DeviceRestoreRequest{Snapshot: d.Snapshot, Target: d.Target, Force: r.PostFormValue("force") != "",
		Destinations: dests, Plan: r.PostFormValue("action") == "plan"}
	if inc := splitLines(d.Include); len(inc) > 0 {
		req.Include = inc
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	job, err := s.api.DeviceRestore(ctx, req)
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
	s.redirect(w, r, "/restores/"+job.ID)
}

// ---- Settings: forget the box

// deviceForgetPost is "Forget this box": the device's link and the
// tunnel peer are removed (its folders, schedule and history stay), so
// that a new code can be entered. It does not tell the box.
func (s *Server) deviceForgetPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	fail := func(status int, msg string) { s.renderSettings(w, r, c, status, msg, nil) }
	if r.PostFormValue("confirm") == "" {
		fail(http.StatusBadRequest, "Tick the box to confirm that this client should forget its server.")
		return
	}
	if !s.reauth(w, r, c, "password", fail) {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	cur, _ := s.enrolStatus(ctx)
	pending := cur.State == localapi.LinkConfirmNeeded || cur.State == localapi.LinkWaitingBox
	if err := s.api.EnrolForget(ctx); err != nil {
		fail(apiMessage(err))
		return
	}
	if pending {
		s.flash(c, "The connection was cancelled. Ask your server for a new connection code and enter it here; this client's folders and schedule are kept.")
		s.redirect(w, r, "/welcome")
		return
	}
	s.flash(c, "This client forgot its server. Enter a new connection code to connect it again; its folders and schedule are kept.")
	s.redirect(w, r, "/welcome")
}

// linkWord is a device link's state in plain words.
func linkWord(st string) string {
	switch st {
	case localapi.LinkConfirmNeeded, localapi.LinkWaitingBox:
		return "◐ Connecting to its server"
	case localapi.LinkActive:
		return "✓ Connected to its server"
	case localapi.LinkRevoked:
		return "○ Removed by its server"
	case localapi.LinkNone, "":
		return "○ Not connected to a server"
	}
	return st
}

// devRunWord is a device's run state in plain words.
func devRunWord(run localapi.DeviceRunInfo) string {
	switch run.State {
	case localapi.DeviceRunIdle:
		if run.LastSuccessAt.IsZero() {
			return "! Not backed up yet"
		}
		return "✓ Idle, waiting for the next backup"
	case localapi.DeviceRunWaiting:
		return "◐ Waiting for the server to be reachable"
	case localapi.DeviceRunRunning:
		return "◐ Backing up now"
	case localapi.DeviceRunPaused:
		return "○ Paused"
	case localapi.DeviceRunUnavailable:
		return "! Cannot run: restic is not available"
	}
	return run.State
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func itoa64(n int64) string {
	if n < 0 {
		n = 0
	}
	return strconv.FormatInt(n, 10)
}
