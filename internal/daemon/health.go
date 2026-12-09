package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// Health status (plan §10, contracts §18.3, §18.4, §19.7): both
// directions of every pairing's storage, as lists of repositories: the
// "default" repository at the forwarder's root and the backup sets.

// defaultRepo is the id of a pairing's repository at the forwarder's root
// (contracts §18).
const defaultRepo = storage.DefaultRepoID

// statusFetchTimeout bounds one GET /v1/status to the partner.
const statusFetchTimeout = 10 * time.Second

// statusRetry is the wait after a failed status fetch (at most StatusPoll).
const statusRetry = 30 * time.Second

// lastSeenPersist: while connected, health.last_seen_at is written at most
// this often (it is also written when the tunnel goes down). The
// "unreachable" alert counts in days, so an hour is precise enough, and
// state.json is not rewritten for every ping.
const lastSeenPersist = time.Hour

// ---- The control API's GET /v1/status (served to partners)

// controlStatus answers a partner's GET /v1/status: every repository it
// has on this box, default first, then its sets, by id only (the storing
// box never knows a label), with the pairing's totals
// (control.ServerConfig.Status, contracts §19.6). maxRepositories is the
// request's max_repositories (0 when absent): the caller's callerMax is
// recorded first, so that L and the area's policy follow it before the
// answer (contracts §23.5.2); the listing has at most callerMax entries.
func (d *Daemon) controlStatus(pairingID string, maxRepositories int) (control.StatusResponse, error) {
	if d.storage == nil {
		return control.StatusResponse{}, errors.New("storage is not running")
	}
	d.noteStatusRequest(pairingID, maxRepositories)
	now := d.now()
	st := d.store.Get()
	p, ok := st.Pairing(pairingID)
	if !ok {
		return control.StatusResponse{}, errors.New("no such pairing")
	}
	limit, _ := d.setLimit(st, pairingID)
	if p.Unpair != nil && !p.Unpair.DeletedAt.IsZero() {
		// After the deletion: nothing stored, and the report says so
		// (contracts §22.3.5).
		resp := control.StatusResponse{
			Total: &control.StatusTotal{QuotaBytes: p.QuotaOfferedBytes}, MaxSets: limit,
			Repositories: []control.RepoStatus{},
		}
		d.lifecycleStatus(*p, now, &resp)
		resp.Removals = d.removalNotices(*p)
		return resp, nil
	}
	r := d.storage.Repo(pairingID)
	if r == nil {
		return control.StatusResponse{}, errors.New("the repository is not being served yet")
	}
	as := r.Status()
	resp := control.StatusResponse{
		Total: &control.StatusTotal{
			UsedBytes: as.UsedBytes, QuotaBytes: as.QuotaBytes, Files: as.Files, MaxFiles: as.MaxFiles,
		},
		MaxSets:      limit,
		Repositories: make([]control.RepoStatus, 0, len(as.Repositories)),
	}
	callerMax, _ := d.callerMax(pairingID)
	for i, rs := range as.Repositories {
		if i == callerMax {
			// Only after a rollback or a partner downgrade (§23.5.2).
			d.warnCut(*p, len(as.Repositories), callerMax)
			break
		}
		cr := controlRepo(rs)
		cr.Scrub = d.scrubStatus(pairingID, rs.ID)
		if d.cfg.M7Wire {
			cr.WeekMovedBytes = 0
		}
		resp.Repositories = append(resp.Repositories, cr)
	}
	// The hold object is the capability (contracts §21.3.1); a box playing
	// an older version (Config.HoldUnsupported) has none.
	if !d.cfg.HoldUnsupported {
		resp.Hold = d.holdReport(*p)
	}
	d.lifecycleStatus(*p, now, &resp)
	resp.Removals = d.removalNotices(*p)
	return resp, nil
}

// controlRepo converts the storage status of one repository.
func controlRepo(st storage.Status) control.RepoStatus {
	cr := control.RepoStatus{
		ID:          st.ID,
		UsedBytes:   st.UsedBytes,
		QuotaBytes:  st.QuotaBytes,
		Files:       st.Files,
		MaxFiles:    st.MaxFiles,
		Initialized: st.Initialized,
		AppendOnly:  st.AppendOnly,

		HeldBytes:      st.HeldBytes,
		HeldFiles:      st.HeldFiles,
		MovedBytes:     st.MovedBytes,
		MovedSnapshots: st.MovedSnapshots,
		MovedKeys:      st.MovedKeys,
		SnapshotFiles:  st.SnapshotFiles,
		WeekMovedBytes: st.WeekMovedBytes,
	}
	if !st.LastSnapshotAt.IsZero() {
		t := st.LastSnapshotAt.UTC()
		cr.LastSnapshotAt = &t
	}
	return cr
}

