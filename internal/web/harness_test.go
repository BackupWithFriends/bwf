package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/web/webtest"
)

// The unit-test harness (contracts §20.15): a fake local API on a unix
// socket, an in-memory AdminStore, a settable clock, cheap KDF
// parameters, and the server on a 127.0.0.1:0 listener driven by the
// webtest browser.

// Hostile strings: every place that shows user or partner text must
// escape them.
const (
	xssName   = `<script>alert("name")</script>`
	xssLabel  = `Photos "quoted" <b>&amp; 'x'</b>`
	xssAlert  = `<img src=x onerror=alert(1)>`
	xssBox    = `Box <i>"evil"</i>`
	xssPath   = `/srv/<svg onload=alert(2)>`
	partnerID = "9f2c4e6a00112233445566778899aabb"
	oldSetID  = "0123456789abcdef0123456789abcdef"
	oldSetID2 = "fedcba9876543210fedcba9876543210"
	setID     = "aa11bb22cc33dd44ee55ff6600778899"
	inviteID  = "0123456789abcdef0123456789abcdef"
	fetchID   = "fedcba9876543210fedcba9876543210"
	jobID     = "fedcba9876543210fedcba9876543210"
	chalID    = "c0ffee00c0ffee00c0ffee00c0ffee00"
	enrolID   = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"
	deviceID  = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	// Secrets the fake hands out; none may appear where it should not.
	secretInvite  = "bwf1-SECRET-INVITE-STRING-0123456789"
	secretWebhook = "https://hooks.example/SECRET-WEBHOOK-TOKEN"
	secretSMTP    = "SECRET-SMTP-PASSWORD"
	testPassword  = "correct horse battery staple"
)

// sheetWordList are the fake sheet's 42 words.
var sheetWordList = func() []string {
	out := make([]string, 42)
	for i := range out {
		out[i] = "secretword" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	return out
}()

var cheapKDF = KDFParams{MemoryKiB: 64, Time: 1, Threads: 1}

// call is one request the fake received.
type call struct {
	Method, Path, Query, Body string
}

// fakeAPI serves the local API from memory.
type fakeAPI struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	// Box state.
	status localapi.Status
	// suggestion is what GET /v1/device/suggestions answers; nil is the 404
	// of an older bwfd (contracts §28.3.3).
	suggestion *localapi.FolderSuggestion
	settings   localapi.Settings
	alerts     localapi.AlertList
	confirmOK  bool
	// errs makes "METHOD /path" answer with an error.
	errs map[string]localapi.ErrorBody
	// errStatus is the HTTP status of those errors (default 400).
	errStatus map[string]int
	// lastSettingsPut is the raw body of the last PUT /v1/settings.
	lastSettingsPut string
	// deleteNow204 makes unpair/delete answer 204 (a never-connected
	// pairing removed at once, contracts §23.2.4).
	deleteNow204 bool
	// restoreState is the state GET /v1/restores/{id} reports.
	restoreState string
	restoreFrom  string // the job's From; empty: "local"
	// lastRestore is the last POST /v1/sets/{ref}/restore body.
	lastRestore localapi.RestoreRequest
	// importResult, when set, is the answer of POST /v1/recovery/import.
	importResult *localapi.RecoveryStatus
	// fetchState is the state GET /v1/fetches/{id} reports.
	fetchState string
	// device is what GET and PUT /v1/devices/{id} answer for its ID.
	device localapi.Device
	// doctor is what GET /v1/doctor answers; nil: a default checklist.
	doctor *localapi.Doctor
	// events is what GET /v1/events answers; nil: one "connected" event.
	events []localapi.Event
	// space is what GET /v1/space answers (contracts §32.3).
	space localapi.Space
	// sizesCounting makes GET /v1/sizes answer "counting" for every path.
	sizesCounting bool
	// firstBackupS is GET /v1/sizes' estimate.
	firstBackupS int64
}

func ptr[T any](v T) *T { return &v }

