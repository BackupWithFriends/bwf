package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// Health status (plan §10, contracts §18.3, §18.4): both directions of
// every pairing's storage, as lists of repositories. Today a pairing has
// exactly one repository each way, served at the forwarder's root.

// defaultRepo is the id of a pairing's one repository (contracts §18).
const defaultRepo = "default"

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

// controlStatus answers a partner's GET /v1/status: its own repository on
// this box (control.ServerConfig.Status).
func (d *Daemon) controlStatus(pairingID string) (control.StatusResponse, error) {
	if d.storage == nil {
		return control.StatusResponse{}, errors.New("storage is not running")
	}
	r := d.storage.Repo(pairingID)
	if r == nil {
		return control.StatusResponse{}, errors.New("the repository is not being served yet")
	}
	return control.StatusResponse{Repositories: []control.RepoStatus{controlRepo(defaultRepo, r.Status())}}, nil
}

// controlRepo converts the storage status of one repository.
func controlRepo(id string, st storage.Status) control.RepoStatus {
	cr := control.RepoStatus{
		ID:          id,
		UsedBytes:   st.UsedBytes,
		QuotaBytes:  st.QuotaBytes,
		Files:       st.Files,
		MaxFiles:    st.MaxFiles,
		Initialized: st.Initialized,
		AppendOnly:  st.AppendOnly,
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
		if connected && (!wasConnected || !time.Now().Before(next)) {
			if m.fetchStatus(ctx) {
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
	version := m.controlVersion
	m.mu.Unlock()
	fctx, cancel := context.WithTimeout(ctx, statusFetchTimeout)
	defer cancel()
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
			m.reportErr = "the partner's bwf does not report storage status yet (it runs an older version)"
			return true // asking again soon would not help
		case errors.As(err, &re) && re.Status == http.StatusServiceUnavailable:
			m.reportErr = "the partner's box is not serving our repository yet (it may be starting up)"
		default:
			m.reportErr = err.Error()
		}
		return false
	}
	m.report, m.reportAt, m.reportErr = &sr, now, ""
	return true
}

// reportSnapshot returns the cached partner report (nil if none yet), its
// fetch time and the last fetch error.
func (m *manager) reportSnapshot() (*control.StatusResponse, time.Time, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.report, m.reportAt, m.reportErr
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
		m.d.log.Warn("could not record when the partner was last seen", "partner", m.partnerName(), "err", err)
	}
}

// ---- Building the local API view

// healthInfo fills the M5 health fields of a partner's local API view:
// the last reply, both directions of storage, warnings and active alerts.
func (d *Daemon) healthInfo(st *state.State, p state.Pairing, info *localapi.Partner) {
	now := d.now()
	info.Warnings = []localapi.Warning{}
	info.Alerts = alertsOf(p)
	info.MyData = localapi.DataView{QuotaBytes: p.QuotaReceivedBytes, Repositories: []localapi.RepoStatus{}}
	info.TheirData = localapi.DataView{QuotaBytes: p.QuotaOfferedBytes, Repositories: []localapi.RepoStatus{}, FetchedAt: now.UTC()}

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
		if report != nil {
			info.MyData.FetchedAt = at.UTC()
			info.MyData.Stale = now.Sub(at) > d.timing.StatusStale
			info.MyData.QuotaBytes = 0
			for _, r := range report.Repositories {
				lr := localRepo(r)
				if r.ID == defaultRepo {
					lr.RepoURL = info.RepoURL
				}
				info.MyData.Repositories = append(info.MyData.Repositories, lr)
				info.MyData.QuotaBytes += r.QuotaBytes
				info.MyData.UsedBytes += r.UsedBytes
			}
			// The quota is fixed when pairing; a partner reporting
			// another one is shown, but warned about (the quota alert
			// uses the smaller, see agreedQuota).
			if len(report.Repositories) > 0 && info.MyData.QuotaBytes != p.QuotaReceivedBytes {
				info.Warnings = append(info.Warnings, localapi.Warning{
					Code: localapi.WarnQuotaMismatch, Side: localapi.SideMyData,
					Message: fmt.Sprintf("%s's box reports a quota of %s for your data, but %s was agreed when pairing.",
						p.PartnerDisplayName, localapi.FormatQuota(info.MyData.QuotaBytes), localapi.FormatQuota(p.QuotaReceivedBytes)),
				})
			}
		}
		info.TheirData.Error = m.storageError()
	}
	if d.storage != nil {
		if r := d.storage.Repo(p.ID); r != nil {
			lr := localRepo(controlRepo(defaultRepo, r.Status()))
			info.TheirData.Repositories = append(info.TheirData.Repositories, lr)
			info.TheirData.UsedBytes += lr.UsedBytes
		}
	}
	percent := st.Settings.Alerts.QuotaPercent
	if percent <= 0 {
		percent = state.DefaultQuotaPercent
	}
	info.Warnings = append(info.Warnings, warningsFor(localapi.SideMyData, p.PartnerDisplayName, info.MyData, percent, now)...)
	info.Warnings = append(info.Warnings, warningsFor(localapi.SideTheirData, p.PartnerDisplayName, info.TheirData, percent, now)...)
}

// localRepo converts a control repository status to the local API form.
func localRepo(r control.RepoStatus) localapi.RepoStatus {
	return localapi.RepoStatus{
		ID: r.ID, UsedBytes: r.UsedBytes, QuotaBytes: r.QuotaBytes,
		Files: r.Files, MaxFiles: r.MaxFiles, Initialized: r.Initialized,
		LastSnapshotAt: r.LastSnapshotAt, AppendOnly: r.AppendOnly,
		PruneWindowUntil: r.PruneWindowUntil, GraceUntil: r.GraceUntil,
	}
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
func warningsFor(side, partner string, v localapi.DataView, percent int, now time.Time) []localapi.Warning {
	var out []localapi.Warning
	add := func(code, repo, format string, args ...any) {
		out = append(out, localapi.Warning{Code: code, Side: side, Repository: repo, Message: fmt.Sprintf(format, args...)})
	}
	for _, r := range v.Repositories {
		if !r.Initialized {
			if side == localapi.SideMyData {
				add(localapi.WarnNotInitialized, r.ID, "Your repository on %s's box is not initialised yet: run restic -r %s init.", partner, r.RepoURL)
			} else {
				add(localapi.WarnNotInitialized, r.ID, "%s has not initialised its repository on this box yet.", partner)
			}
		}
		if overQuota(r.UsedBytes, r.QuotaBytes, percent) {
			pct := usePercent(r.UsedBytes, r.QuotaBytes)
			if side == localapi.SideMyData {
				add(localapi.WarnQuotaHigh, r.ID, "Your data on %s's box uses %d%% of its quota (%s of %s).", partner, pct,
					localapi.FormatQuota(r.UsedBytes), localapi.FormatQuota(r.QuotaBytes))
			} else {
				add(localapi.WarnQuotaHigh, r.ID, "%s's data on this box uses %d%% of its quota (%s of %s).", partner, pct,
					localapi.FormatQuota(r.UsedBytes), localapi.FormatQuota(r.QuotaBytes))
			}
		}
		if side == localapi.SideMyData && r.LastSnapshotAt != nil && r.LastSnapshotAt.Sub(now) > maxClockSkew {
			add(localapi.WarnSnapshotInFuture, r.ID, "%s's box reports your last backup at %s, which is in the future: the clock of one of the boxes is wrong.",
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
