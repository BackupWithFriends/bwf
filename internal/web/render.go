package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Templates and static files are embedded; nothing is read from disk at
// run time except the certificate (contracts §20.1).
//
//go:embed templates static
var assets embed.FS

// page is what every template gets. Data is the page's own part.
type page struct {
	Title    string
	Nav      string // the active nav entry
	CSRF     string // the session's token, for the "csrf" partial
	SignedIn bool
	Box      string // this box's display name, when known
	// Device: the server serves a device (contracts §24.13.2): the nav
	// and the shared pages use the device's wording and links.
	Device   bool
	Software string
	Flash    string
	Refresh  int // meta refresh seconds; 0: none (set with autoRefresh)
	// RefreshTo: go to this page at once (the sign-in link's answer,
	// contracts §26.8.3, §28.2.3). Only a path that
	// localapi.ValidLinkNext accepts is rendered.
	RefreshTo string
	// RefreshOff: the page would reload by itself but the user turned it
	// off (?refresh=0); Path is the page's path, to turn it on again.
	RefreshOff bool
	Path       string
	Script     bool // include app.js (copy and print buttons)
	// Banners.
	SetupUnfinished bool
	RecoveryWarning string // web wording, not the daemon's CLI hint
	// SheetReprint names the friends paired after the sheet was last
	// shown: the printed sheet does not list them (Home and Recovery).
	SheetReprint []string
	BoxWarnings  []localapi.Warning
	// Error is the form error shown at the top (#form-error).
	Error string
	Data  any
}

// usageArg is the "usage" partial's argument.
type usageArg struct {
	Used, Quota uint64
	Pct         int
}

// hostRefusedData is the 421 page's data.
type hostRefusedData struct{ Host string }

// errorData is error.html's Data.
type errorData struct {
	Status  int
	Message string
	Back    string // a link back, or ""
	Login   bool   // offer a sign-in link
}

// pageTemplates are the page files, each parsed with layout.html and
// partials.html into its own template.
var pageTemplates = []string{
	"error.html", "setup.html", "login.html", "signin_done.html",
	"welcome_role.html", "welcome_role_client.html", "welcome_name.html", "welcome_folders.html", "welcome_sheet.html", "welcome_friend.html",
	"dashboard.html", "friends.html", "friend.html",
	"invite_new.html", "invite_created.html", "invite.html", "accept.html", "accept_link.html",
	"sets.html", "set.html", "set_form.html", "set_delete.html", "snapshots.html", "restore_form.html", "restore_job.html",
	"recovery.html", "recovery_sheet.html", "recovery_confirm.html", "recovery_import.html", "recovery_remote.html",
	"settings.html", "diagnostics.html", "hold_approve.html",
	"unpair.html", "unpair_delete.html", "replace.html", "replace_confirm.html", "fetch_job.html",
	// Devices on a box (contracts §24.13.3).
	"devices.html", "device_new.html", "device_code.html", "device_enrolment.html", "device.html", "device_revoke.html",
	// A device's own pages (contracts §24.13.2).
	"device_enrol.html", "device_folders.html", "device_home.html", "device_backup.html", "device_history.html",
	"device_snapshots.html", "device_browse.html", "device_restore.html", "device_settings.html",
}

// parseTemplates parses every page; a parse error fails New.
func (s *Server) parseTemplates() error {
	funcs := s.funcs()
	s.pages = map[string]*template.Template{}
	for _, name := range pageTemplates {
		t, err := template.New(name).Funcs(funcs).ParseFS(assets,
			"templates/layout.html", "templates/partials.html", "templates/"+name)
		if err != nil {
			return fmt.Errorf("web: template %s: %w", name, err)
		}
		s.pages[name] = t
	}
	t, err := template.New("host_refused.html").Funcs(funcs).ParseFS(assets, "templates/host_refused.html")
	if err != nil {
		return fmt.Errorf("web: template host_refused.html: %w", err)
	}
	s.standalone = t
	return nil
}