// ---- Polling the partner's status

// statusLoop fetches the partner's GET /v1/status right after each
// connection and then every Timing.StatusPoll (with jitter) while
// connected, and caches the last good report (contracts §18.3).
func (m *manager) statusLoop(ctx context.Context) {
	t := m.d.timing
	wasConnected := false
	var next time.Time
	for {
		connected := m.connected()
		if connected && !wasConnected {
			m.mu.Lock()
			m.holdForce = true // the first report after connecting: push (§21.3.4)
			m.identityForce = true
			m.mu.Unlock()
			m.kickLifecycle()
			m.kickRemoval()
		}
		if connected && (!wasConnected || !time.Now().Before(next)) {
			if m.fetchStatus(ctx) {
				m.afterReport()         // lifecycle_manager.go
				m.afterReportRemovals() // removal.go
				m.kickHoldPush()
				next = time.Now().Add(jitter(t.StatusPoll))
			} else {
				// Right after connecting the partner may not serve our
				// repository yet (503): try again soon.
				next = time.Now().Add(jitter(min(t.StatusPoll, statusRetry)))
			}
		}
		wasConnected = connected
		if !sleep(ctx, min(t.UpPoll, t.StatusPoll)) {
			return
		}
	}
}

// fetchStatus makes one GET /v1/status to the partner and records the
// result. A failure keeps the previous report. It reports whether the
// next fetch can wait a full StatusPoll (false: retry sooner).
func (m *manager) fetchStatus(ctx context.Context) bool {
	m.mu.Lock()
	version, gen := m.controlVersion, m.reportGen.Load()
	m.mu.Unlock()
	fctx, cancel := context.WithTimeout(ctx, statusFetchTimeout)
	defer cancel()
	asked := m.d.now()
	sr, err := m.d.control.Status(fctx, m.addr, version)
	if ctx.Err() != nil {
		return false
	}
	now := m.d.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		var re *control.ResponseError
		switch {
		case errors.As(err, &re) && (re.Status == http.StatusNotImplemented || re.Code == "unknown_api"):
			m.reportErr = "the friend's bwf does not report storage status yet (it runs an older version)"
			return true // asking again soon would not help
		case errors.As(err, &re) && re.Status == http.StatusServiceUnavailable:
			m.reportErr = "the friend's server is not serving our repository yet (it may be starting up)"
		default:
			m.reportErr = err.Error()
		}
		return false
	}
	return m.storeReportLocked(&sr, gen, asked, now)
}

// storeReportLocked stores a status answer asked for at asked, when the
// report generation was gen; m.mu is held. A report dropped while the
// request was out (a resume, dropReport) makes the answer stale: it may
// be from before, so it is not stored, and false asks again soon.
func (m *manager) storeReportLocked(sr *control.StatusResponse, gen uint64, asked, now time.Time) bool {
	if m.reportGen.Load() != gen {
		return false
	}
	m.report, m.reportAt, m.reportAskedAt, m.reportErr = sr, now, asked, ""
	return true
}

// reportSnapshot returns the cached partner report (nil if none yet), its
// fetch time and the last fetch error.
func (m *manager) reportSnapshot() (*control.StatusResponse, time.Time, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.report, m.reportAt, m.reportErr
}

// reportAsked returns the cached partner report (nil if none yet) and when
// the request that brought it was sent.
func (m *manager) reportAsked() (*control.StatusResponse, time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.report, m.reportAskedAt
}

// healthSnapshot returns the manager's in-memory health state.
func (m *manager) healthSnapshot() (lastReply time.Time, controlVersion int, versionErr string, firstCheckDone bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastReply, m.controlVersion, m.versionErr, m.firstCheckDone
}

// persistLastSeen writes the last answered control call to the pairing's
// health.last_seen_at, if it is newer than the stored value.
func (m *manager) persistLastSeen() {
	m.mu.Lock()
	seen := m.lastReply
	m.mu.Unlock()
	if seen.IsZero() {
		return
	}
	err := m.d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(m.id)
		if !ok || !seen.After(p.Health.LastSeenAt) {
			return errNoChange
		}
		p.Health.LastSeenAt = seen.UTC()
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) && !errors.Is(err, errPairingGone) {
		m.d.log.Warn("could not record when the friend was last seen", "partner", m.partnerName(), "err", err)
	}
}