// newFakeAPI returns a fake with a complete, hostile set of data: a
// configured box (set, confirmed key, one partner) unless empty is true.
func newFakeAPI(t *testing.T, empty bool) *fakeAPI {
	now := time.Now().UTC().Truncate(time.Second)
	f := &fakeAPI{t: t, confirmOK: true, restoreState: "failed", errs: map[string]localapi.ErrorBody{}, errStatus: map[string]int{}}
	f.status = localapi.Status{
		Box: localapi.BoxStatus{DisplayName: xssBox, UDPPort: 41820, Rendezvous: "rv.example", RendezvousSource: "state",
			Software: "bwf/test", DataDir: "/var/lib/bwf"},
		Partners: []localapi.Partner{}, PendingInvites: []localapi.InviteInfo{}, Sets: []localapi.Set{},
		Warnings: []localapi.Warning{},
	}
	f.settings = localapi.Settings{
		DisplayName: ptr(xssBox), Rendezvous: ptr("rv.example"), UDPPort: ptr[uint16](41820),
		ManualEndpoint: ptr(""), ForwarderBind: ptr("127.0.0.1"),
		Alerts: &localapi.AlertSettings{Webhook: "https://hooks.example/…",
			SMTP:              &localapi.SMTPSettings{Host: ptr("smtp.example"), Port: ptr(587), Username: ptr("me"), PasswordSet: true, From: ptr("a@example"), To: ptr("b@example")},
			UnreachableAfterS: ptr[int64](3 * 86400), SnapshotMaxAgeS: ptr[int64](7 * 86400), QuotaPercent: ptr(90)},
		Web: &localapi.WebSettings{Listen: ptr(""), AllowedHosts: &[]string{}},
	}
	f.alerts = localapi.AlertList{Active: []localapi.Alert{}, Destinations: []localapi.AlertDestination{}}
	if empty {
		return f
	}
	ts := now.Add(-2 * time.Hour)
	mirror := localapi.MirrorState{State: localapi.MirrorIdle, LastCompleteAt: ts, NewestSnapshotMirroredAt: ts,
		NewestSnapshotMirrored: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", LastError: xssAlert}
	partner := localapi.Partner{
		ID: partnerID, Name: xssName, DisplayName: xssName, Kind: "pair", Slot: "a",
		VerificationPhrase: "apple banana cherry delta echo foxtrot",
		QuotaOfferedBytes:  500e9, QuotaReceivedBytes: 300e9,
		Forwarder: "127.0.0.1:8431", RepoURL: "rest:http://127.0.0.1:8431/",
		Connection: localapi.Connected, CreatedAt: now.Add(-48 * time.Hour), LastLivenessReplyAt: now,
		PartnerSoftware: "bwf/test <x>", LastError: xssAlert,
		MyData: localapi.DataView{QuotaBytes: 300e9, UsedBytes: 12e9, FetchedAt: now, Repositories: []localapi.RepoStatus{
			{ID: "default", UsedBytes: 1e9, LastSnapshotAt: &ts, Scrub: &localapi.ScrubStatus{LastPassAt: ts, CheckedFiles: 10}},
			{ID: setID, Label: xssLabel, UsedBytes: 11e9, Mirror: &mirror},
			// Two old sets there: one being deleted, one not.
			{ID: oldSetID, UsedBytes: 2e9, Orphan: true, Purge: &localapi.SetPurge{SetID: oldSetID, PartnerID: partnerID, Partner: xssName,
				RequestedAt: ts, State: localapi.PurgeHeld, HeldBytes: 2e9, NextPurgeAt: now.Add(72 * time.Hour), LastError: xssAlert}},
			{ID: oldSetID2, UsedBytes: 1e9, Orphan: true},
		}},
		TheirData: localapi.DataView{QuotaBytes: 500e9, UsedBytes: 40e9, FetchedAt: now, Repositories: []localapi.RepoStatus{
			{ID: "default", UsedBytes: 40e9, Initialized: true, LastSnapshotAt: &ts},
		}},
		Warnings: []localapi.Warning{{Code: "quota_high", Side: "my_data", Repository: "default", Message: xssAlert}},
		Alerts:   []localapi.Alert{{PartnerID: partnerID, Partner: xssName, Condition: "unreachable", Since: ts, Message: xssAlert}},
		// Held both ways: here waiting for approval, there frozen by
		// the friend (so the put back form shows), a pending change.
		Hold: localapi.HoldView{
			Mine:   localapi.HoldSetting{Known: true, Value: localapi.HoldValue{Days: 30}, Pending: &localapi.HoldPending{Value: localapi.HoldValue{Days: 7}, EffectiveAt: ptr(now.Add(30 * 24 * time.Hour))}},
			Theirs: localapi.HoldSetting{Known: true, Value: localapi.HoldValue{UntilApproved: true}},
			Here: localapi.HoldArea{Supported: true, Effective: localapi.HoldValue{UntilApproved: true}, HeldFiles: 12, HeldBytes: 3e6,
				OldestHeldAt: ts, WaitingApproval: true},
			There: localapi.HoldArea{Supported: true, Effective: localapi.HoldValue{Days: 30}, HeldFiles: 4, HeldBytes: 2e9,
				FrozenByStorer: true, FrozenByStorerAt: ts},
			PushError: xssAlert,
			AsOf:      ts,
		},
	}
	set := localapi.Set{
		ID: setID, Label: xssLabel, Sources: []string{xssPath}, Excludes: []string{"*.tmp"},
		AllFriends: true, Destinations: []localapi.SetDestination{{PartnerID: partnerID, Partner: xssName, AddedAt: ts, Mirror: mirror}},
		Schedule:  localapi.SetSchedule{IntervalS: 86400, At: "02:13", JitterS: 600},
		Retention: localapi.SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 12, KeepYearly: 3},
		CreatedAt: ts, LocalRepo: "/var/lib/bwf/sets/" + setID + "/repo",
		Run:      localapi.SetRun{State: localapi.RunIdle, LastSuccessAt: ts, NextRunAt: now.Add(20 * time.Hour), Snapshots: 3, SizeBytes: 5e9, LastError: xssAlert},
		Warnings: []localapi.Warning{{Code: "mirrors_grow", Message: xssAlert}},
	}
	f.status.Partners = []localapi.Partner{partner}
	f.status.Sets = []localapi.Set{set}
	f.status.PendingInvites = []localapi.InviteInfo{{ID: inviteID, Kind: "pair", QuotaBytes: 500e9, ExpiresAt: now.Add(20 * time.Hour), State: "waiting"}}
	f.status.Recovery = localapi.RecoveryStatus{Initialized: true, CreatedAt: ts, Confirmed: true, ConfirmedAt: ts}
	f.status.Restic = localapi.ResticStatus{Available: true, Path: "/usr/bin/restic", Version: "0.18.0"}
	f.status.Warnings = []localapi.Warning{{Code: "restic_unavailable", Message: xssAlert}}
	f.alerts.Active = partner.Alerts
	f.alerts.Destinations = []localapi.AlertDestination{{Kind: "webhook", Target: "https://hooks.example/…", LastError: xssAlert}}
	return f
}