// funcs are the template functions (contracts §20.9).
func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		"bytes": localapi.FormatQuota,
		// Where a restore puts a backed-up folder by default (contracts §19.12.1).
		"restoredAs": restoredAs,
		// Notes on folders a restore would rename (contracts §19.12.1).
		"restoreClashes": restoreClashes,
		// The example target folder of this computer's system.
		"restoreInto": func() string { return thisRestoreExample().Into },
		// A folder's size in the picker (contracts §32).
		"sizeText": localapi.SizeText,
		// Where a device's set is copied (contracts §25.3).
		"copies": localapi.Copies,
		// The end of a device's backup window (contracts §25.5).
		"windowEnd": localapi.WindowEnd,
		"ubytes": func(n int64) string {
			if n < 0 {
				n = 0
			}
			return localapi.FormatQuota(uint64(n))
		},
		"pct": func(used, total uint64) int {
			if total == 0 {
				return 0
			}
			return int(math.Round(float64(used) * 100 / float64(total)))
		},
		"when": func(t time.Time) string {
			if t.IsZero() {
				return "never"
			}
			return t.Local().Format("2006-01-02 15:04 MST")
		},
		"rfc3339": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.UTC().Format(time.RFC3339)
		},
		"ago": func(t time.Time) string {
			if t.IsZero() {
				return "never"
			}
			return relTime(s.now().Sub(t), "ago")
		},
		"until": func(t time.Time) string {
			if t.IsZero() {
				return "not planned"
			}
			return relTime(t.Sub(s.now()), "from now")
		},
		"short": func(id string) string {
			if len(id) > 8 {
				return id[:8]
			}
			return id
		},
		"days":        func(sec int64) string { return relTime(time.Duration(sec)*time.Second, "") },
		"connWord":    connWord,
		"connShape":   connShape,
		"runWord":     runWord,
		"runText":     runText,
		"offsite":     offsite,
		"mirrorWord":  mirrorWord,
		"restoreWord": restoreWord,
		"plainError":  plainError,
		"noFit":       noFit,
		"latestThere": latestThere,
		"actionable":  actionable,
		"inviteWord":  inviteWord,
		"join":        strings.Join,
		"holdValue":   holdText,
		"holdSetting": holdSettingText,
		"holdArgs":    func(page *page, p localapi.Partner) holdArgs { return holdArgs{Page: page, P: p} },
		"every":       durationText,
		"usage": func(used, quota uint64) usageArg {
			pct := 0
			if quota > 0 {
				pct = int(math.Round(float64(used) * 100 / float64(quota)))
			}
			return usageArg{Used: used, Quota: quota, Pct: pct}
		},
		"lines":  func(l []string) string { return strings.Join(l, "\n") },
		"add":    func(a, b int) int { return a + b },
		"isZero": func(t time.Time) bool { return t.IsZero() },
		// pendingRemoval: a removal record not yet told to the friend
		// (contracts §23.2.5).
		"pendingRemoval": pendingRemoval,
		// Devices (contracts §24.13).
		"enrolWord":   enrolWord,
		"linkWord":    linkWord,
		"devConnWord": devConnWord,
		"devRunWord":  devRunWord,
		// Values the API keeps, in words (contracts §30).
		"eventWord":   localapi.EventKindWord,
		"historyKind": localapi.HistoryKindWord,
		// A running backup's progress (contracts §28.5.5).
		"progressText": func(p *localapi.RunProgress) string {
			if p == nil {
				return ""
			}
			return localapi.ProgressText(*p)
		},
		"progressPct": func(p *localapi.RunProgress) int {
			if p == nil {
				return 0
			}
			return localapi.ProgressPercent(*p)
		},
		"resultWord":    resultWord,
		"devicesWarned": devicesWithWarnings,
		"devicesJoined": devicesJoined,
		// inconsistent: a device snapshot whose own time is far from its
		// arrival (contracts §24.10).
		"inconsistent": func(b *bool) bool { return b != nil && !*b },
		"ptrTime": func(t *time.Time) time.Time {
			if t == nil {
				return time.Time{}
			}
			return *t
		},
	}
}