// ---- Building the local API view

// healthInfo fills the health fields of a partner's local API view: the
// last reply, both directions of storage, warnings and active alerts
// (contracts §18.4, §19.7).
//
// my_data lists what the partner reports, with this box's knowledge
// added: the label of each of my sets (local only), a "missing" entry for
// each set this box sends there that the report does not list yet, and
// "orphan" on a reported set that is no longer sent there. The totals are
// the pairing's: never the sum of the entries' quotas.
func (d *Daemon) healthInfo(st *state.State, p state.Pairing, info *localapi.Partner) {
	now := d.now()
	info.Warnings = []localapi.Warning{}
	info.Alerts = alertsOf(p)
	info.MyData = localapi.DataView{QuotaBytes: p.QuotaReceivedBytes, Repositories: []localapi.RepoStatus{}}
	info.TheirData = localapi.DataView{QuotaBytes: p.QuotaOfferedBytes, Repositories: []localapi.RepoStatus{}, FetchedAt: now.UTC()}
	mine := st.SetsFor(p.ID)
	theirSets := false

	m := d.managerFor(p.ID)
	if m != nil {
		lastReply, version, versionErr, _ := m.healthSnapshot()
		// After a restart with the partner away there is no reply in
		// memory yet: fall back to the persisted last_seen_at (written
		// hourly and when the tunnel goes down), so "last seen" is not
		// shown as "never".
		info.LastLivenessReplyAt = latest(lastReply, p.Health.LastSeenAt)
		info.ControlVersion = version
		if versionErr != "" && info.LastError == "" {
			info.LastError = versionErr
		}
		report, at, rerr := m.reportSnapshot()
		info.MyData.Error = rerr
		// A partner whose box stores backup sets runs a bwf that backs up
		// with sets; its "default" repository here stays uninitialised
		// unless it also runs restic by hand, which is no cause for a
		// warning (M6 review).
		theirSets = report != nil && report.MaxSets > 0
		if report != nil {
			info.MyData.FetchedAt = at.UTC()
			info.MyData.Stale = now.Sub(at) > d.timing.StatusStale
			d.myDataView(st, p, report, mine, info)
		}
		info.TheirData.Error = m.storageError()
	}
	if d.storage != nil {
		if r := d.storage.Repo(p.ID); r != nil {
			as := r.Status()
			for _, rs := range as.Repositories {
				cr := controlRepo(rs)
				cr.Scrub = d.scrubStatus(p.ID, rs.ID)
				info.TheirData.Repositories = append(info.TheirData.Repositories, localRepo(cr))
				theirSets = theirSets || rs.ID != defaultRepo
			}
			info.TheirData.UsedBytes, info.TheirData.Files, info.TheirData.MaxFiles = as.UsedBytes, as.Files, as.MaxFiles
		}
	}
	percent := d.alertSettings(st).QuotaPercent
	if percent <= 0 {
		percent = state.DefaultQuotaPercent
	}
	info.Warnings = append(info.Warnings, warningsFor(localapi.SideMyData, p.PartnerDisplayName, info.MyData, len(mine) > 0, percent, now)...)
	info.Warnings = append(info.Warnings, warningsFor(localapi.SideTheirData, p.PartnerDisplayName, info.TheirData, theirSets, percent, now)...)

	// The delete hold (contracts §21.7, §21.10.1).
	var report *control.StatusResponse
	pushErr := ""
	if m != nil {
		report, _, _ = m.reportSnapshot()
		pushErr = m.holdPushError()
	}
	info.Hold = d.holdView(p, report, pushErr)
	info.Warnings = append(info.Warnings, holdWarnings(p.PartnerDisplayName, info.Hold, report != nil && report.Hold != nil, report != nil)...)
}