// webCalls are the /v1/web endpoints; no web route may call them.
func isWebAPI(path string) bool { return path == "/v1/web" || strings.HasPrefix(path, "/v1/web/") }

func (f *fakeAPI) record(r *http.Request) string {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: string(b)})
	f.mu.Unlock()
	if isWebAPI(r.URL.Path) {
		f.t.Errorf("a web route called the local API's %s %s (contracts §20.8)", r.Method, r.URL.Path)
	}
	return string(b)
}

// Calls returns and clears the recorded calls.
func (f *fakeAPI) Calls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *fakeAPI) reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (f *fakeAPI) handler() http.Handler {
	mux := http.NewServeMux()
	h := func(pattern string, fn func(w http.ResponseWriter, r *http.Request, body string)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			body := f.record(r)
			key := r.Method + " " + r.URL.Path
			f.mu.Lock()
			eb, isErr := f.errs[key]
			st := f.errStatus[key]
			f.mu.Unlock()
			if isErr {
				if st == 0 {
					st = http.StatusBadRequest
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(st)
				json.NewEncoder(w).Encode(eb)
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			fn(w, r, body)
		})
	}
	// The role choice of a new system install (contracts §35.7).
	h("POST /v1/role", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.status.Role, f.status.RoleChoice = "device", false
		f.reply(w, localapi.RoleResponse{Role: "device", Restarting: true})
	})
	// A device's enrolment (contracts §24.11.3, §28.1.3): the link is
	// f.status.Device.Link; forget and cancel end it.
	h("GET /v1/enrol", func(w http.ResponseWriter, r *http.Request, _ string) {
		if f.status.Device == nil || f.status.Device.Link.State == "" || f.status.Device.Link.State == localapi.LinkNone {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "this client is not connected with a server"})
			return
		}
		f.reply(w, f.status.Device.Link)
	})
	for _, end := range []string{"POST /v1/enrol/cancel", "POST /v1/enrol/forget"} {
		h(end, func(w http.ResponseWriter, r *http.Request, _ string) {
			if f.status.Device != nil {
				f.status.Device.Link = localapi.DeviceEnrolment{State: localapi.LinkNone}
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	// The folder picker, sizes, presets and space (contracts §32): a tree
	// with /srv holding photos, a hostile name and a link.
	h("GET /v1/browse", func(w http.ResponseWriter, r *http.Request, _ string) {
		l := localapi.BrowseListing{Entries: []localapi.BrowseEntry{},
			Places: []localapi.BrowsePlace{{Path: "/srv", Label: "Server data (/srv)"}, {Path: xssPath, Label: xssLabel}}}
		switch p := r.URL.Query().Get("path"); p {
		case "":
		case "/srv":
			l.Path, l.Parent, l.Files = "/srv", "/", 2
			l.Entries = []localapi.BrowseEntry{
				{Name: "photos", Path: "/srv/photos", Selectable: true},
				{Name: xssName, Path: "/srv/" + xssName, Selectable: true},
				{Name: "music", Path: "/srv/music", Link: "/mnt/music"},
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "path: no such folder"})
			return
		}
		f.reply(w, l)
	})
	h("GET /v1/sizes", func(w http.ResponseWriter, r *http.Request, _ string) {
		rep := localapi.SizeReport{Sizes: []localapi.FolderSize{}, FirstBackupS: f.firstBackupS}
		for _, p := range r.URL.Query()["path"] {
			sz := localapi.FolderSize{Path: p, State: localapi.SizeDone, Bytes: 84e9, Files: 31000}
			if f.sizesCounting {
				sz = localapi.FolderSize{Path: p, State: localapi.SizeCounting}
			}
			rep.Sizes = append(rep.Sizes, sz)
			rep.Total.Bytes += sz.Bytes
			rep.Total.Files += sz.Files
		}
		rep.Total.State = localapi.SizeDone
		if f.sizesCounting {
			rep.Total.State, rep.FirstBackupS = localapi.SizeCounting, 0
		}
		f.reply(w, rep)
	})
	h("GET /v1/presets", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.PresetList{Keep: localapi.KeepPresets, What: []localapi.FolderPreset{
			{ID: "photos", Name: "Photos", Sources: []string{"/srv/photos"}, Excludes: []string{"@eaDir"}},
			{ID: "documents", Name: "Documents", Sources: []string{}, Excludes: []string{"~$*"}},
			{ID: "home", Name: "Home folder", Sources: []string{"/home"}, Excludes: []string{".cache", "node_modules"}},
			{ID: "docker", Name: "Docker volumes", Sources: []string{}, Excludes: []string{}, Note: "Stop databases."},
		}})
	})
	h("GET /v1/space", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, f.space) })
	// A client's own settings (the folder pages, contracts §32).
	h("GET /v1/device", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, *f.status.Device) })
	h("PUT /v1/device", func(w http.ResponseWriter, r *http.Request, body string) {
		var req localapi.DeviceSettingsRequest
		json.Unmarshal([]byte(body), &req)
		if req.Sources != nil {
			f.status.Device.Sources = *req.Sources
		}
		if req.Excludes != nil {
			f.status.Device.Excludes = *req.Excludes
		}
		f.reply(w, *f.status.Device)
	})
	h("POST /v1/device/run", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.DeviceRun{})
	})
	h("GET /v1/device/suggestions", func(w http.ResponseWriter, r *http.Request, _ string) {
		if f.suggestion == nil {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "no such route"})
			return
		}
		f.reply(w, *f.suggestion)
	})
	h("GET /v1/status", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, f.status) })
	h("GET /v1/settings", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, f.settings) })
	h("PUT /v1/settings", func(w http.ResponseWriter, r *http.Request, body string) {
		f.lastSettingsPut = body
		var s localapi.Settings
		json.Unmarshal([]byte(body), &s)
		if s.DisplayName != nil {
			f.settings.DisplayName = s.DisplayName
			f.status.Box.DisplayName = *s.DisplayName
		}
		f.reply(w, f.settings)
	})
	h("GET /v1/alerts", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, f.alerts) })
	h("POST /v1/alerts/test", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.AlertTestResult{Results: []localapi.AlertTestDelivery{{Kind: "webhook", Target: "https://hooks.example/…", OK: false, Error: xssAlert}}})
	})
	h("GET /v1/partners/{ref}", func(w http.ResponseWriter, r *http.Request, _ string) {
		for _, p := range f.status.Partners {
			if p.ID == r.PathValue("ref") {
				f.reply(w, p)
				return
			}
		}
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "no friend matches"})
	})
	h("POST /v1/invites", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.InviteInfo{ID: inviteID, Invite: secretInvite, Kind: "pair", QuotaBytes: 500e9, ExpiresAt: time.Now().Add(24 * time.Hour), State: "waiting"})
	})
	h("GET /v1/invites/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.InviteInfo{ID: r.PathValue("id"), Kind: "pair", QuotaBytes: 500e9, ExpiresAt: time.Now().Add(24 * time.Hour), State: "waiting"})
	})
	h("DELETE /v1/invites/{id}", func(w http.ResponseWriter, r *http.Request, _ string) { w.WriteHeader(204) })
	h("POST /v1/accept", func(w http.ResponseWriter, r *http.Request, _ string) {
		p := f.status.Partners
		if len(p) == 0 {
			f.reply(w, localapi.Partner{ID: partnerID, Name: "new friend", Connection: localapi.Connecting})
			return
		}
		f.reply(w, p[0])
	})
	h("GET /v1/sets", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.SetList{Sets: f.status.Sets, Recovery: f.status.Recovery})
	})
	h("POST /v1/sets", func(w http.ResponseWriter, r *http.Request, _ string) {
		s := localapi.Set{ID: setID, Label: "Home", Sources: []string{}, Excludes: []string{}, Destinations: []localapi.SetDestination{}, Warnings: []localapi.Warning{}}
		f.status.Sets = append(f.status.Sets, s)
		f.status.Recovery.Initialized = true
		f.reply(w, s)
	})
	setOf := func(w http.ResponseWriter, id string) (localapi.Set, bool) {
		for _, s := range f.status.Sets {
			if s.ID == id {
				return s, true
			}
		}
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "no set matches"})
		return localapi.Set{}, false
	}
	h("GET /v1/sets/{ref}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s, ok := setOf(w, r.PathValue("ref")); ok {
			f.reply(w, s)
		}
	})
	h("PUT /v1/sets/{ref}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s, ok := setOf(w, r.PathValue("ref")); ok {
			f.reply(w, s)
		}
	})
	h("DELETE /v1/sets/{ref}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s, ok := setOf(w, r.PathValue("ref")); ok {
			if r.URL.Query().Get("purge_friends") == "true" {
				f.reply(w, localapi.SetDeleteResult{Set: s, Purges: []localapi.SetPurge{{SetID: s.ID, PartnerID: partnerID, Partner: xssName, State: localapi.PurgeDeleting}}})
				return
			}
			f.reply(w, s)
		}
	})
	// The delete hold (contracts §21.10).
	holdOf := func() localapi.HoldView {
		if len(f.status.Partners) == 0 {
			return localapi.HoldView{}
		}
		return f.status.Partners[0].Hold
	}
	h("GET /v1/hold", func(w http.ResponseWriter, r *http.Request, _ string) {
		l := localapi.HoldList{Partners: []localapi.HoldPartner{}}
		for _, p := range f.status.Partners {
			l.Partners = append(l.Partners, localapi.HoldPartner{PartnerID: p.ID, Partner: p.Name, Hold: p.Hold})
		}
		f.reply(w, l)
	})
	h("PUT /v1/partners/{ref}/name", func(w http.ResponseWriter, r *http.Request, body string) {
		var req localapi.RenameRequest
		_ = json.Unmarshal([]byte(body), &req)
		for i, p := range f.status.Partners {
			if p.ID == r.PathValue("ref") {
				f.status.Partners[i].Name = req.Name
				f.reply(w, f.status.Partners[i])
				return
			}
		}
		w.WriteHeader(404)
	})
	h("PUT /v1/partners/{ref}/hold", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, holdOf()) })
	for _, a := range []string{"freeze", "unfreeze"} {
		h("POST /v1/partners/{ref}/hold/"+a, func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, holdOf()) })
	}
	h("POST /v1/partners/{ref}/hold/approve", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.HoldActionResult{Released: 12, Message: "Deleted 12 held files " + xssAlert, Hold: holdOf()})
	})
	h("POST /v1/partners/{ref}/hold/put-back", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.PutBackResult{PutBack: 4, Message: "Put back 4 files " + xssAlert, Hold: holdOf()})
	})
	h("POST /v1/set-purges", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.SetPurgeList{Purges: []localapi.SetPurge{}})
	})
	h("DELETE /v1/set-purges/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.SetPurgeList{Purges: []localapi.SetPurge{}})
	})
	h("POST /v1/sets/{ref}/run", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s, ok := setOf(w, r.PathValue("ref")); ok {
			f.reply(w, s)
		}
	})
	h("GET /v1/sets/{ref}/snapshots", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.SnapshotList{From: "local", Warnings: []string{xssAlert}, Snapshots: []localapi.SnapshotInfo{
			{ID: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", Time: time.Now().Add(-time.Hour), Paths: []string{xssPath}, TagsLabel: xssLabel},
		}})
	})
	h("POST /v1/sets/{ref}/restore", func(w http.ResponseWriter, r *http.Request, body string) {
		var req localapi.RestoreRequest
		json.Unmarshal([]byte(body), &req)
		f.lastRestore = req
		if req.Plan {
			// Two folders: one follows the target, the other may have a
			// destination of its own.
			def := req.Target + "/" + "photos"
			other, ok := req.Destinations["/srv/music"]
			if !ok {
				other = req.Target + "/music"
			}
			f.reply(w, localapi.RestoreJob{SetID: setID, State: localapi.RestorePlanned, Target: req.Target, Folders: []localapi.RestoreFolder{
				{From: xssPath, To: def, Default: def}, {From: "/srv/music", To: other, Default: req.Target + "/music"}}})
			return
		}
		f.reply(w, localapi.RestoreJob{ID: jobID, SetID: setID, State: "running"})
	})
	h("GET /v1/restores/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		from := cmp.Or(f.restoreFrom, "local")
		job := localapi.RestoreJob{ID: r.PathValue("id"), SetID: setID, From: from, Snapshot: "latest", Target: xssPath,
			Folders: []localapi.RestoreFolder{{From: xssPath, To: "/restore/here/" + xssName}},
			State:   f.restoreState, StartedAt: time.Now(), Warnings: []string{xssAlert}}
		if job.State != "running" {
			job.EndedAt = time.Now()
		}
		if job.State == "failed" {
			job.Error = xssAlert
		}
		f.reply(w, job)
	})
	h("POST /v1/restores/{id}/cancel", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.RestoreJob{ID: r.PathValue("id"), State: "failed"})
	})
	h("GET /v1/recovery", func(w http.ResponseWriter, r *http.Request, _ string) { f.reply(w, f.status.Recovery) })
	h("POST /v1/recovery/init", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.status.Recovery.Initialized = true
		f.reply(w, f.status.Recovery)
	})
	h("POST /v1/recovery/sheet", func(w http.ResponseWriter, r *http.Request, _ string) {
		sh := localapi.RecoverySheet{Format: 1, Box: xssBox, Rendezvous: "rv.example", Partners: []string{xssName}, CreatedAt: time.Now()}
		for i := 0; i < 8; i++ {
			sh.Rows = append(sh.Rows, sheetWordList[i*5:i*5+5])
		}
		sh.Final = sheetWordList[40:42]
		sh.Text = strings.Join(sheetWordList, " ")
		f.reply(w, sh)
	})
	h("POST /v1/recovery/challenge", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.RecoveryChallenge{ID: chalID, Positions: []int{3, 7, 19, 30}, ExpiresAt: time.Now().Add(30 * time.Minute)})
	})
	h("POST /v1/recovery/confirm", func(w http.ResponseWriter, r *http.Request, _ string) {
		if !f.confirmOK {
			f.reply(w, localapi.RecoveryConfirmResult{Confirmed: false, Wrong: []int{7}})
			return
		}
		f.status.Recovery.Confirmed = true
		f.reply(w, localapi.RecoveryConfirmResult{Confirmed: true, Wrong: []int{}, Recovery: f.status.Recovery})
	})
	h("POST /v1/recovery/import", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.status.Recovery.Initialized = true
		if f.importResult != nil {
			f.reply(w, *f.importResult)
			return
		}
		f.reply(w, localapi.RecoveryStatus{Initialized: true, Miscopied: []int{5}, Notice: "check word 5 was copied wrong"})
	})
	h("GET /v1/recovery/remote-sets", func(w http.ResponseWriter, r *http.Request, _ string) {
		if len(f.status.Partners) == 0 {
			f.reply(w, localapi.RemoteSets{Partners: []localapi.RemotePartnerSets{}})
			return
		}
		f.reply(w, localapi.RemoteSets{Partners: []localapi.RemotePartnerSets{{PartnerID: partnerID, Partner: xssName,
			Sets: []localapi.RemoteSet{{ID: setID, Label: xssLabel, Snapshots: 2, NewestSnapshotAt: time.Now()}}}}})
	})
	h("POST /v1/recovery/adopt", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.Set{ID: setID})
	})
	h("GET /v1/diagnose", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.Diagnosis{Summary: xssAlert, Network: "open", Rendezvous: localapi.RendezvousDiagnosis{Address: "rv.example", Reachable: true},
			IPv4:     localapi.FamilyDiagnosis{Available: true, Observed: []string{"203.0.113.7:41820"}, Mapping: "stable"},
			IPv6:     localapi.FamilyDiagnosis{Mapping: "unknown"},
			Partners: []localapi.PartnerDiagnosis{{ID: partnerID, Name: xssName, Connection: "disconnected", Message: xssAlert}}})
	})
	h("GET /v1/doctor", func(w http.ResponseWriter, r *http.Request, _ string) {
		if f.doctor != nil {
			f.reply(w, *f.doctor)
			return
		}
		f.reply(w, localapi.Doctor{Role: "box", DataDir: "/var/lib/bwf", Checks: []localapi.DoctorCheck{
			{ID: "restic", Status: "ok", Message: "restic 0.18.1 (bundled) at /usr/libexec/bwf/restic"},
			{ID: "friends", Status: "warn", Message: xssAlert, Fix: xssName, At: time.Now().Add(-time.Hour)},
			{ID: "web", Status: "ok", Message: "bwf's pages are served at https://127.0.0.1:8420/"},
			{ID: "disk", Status: "fail", Message: "Only 800 MB free on the disk of /var/lib/bwf", Fix: "Free some space"},
		}})
	})
	h("GET /v1/events", func(w http.ResponseWriter, r *http.Request, _ string) {
		if f.events != nil {
			f.reply(w, localapi.EventList{Events: f.events})
			return
		}
		f.reply(w, localapi.EventList{Events: []localapi.Event{{At: time.Now(), Kind: "connected", Partner: xssName, Message: xssAlert}}})
	})
	// The lifecycle (contracts §22.11): each answers the partner, changed
	// as the daemon would, enough for the pages.
	partnerOf := func(id string) *localapi.Partner {
		for i := range f.status.Partners {
			if f.status.Partners[i].ID == id {
				return &f.status.Partners[i]
			}
		}
		return nil
	}
	lc := func(pattern string, change func(p *localapi.Partner, body string) any) {
		h(pattern, func(w http.ResponseWriter, r *http.Request, body string) {
			p := partnerOf(r.PathValue("ref"))
			if p == nil {
				w.WriteHeader(404)
				json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "no friend matches"})
				return
			}
			f.reply(w, change(p, body))
		})
	}
	lc("POST /v1/partners/{ref}/unpair", func(p *localapi.Partner, _ string) any {
		p.Status = localapi.StatusUnpaired
		p.Unpair = &localapi.UnpairView{At: time.Now(), By: "me", Reason: "unpaired", GraceDays: 30, CanUndo: true, CanDeleteNow: true}
		return *p
	})
	lc("POST /v1/partners/{ref}/unpair/cancel", func(p *localapi.Partner, _ string) any { return *p })
	h("POST /v1/partners/{ref}/unpair/delete", func(w http.ResponseWriter, r *http.Request, _ string) {
		p := partnerOf(r.PathValue("ref"))
		switch {
		case p == nil:
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "no friend matches"})
		case f.deleteNow204:
			w.WriteHeader(http.StatusNoContent)
		default:
			f.reply(w, localapi.DeleteNowResult{DeletedBytes: 1000, Partner: *p})
		}
	})
	lc("POST /v1/partners/{ref}/replace", func(p *localapi.Partner, _ string) any {
		return localapi.InviteInfo{ID: inviteID, Invite: secretInvite, Kind: "replace", ExpiresAt: time.Now().Add(24 * time.Hour), State: "waiting", Replaces: p.ID}
	})
	lc("POST /v1/partners/{ref}/replace/confirm", func(p *localapi.Partner, _ string) any { p.Replace = nil; return *p })
	lc("POST /v1/partners/{ref}/replace/decline", func(p *localapi.Partner, _ string) any { p.Replace = nil; return *p })
	h("POST /v1/partners/{ref}/forget", func(w http.ResponseWriter, r *http.Request, _ string) { w.WriteHeader(204) })
	lc("POST /v1/partners/{ref}/removal/dismiss", func(p *localapi.Partner, _ string) any {
		if p.RemovedByPartner != nil {
			p.RemovedByPartner.DismissedAt = time.Now()
		}
		return *p
	})
	lc("POST /v1/partners/{ref}/block", func(p *localapi.Partner, _ string) any { p.BlockedAt = time.Now(); return *p })
	lc("POST /v1/partners/{ref}/unblock", func(p *localapi.Partner, _ string) any { p.BlockedAt = time.Time{}; return *p })
	h("POST /v1/sets/{ref}/fetch", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.FetchJob{ID: fetchID, SetID: r.PathValue("ref"), From: partnerID, Kind: "fetch", State: localapi.FetchRunning})
	})
	h("GET /v1/fetches/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.FetchJob{ID: r.PathValue("id"), SetID: setID, From: partnerID, Kind: "fetch", State: f.fetchState,
			Files: 12, Bytes: 3 << 20, Damaged: 1, Error: xssAlert})
	})
	h("POST /v1/fetches/{id}/cancel", func(w http.ResponseWriter, r *http.Request, _ string) {
		f.reply(w, localapi.FetchJob{ID: r.PathValue("id"), SetID: setID, State: localapi.FetchRunning})
	})
	// Devices (contracts §24.13.3, §25.2, §25.3): the add form's request
	// is in Calls; the code is not a secret here.
	h("POST /v1/devices", func(w http.ResponseWriter, r *http.Request, body string) {
		var req localapi.DeviceAddRequest
		json.Unmarshal([]byte(body), &req)
		f.reply(w, localapi.Enrolment{ID: enrolID, Name: req.Name, State: localapi.EnrolWaiting, SetID: req.Set,
			Code: "bwfdev1:abcdefghjkabcdefghjkabcdefghjkabcdefghjkabcdefghjkab@127.0.0.1:41820", ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now()})
	})
	deviceOf := func(w http.ResponseWriter, id string) bool {
		if f.device.ID == "" || id != f.device.ID {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "not_found", Message: "no client matches"})
			return false
		}
		return true
	}
	h("GET /v1/devices", func(w http.ResponseWriter, r *http.Request, _ string) {
		l := localapi.DeviceList{Devices: []localapi.Device{}, PendingEnrolments: []localapi.Enrolment{}}
		if f.device.ID != "" {
			l.Devices = append(l.Devices, f.device)
		}
		f.reply(w, l)
	})
	h("GET /v1/devices/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if deviceOf(w, r.PathValue("id")) {
			f.reply(w, f.device)
		}
	})
	h("POST /v1/devices/{id}/confirm", func(w http.ResponseWriter, r *http.Request, _ string) {
		if deviceOf(w, r.PathValue("id")) {
			f.device.ConfirmNeeded = false
			f.reply(w, f.device)
		}
	})
	h("PUT /v1/devices/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if deviceOf(w, r.PathValue("id")) {
			f.reply(w, f.device)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		f.t.Errorf("unexpected local API call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
	})
	return mux
}