// relTime prints a duration in plain words: "3 hours ago", "in 2 days".
func relTime(d time.Duration, suffix string) string {
	neg := d < 0
	if neg {
		d = -d
	}
	var s string
	switch {
	case d < time.Minute:
		s = "less than a minute"
	case d < time.Hour:
		s = plural(int(d/time.Minute), "minute")
	case d < 48*time.Hour:
		s = plural(int(d/time.Hour), "hour")
	default:
		s = plural(int(d/(24*time.Hour)), "day")
	}
	switch {
	case suffix == "":
		return s
	case neg && suffix == "ago":
		return "in " + s
	case neg:
		return s + " ago"
	}
	return s + " " + suffix
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// Word maps: each documented state becomes a plain phrase with a shape
// (status is never colour alone); unknown values print as themselves.

func connWord(c string) string {
	switch c {
	case localapi.Connected:
		return "Connected"
	case localapi.Connecting:
		return "Connecting…"
	case localapi.Disconnected:
		return "Not connected"
	}
	return c
}

func connShape(c string) string {
	switch c {
	case localapi.Connected:
		return "●"
	case localapi.Connecting:
		return "◐"
	}
	return "○"
}

func runWord(st string) string {
	switch st {
	case localapi.RunIdle:
		return "✓ Idle, waiting for the next backup"
	case localapi.RunWaiting:
		return "◐ Waiting for another backup to finish"
	case localapi.RunRunning:
		return "◐ Backing up now"
	case localapi.RunPaused:
		return "○ Paused"
	case localapi.RunUnavailable:
		return "! Cannot run: restic is not available"
	}
	return st
}

// runText is a set's run state for people: runWord, except that a set
// that never had a successful backup is never shown as fine.
func runText(run localapi.SetRun) string {
	if run.LastSuccessAt.IsZero() {
		switch run.State {
		case localapi.RunIdle:
			return "! Not backed up yet"
		case localapi.RunRunning:
			return "◐ Making the first backup now"
		}
	}
	return runWord(run.State)
}

// latestThere reports whether a set's latest successful backup is on a
// friend's box. A snapshot's time is when restic started it, after bwfd
// recorded LastRunAt, so when the last run is the successful one the
// friend holds it exactly when its newest snapshot is not older than
// LastRunAt. Comparing with LastSuccessAt (the end of the run) would
// always say "not there", and a round's LastCompleteAt can be later than
// the backup although the round listed the repository before the new
// snapshot (rounds run alongside backups). After a failed run the start
// of the last successful one is not known; then a round must have
// completed after it, which is right unless that round overlapped it.
func latestThere(run localapi.SetRun, m localapi.MirrorState) bool {
	switch {
	case run.LastSuccessAt.IsZero():
		return true // nothing to be there yet; the page says so elsewhere
	case m.NewestSnapshotMirrored == "":
		return false
	case !run.LastRunAt.After(run.LastSuccessAt):
		return !m.NewestSnapshotMirroredAt.Before(run.LastRunAt)
	}
	return m.LastCompleteAt.After(run.LastSuccessAt)
}

// actionable drops the informational "copies only grow" note from a
// warning list: it is shown once, as a note on the set page naming the
// friends whose bwf cannot delete yet, instead of as a warning banner on
// every page (M6 review; contracts §21.11).
func actionable(ws []localapi.Warning) []localapi.Warning {
	out := make([]localapi.Warning, 0, len(ws))
	for _, w := range ws {
		if w.Code != localapi.WarnMirrorsGrow {
			out = append(out, w)
		}
	}
	return out
}

// noFit reports whether a friend's alerts say that my data does not fit
// in the space they offer (a copy stopped at their quota).
func noFit(alerts []localapi.Alert) bool {
	for _, a := range alerts {
		if a.Condition == "quota_my_data" {
			return true
		}
	}
	return false
}

// offsite reports whether at least one friend holds a copy of the set.
func offsite(set localapi.Set) bool {
	for _, d := range set.Destinations {
		if d.Mirror.NewestSnapshotMirrored != "" {
			return true
		}
	}
	return false
}

func mirrorWord(st string) string {
	switch st {
	case localapi.MirrorIdle:
		return "✓ Copy up to date"
	case localapi.MirrorCopying:
		return "◐ Copying now"
	case localapi.MirrorWaiting:
		return "○ Waiting (friend not connected, or no backup yet)"
	case localapi.MirrorError:
		return "! The last copy failed; retrying"
	case localapi.MirrorQuotaFull:
		return "! Does not fit in the space they offer you"
	case localapi.MirrorSetLimit:
		return "! Their server stores no more sets from you"
	case localapi.MirrorUnsupported:
		return "! Their bwf is too old to store backup sets"
	case localapi.MirrorDamaged:
		return "! Some copied files are damaged on their server"
	}
	return st
}

func restoreWord(st string) string {
	switch st {
	case localapi.RestoreRunning:
		return "◐ Restoring"
	case localapi.RestoreDone:
		return "✓ Done"
	case localapi.RestoreFailed:
		return "! Failed"
	}
	return st
}

func inviteWord(st string) string {
	switch st {
	case localapi.InviteWaiting:
		return "◐ Waiting for your friend to accept"
	case localapi.InvitePaired:
		return "✓ Paired"
	case localapi.InviteFailed:
		return "! Pairing failed"
	case localapi.InviteExpired:
		return "○ Expired"
	case localapi.InviteCancelled:
		return "○ Cancelled"
	}
	return st
}

// boxName caches this box's display name from the last Status or
// Settings answer, for the header of pages that make neither call.
type nameCache struct{ v atomic.Pointer[string] }

func (c *nameCache) set(n string) {
	if n != "" {
		c.v.Store(&n)
	}
}

func (c *nameCache) get() string {
	if p := c.v.Load(); p != nil {
		return *p
	}
	return ""
}

// newPage starts a page for a request.
func (s *Server) newPage(c *reqCtx, title, nav string) *page {
	p := &page{Title: title, Nav: nav, Software: s.cfg.Software, Box: s.box.get(), Device: s.device}
	if c != nil && c.sess != nil {
		p.CSRF = c.sess.csrf
		p.SignedIn = c.sess.authenticated
		if p.SignedIn {
			p.Flash = s.sessions.takeFlash(c.sess)
		}
	}
	return p
}

// Reload intervals of pages that follow something in progress. They are
// long enough to read and select text between reloads, and every such
// page has a link that turns reloading off (WCAG 2.2.1).
const (
	refreshConnecting = 15 // a friend's connection check
	refreshInvite     = 15 // an invite waiting to be accepted
	refreshSet        = 15 // a backup or copy running
	refreshRestore    = 10 // a restore running
)

// autoRefresh makes the page reload every secs seconds, unless the user
// turned that off with ?refresh=0.
func (s *Server) autoRefresh(p *page, r *http.Request, secs int) {
	p.Path = r.URL.Path
	if r.URL.Query().Get("refresh") == "0" {
		p.RefreshOff = true
		return
	}
	p.Refresh = secs
}

// withStatus fills the header and banners from a status answer.
func (s *Server) withStatus(p *page, st localapi.Status) {
	if s.device {
		// A device has no household key, sheet or friends: its header
		// names the device, and its banners are its own warnings and an
		// unfinished device wizard (contracts §24.13.2).
		name := st.Box.DisplayName
		p.BoxWarnings = deviceBanners(st)
		if st.Device != nil {
			if n := st.Device.Link.DeviceName; n != "" {
				name = n
			}
		}
		s.box.set(name)
		p.Box = name
		p.SetupUnfinished = p.SignedIn && !deviceWizardOf(st).complete
		return
	}
	s.box.set(st.Box.DisplayName)
	p.Box = st.Box.DisplayName
	// The daemon's warning ends with CLI commands; the UI says it in its
	// own words, keyed on the warning being set.
	if st.Recovery.Warning != "" {
		p.RecoveryWarning = sheetNotConfirmed
	}
	if rec := st.Recovery; rec.Initialized && !rec.SheetShownAt.IsZero() {
		for _, pt := range st.Partners {
			if pt.CreatedAt.After(rec.SheetShownAt) {
				p.SheetReprint = append(p.SheetReprint, pt.Name)
			}
		}
	}
	p.BoxWarnings = st.Warnings
	p.SetupUnfinished = p.SignedIn && !s.wizard(st).Complete
}

// sheetNotConfirmed is the banner while the sheet is not confirmed.
const sheetNotConfirmed = "Your recovery sheet is not confirmed. Without it, nobody can read your backups if this server is lost."

// render executes a page template into a buffer, then writes it with the
// HTML headers. A template error is a 500 without details.
func (s *Server) render(w http.ResponseWriter, status int, name string, p *page) {
	t, ok := s.pages[name]
	if !ok {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if p.RefreshTo != "" && !localapi.ValidLinkNext(p.RefreshTo) {
		p.RefreshTo = "" // never another site (contracts §28.2.6)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", p); err != nil {
		s.log.Error("web UI: template failed", "template", name, "err", err)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal error\n"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

// renderError renders error.html.
func (s *Server) renderError(w http.ResponseWriter, r *http.Request, sess *session, status int, msg string) {
	s.renderErrorBack(w, sess, status, msg, "")
}

func (s *Server) renderErrorBack(w http.ResponseWriter, sess *session, status int, msg, back string) {
	p := s.newPage(&reqCtx{sess: sess}, errorHeading(status), "")
	p.Data = errorData{Status: status, Message: msg, Back: back}
	s.render(w, status, "error.html", p)
}

// errorHeading is an error page's heading in plain words (the status
// code itself is in the answer, not in the page).
func errorHeading(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "Please check what you entered"
	case http.StatusForbidden:
		return "Not allowed"
	case http.StatusNotFound:
		return "Not found"
	case http.StatusMethodNotAllowed:
		return "This address cannot be used that way"
	case http.StatusConflict:
		return "Could not do that now"
	case http.StatusRequestEntityTooLarge:
		return "Too much to send"
	case http.StatusTooManyRequests:
		return "Too many attempts"
	case http.StatusBadGateway:
		return "bwfd did not answer"
	case http.StatusServiceUnavailable:
		return "The server is busy"
	case http.StatusNotImplemented:
		return "Not available yet"
	}
	return "Something went wrong"
}

// transportDetail matches the Go transport detail some daemon errors end
// with, such as (read the config: Get "http://[fd39::1]:8000/...":
// context canceled).
var transportDetail = regexp.MustCompile(`\s*\([^()]*"https?://[^"]*"[^()]*\)`)

// fieldPrefix matches the field name a local API 400 starts with, such
// as "sources: " or "target: ".
var fieldPrefix = regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)*: `)

// plainError drops transport details from an error shown on a page.
func plainError(msg string) string { return transportDetail.ReplaceAllString(msg, "") }

// renderHostRefused renders the standalone 421 page (no session, no
// forms, no layout).
func (s *Server) renderHostRefused(w http.ResponseWriter, host string) {
	var buf bytes.Buffer
	if err := s.standalone.ExecuteTemplate(&buf, "host_refused.html", hostRefusedData{Host: host}); err != nil {
		http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusMisdirectedRequest)
	w.Write(buf.Bytes())
}

// redirect answers 303 See Other (POST/redirect/GET) with no-store.
func (s *Server) redirect(w http.ResponseWriter, r *http.Request, to string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// staticFiles are served from static/ with an ETag.
var staticTypes = map[string]string{
	"style.css": "text/css; charset=utf-8",
	"app.js":    "text/javascript; charset=utf-8",
	"icon.svg":  "image/svg+xml",
}

// serveStatic serves /static/{file}.
func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request, _ *reqCtx) {
	name := r.PathValue("file")
	ctype, ok := staticTypes[name]
	var b []byte
	var err error
	if ok {
		b, err = fs.ReadFile(assets, path.Join("static", name))
	}
	if !ok || err != nil {
		// Public like the files: a 404 in every state, never a redirect.
		s.renderError(w, r, s.sessionOf(r), http.StatusNotFound, "There is no file at this address.")
		return
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

// apiMessage is the text of a local API error for a page.
// notMounted reports whether err is bwfd's refusal of a restore target
// that is in a container but not on a mounted folder.
func notMounted(err error) bool {
	var ae *localapi.APIError
	return errors.As(err, &ae) && ae.Code == localapi.CodeNotMounted
}

func apiMessage(err error) (int, string) {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		status := ae.Status
		msg := plainError(ae.Message)
		if status == http.StatusBadRequest {
			// "sources: ..." -> "...": the form already says which field.
			msg = fieldPrefix.ReplaceAllString(msg, "")
			if msg != "" {
				msg = strings.ToUpper(msg[:1]) + msg[1:]
			}
		}
		switch {
		case status == http.StatusNotImplemented:
			return status, msg + " (not available in this version yet)"
		case status < 400 || status > 599:
			status = http.StatusBadGateway
		}
		return status, msg
	}
	var nr *localapi.NotRunningError
	if errors.As(err, &nr) {
		return http.StatusBadGateway, "bwfd did not answer: it is not running"
	}
	return http.StatusBadGateway, "bwfd did not answer: " + err.Error()
}