// myDataView fills info.MyData from the partner's report (contracts
// §19.7). mine is state.SetsFor(p.ID).
func (d *Daemon) myDataView(st *state.State, p state.Pairing, report *control.StatusResponse, mine []string, info *localapi.Partner) {
	tot := report.Totals()
	v := &info.MyData
	v.QuotaBytes, v.UsedBytes, v.Files, v.MaxFiles = tot.QuotaBytes, tot.UsedBytes, tot.Files, tot.MaxFiles
	v.MaxSets = report.MaxSets
	labels := make(map[string]string, len(st.Sets))
	for _, b := range st.Sets {
		labels[b.ID] = b.Label
	}
	reported := make(map[string]bool, len(report.Repositories))
	for _, r := range report.Repositories {
		reported[r.ID] = true
		lr := localRepo(r)
		if r.ID == defaultRepo {
			lr.RepoURL = info.RepoURL
		} else {
			lr.RepoURL = setRepoURL(info.RepoURL, r.ID)
			lr.Label = labels[r.ID] // "" for a set this box no longer has
			lr.Orphan = !slices.Contains(mine, r.ID)
			if sp, ok := st.SetPurge(r.ID, p.ID); ok && lr.Orphan {
				v := d.setPurgeView(st, *sp)
				lr.Purge = &v
			}
			if b, ok := st.BackupSet(r.ID); ok && !lr.Orphan {
				mv := d.mirrorView(*b, p.ID)
				lr.Mirror = &mv
			}
		}
		v.Repositories = append(v.Repositories, lr)
	}
	for _, id := range mine {
		if reported[id] {
			continue
		}
		rs := localapi.RepoStatus{
			ID: id, Label: labels[id], Missing: true, RepoURL: setRepoURL(info.RepoURL, id),
			QuotaBytes: tot.QuotaBytes, MaxFiles: tot.MaxFiles,
		}
		// The copy state too: a round may have copied the set after the
		// report was made (M6 review: the friend page said "not there
		// yet" next to a set page that said "up to date").
		if b, ok := st.BackupSet(id); ok {
			mv := d.mirrorView(*b, p.ID)
			rs.Mirror = &mv
		}
		v.Repositories = append(v.Repositories, rs)
	}
	name := p.PartnerDisplayName
	// The quota is fixed when pairing; a partner reporting another one is
	// shown, but warned about (the quota alert uses the smaller, see
	// agreedQuota).
	if len(report.Repositories) > 0 && tot.QuotaBytes != p.QuotaReceivedBytes {
		info.Warnings = append(info.Warnings, localapi.Warning{
			Code: localapi.WarnQuotaMismatch, Side: localapi.SideMyData,
			Message: fmt.Sprintf("%s's server reports a quota of %s for your data, but %s was agreed when pairing.",
				name, localapi.FormatQuota(tot.QuotaBytes), localapi.FormatQuota(p.QuotaReceivedBytes)),
		})
	}
	if len(mine) > 0 && report.MaxSets == 0 {
		info.Warnings = append(info.Warnings, localapi.Warning{
			Code: localapi.WarnSetsUnsupported, Side: localapi.SideMyData,
			Message: fmt.Sprintf("%s's bwf does not store backup sets yet (it runs an older version): your sets are not copied there.", name),
		})
	}
}

// setRepoURL returns the restic URL of set id through the forwarder whose
// default repository URL is base ("rest:http://127.0.0.1:8431/").
func setRepoURL(base, id string) string {
	if base == "" {
		return ""
	}
	return strings.TrimSuffix(base, "/") + "/" + storage.SetsDir + "/" + id + "/"
}

// localRepo converts a control repository status to the local API form.
func localRepo(r control.RepoStatus) localapi.RepoStatus {
	out := localapi.RepoStatus{
		ID: r.ID, UsedBytes: r.UsedBytes, QuotaBytes: r.QuotaBytes,
		Files: r.Files, MaxFiles: r.MaxFiles, Initialized: r.Initialized,
		LastSnapshotAt: r.LastSnapshotAt, AppendOnly: r.AppendOnly,
		PruneWindowUntil: r.PruneWindowUntil, GraceUntil: r.GraceUntil,
		HeldBytes: r.HeldBytes, HeldFiles: r.HeldFiles, MovedBytes: r.MovedBytes, MovedSnapshots: r.MovedSnapshots,
		MovedKeys: r.MovedKeys, WeekMovedBytes: r.WeekMovedBytes,
	}
	if r.Scrub != nil {
		out.Scrub = &localapi.ScrubStatus{LastPassAt: r.Scrub.LastPassAt, CheckedFiles: r.Scrub.CheckedFiles, CorruptFiles: r.Scrub.CorruptFiles}
	}
	return out
}

// overQuota reports whether used is at least percent % of quota (a zero
// quota is never "over": nothing can be stored).
func overQuota(used, quota uint64, percent int) bool {
	return quota > 0 && percent > 0 && float64(used)*100 >= float64(quota)*float64(percent)
}