// memAdmin is an in-memory AdminStore that counts updates.
type memAdmin struct {
	mu      sync.Mutex
	rec     AdminRecord
	updates int
}

func (m *memAdmin) Admin() AdminRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rec
}

func (m *memAdmin) UpdateAdmin(fn func(*AdminRecord) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.rec
	if err := fn(&next); err != nil {
		return err
	}
	m.rec = next
	m.updates++
	return nil
}

func (m *memAdmin) Updates() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updates
}

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// syncBuffer is a log sink safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// env is one test server with its fakes.
type env struct {
	t       *testing.T
	api     *fakeAPI
	admin   *memAdmin
	clock   *fakeClock
	logs    *syncBuffer
	srv     *Server
	base    string
	certDir string
	hosts   []string
	hostsMu sync.Mutex
	// stop ends Run and waits for it (also done at cleanup).
	stop func()
}

type envOpts struct {
	empty    bool        // a box with nothing configured
	admin    AdminRecord // the stored record (default: a password and a finished wizard)
	noAdmin  bool        // first run: no password
	certDir  string
	kdf      *KDFParams
	clockAt  time.Time
	fakeData *fakeAPI
	// configure, if set, changes the Config before New (ACME test hooks).
	configure func(*Config)
}

// shortDir makes a short temporary directory (unix socket paths are
// limited to about 100 bytes).
func shortDir(t *testing.T) string {
	d, err := os.MkdirTemp("", "bwfweb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// newEnv starts a fake local API and a web server.
func newEnv(t *testing.T, o envOpts) *env {
	t.Helper()
	e := &env{t: t, admin: &memAdmin{}, logs: &syncBuffer{}}
	e.api = o.fakeData
	if e.api == nil {
		e.api = newFakeAPI(t, o.empty)
	}
	start := o.clockAt
	if start.IsZero() {
		start = time.Now()
	}
	e.clock = &fakeClock{now: start}
	if !o.noAdmin {
		if o.admin.PasswordHash == "" {
			h, err := hashWith(testPassword, cheapKDF)
			if err != nil {
				t.Fatal(err)
			}
			o.admin.PasswordHash = h
			o.admin.PasswordSetAt = start
			if o.admin.WizardDoneAt.IsZero() && !o.empty {
				o.admin.WizardNamedAt, o.admin.WizardDoneAt = start, start
			}
		}
		e.admin.rec = o.admin
	}
	dir := shortDir(t)
	sock := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	apiSrv := &http.Server{Handler: e.api.handler()}
	go apiSrv.Serve(ln)
	t.Cleanup(func() { apiSrv.Close() })

	e.certDir = o.certDir
	if e.certDir == "" {
		e.certDir = filepath.Join(dir, "web")
	}
	kdf := o.kdf
	if kdf == nil {
		kdf = &cheapKDF
	}
	cfg := Config{
		Listen:       "127.0.0.1:0",
		ListenSource: "default",
		CertDir:      e.certDir,
		API:          localapi.NewClient(sock),
		Admin:        e.admin,
		AllowedHosts: e.allowedHosts,
		Logger:       slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Software:     "bwf/test",
		Now:          e.clock.Now,
		Hostname:     "testbox",
		KDF:          kdf,
	}
	if o.configure != nil {
		o.configure(&cfg)
	}
	e.srv, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.srv.cfg.Listener = wl
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.srv.Run(ctx)
	}()
	e.stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(e.stop)
	e.base = e.srv.scheme() + "://" + wl.Addr().String()
	return e
}

func (e *env) allowedHosts() []string {
	e.hostsMu.Lock()
	defer e.hostsMu.Unlock()
	return append([]string(nil), e.hosts...)
}

func (e *env) setHosts(h ...string) {
	e.hostsMu.Lock()
	defer e.hostsMu.Unlock()
	e.hosts = h
}

// browser returns a new browser (no cookies) for the server.
func (e *env) browser() *webtest.Browser {
	if e.srv.PlainHTTP() {
		return webtest.NewBrowser(e.t, e.base, "")
	}
	return webtest.NewBrowser(e.t, e.base, Fingerprint(e.srv.Certificate().Raw))
}

// login signs a browser in.
func (e *env) login(b *webtest.Browser) *webtest.Page {
	e.t.Helper()
	p := b.Get("/login")
	p = b.Submit(p, "login-form", url.Values{"password": {testPassword}})
	if p.Status != 200 {
		e.t.Fatalf("login: status %d at %s", p.Status, p.URL)
	}
	return p
}

// raw sends a request with the browser's cookies and no redirect
// following.
func (e *env) raw(b *webtest.Browser, method, path string, form url.Values, hdr map[string]string) *http.Response {
	e.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, e.base+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	// HTTP/1.1, so that any Host can be sent; the browser's cookies.
	hc := &http.Client{
		Jar:           b.HTTPClient().Jar,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	b2, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b2))
	// Every answer of every class carries the security headers.
	checkHeaders(e.t, method+" "+path, resp.Header)
	return resp
}

func bodyOf(resp *http.Response) string {
	b, _ := io.ReadAll(resp.Body)
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return string(b)
}

// csrfOf returns the csrf field of a form on a page.
func csrfOf(t *testing.T, p *webtest.Page, form string) string {
	t.Helper()
	f, ok := p.Forms()[form]
	if !ok {
		t.Fatalf("no form %s on %s", form, p.URL)
	}
	return f.Fields.Get("csrf")
}