// usePercent is used as a whole percentage of quota, for messages. The
// numbers may come from a partner, so the result is bounded (0 to 999).
func usePercent(used, quota uint64) int {
	if quota == 0 {
		return 0
	}
	return int(min(float64(used)*100/float64(quota), 999))
}

// warningsFor returns the plan §10 warnings for one side of a pairing.
// hasSets: that side has a set repository or uses sets (my_data: this box
// sends sets there; their_data: the partner has a set here, or its box
// stores sets, so it runs a bwf that backs up with sets), so a "default"
// that was never initialised is not worth a warning: a household that
// uses only sets never initialises it (contracts §19.7).
func warningsFor(side, partner string, v localapi.DataView, hasSets bool, percent int, now time.Time) []localapi.Warning {
	var out []localapi.Warning
	add := func(code, repo, format string, args ...any) {
		out = append(out, localapi.Warning{Code: code, Side: side, Repository: repo, Message: fmt.Sprintf(format, args...)})
	}
	// The quota is the pairing's, over all its repositories.
	if overQuota(v.UsedBytes, v.QuotaBytes, percent) {
		pct := usePercent(v.UsedBytes, v.QuotaBytes)
		if side == localapi.SideMyData {
			add(localapi.WarnQuotaHigh, "", "Your data on %s's server uses %d%% of its quota (%s of %s).", partner, pct,
				localapi.FormatQuota(v.UsedBytes), localapi.FormatQuota(v.QuotaBytes))
		} else {
			add(localapi.WarnQuotaHigh, "", "%s's data on this server uses %d%% of its quota (%s of %s).", partner, pct,
				localapi.FormatQuota(v.UsedBytes), localapi.FormatQuota(v.QuotaBytes))
		}
	}
	for _, r := range v.Repositories {
		switch {
		case r.Initialized, r.Missing, r.Orphan:
			// A missing set has its own state (the mirror, M5b slice 2); an
			// orphan is no longer sent there.
		case r.ID == defaultRepo && hasSets:
		case side == localapi.SideMyData && r.ID == defaultRepo:
			add(localapi.WarnNotInitialized, r.ID, "Your repository on %s's server is not initialised yet: run restic -r %s init.", partner, r.RepoURL)
		case side == localapi.SideMyData:
			add(localapi.WarnNotInitialized, r.ID, "Your backup set %s is not initialised on %s's server yet.", setName(r.Label, r.ID), partner)
		case r.ID == defaultRepo:
			add(localapi.WarnNotInitialized, r.ID, "%s has not initialised its repository on this server yet.", partner)
		default:
			add(localapi.WarnNotInitialized, r.ID, "%s has not initialised its backup set %s on this server yet.", partner, shortID(r.ID))
		}
		if side == localapi.SideMyData && r.LastSnapshotAt != nil && r.LastSnapshotAt.Sub(now) > maxClockSkew {
			add(localapi.WarnSnapshotInFuture, r.ID, "%s's server reports your last backup at %s, which is in the future: the clock of one of the servers is wrong.",
				partner, r.LastSnapshotAt.UTC().Format("2006-01-02 15:04 MST"))
		}
		if r.PruneWindowUntil != nil && r.PruneWindowUntil.After(now) {
			add(localapi.WarnPruneWindowOpen, r.ID, "Pruning is allowed until %s.", r.PruneWindowUntil.UTC().Format("2006-01-02 15:04 MST"))
		}
		if r.GraceUntil != nil {
			add(localapi.WarnGracePeriod, r.ID, "The pairing has ended; the data is kept until %s.", r.GraceUntil.UTC().Format("2006-01-02 15:04 MST"))
		}
	}
	return out
}

// setName names one of my sets in a message: its label, quoted, or the
// first 8 hex digits of its id when the label is not known.
func setName(label, id string) string {
	if label != "" {
		return strconv.Quote(label)
	}
	return shortID(id)
}

// shortID is the first 8 hex digits of a set id, how messages name a
// partner's set (its label is never known here).
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// alertsOf returns a pairing's active alerts in the local API form; never
// nil.
func alertsOf(p state.Pairing) []localapi.Alert {
	out := []localapi.Alert{}
	for _, a := range p.Health.ActiveAlerts {
		out = append(out, localapi.Alert{
			PartnerID: p.ID, Partner: p.PartnerDisplayName, Condition: a.Condition,
			Repository: a.Repository, Since: a.Since, Message: a.Message,
		})
	}
	return out
}
