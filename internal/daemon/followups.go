package daemon

// The owner follow-ups after M7 (contracts §23) that are not about
// removals (removal.go): the per-friend set limit (§23.5), the bwfd
// overrides of the forwarder base port and the alert thresholds (§23.6),
// and the settings that go with them.

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
)

// Override sources (Config.*Source).
const (
	SourceFlag = "flag"
	SourceEnv  = "env"
)

// AlertOverrides are alert thresholds a bwfd flag or environment variable
// sets for this run (contracts §23.6.3). nil fields leave the stored
// setting in force. They are never written to state.json.
type AlertOverrides struct {
	UnreachableAfter *time.Duration // --alert-unreachable, 0 = off
	SnapshotMaxAge   *time.Duration // --alert-snapshot-age, 0 = off
	GraceLeadDays    *int           // --alert-grace-lead, 1..365
	// Sources: "flag" or "env" ("" reports "config").
	UnreachableSource string
	SnapshotSource    string
	GraceLeadSource   string
}

// maxAlertDuration is the largest alert duration a setting may hold
// (applyAlertSettings: 315360000 s).
const maxAlertDuration = 10 * 365 * 24 * time.Hour

// ParseForwarderPort checks a --forwarder-port or BWF_FORWARDER_PORT
// value: 1024 to 65535.
func ParseForwarderPort(v string) (uint16, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < state.MinForwarderFirstPort || n > 65535 {
		return 0, fmt.Errorf("invalid port %q: use %d to 65535", v, state.MinForwarderFirstPort)
	}
	return uint16(n), nil
}

// ParseAlertDuration checks a --alert-unreachable or --alert-snapshot-age
// value, with the CLI's syntax: a number of days ("3d", "1.5d"), a Go
// duration ("36h", "90m") or "0" (off); at most 3650 days, whole seconds.
func ParseAlertDuration(v string) (time.Duration, error) {
	s := strings.TrimSpace(v)
	bad := fmt.Errorf("invalid duration %q: use for example 3d, 36h or 90m, up to 3650d (0 turns the alert off)", v)
	var d time.Duration
	switch {
	case s == "0":
		return 0, nil
	case strings.HasSuffix(s, "d"):
		f, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || f < 0 || f > 3650 {
			return 0, bad
		}
		d = time.Duration(f * float64(24*time.Hour))
	default:
		var err error
		if d, err = time.ParseDuration(s); err != nil || d < 0 {
			return 0, bad
		}
	}
	if d > maxAlertDuration {
		return 0, bad
	}
	return d.Truncate(time.Second), nil
}

// ParseGraceLead checks a --alert-grace-lead or BWF_ALERT_GRACE_LEAD
// value: 1 to 365 days.
func ParseGraceLead(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "d")))
	if err != nil || n < state.MinGraceEndingLeadDays || n > state.MaxGraceEndingLeadDays {
		return 0, fmt.Errorf("invalid number of days %q: use %d to %d", v, state.MinGraceEndingLeadDays, state.MaxGraceEndingLeadDays)
	}
	return n, nil
}

// checkOverrides checks the overrides in Config (New): a program that
// embeds the daemon gets the same ranges as bwfd's flags.
func checkOverrides(cfg Config) error {
	if p := cfg.ForwarderFirstPort; p != nil && *p < state.MinForwarderFirstPort {
		return fmt.Errorf("forwarder first port %d: use %d to 65535", *p, state.MinForwarderFirstPort)
	}
	a := cfg.AlertOverrides
	for _, d := range []*time.Duration{a.UnreachableAfter, a.SnapshotMaxAge} {
		if d != nil && (*d < 0 || *d > maxAlertDuration) {
			return fmt.Errorf("alert duration %s: use 0 (off) to 3650 days", *d)
		}
	}
	if g := a.GraceLeadDays; g != nil && (*g < state.MinGraceEndingLeadDays || *g > state.MaxGraceEndingLeadDays) {
		return fmt.Errorf("grace lead %d days: use %d to %d", *g, state.MinGraceEndingLeadDays, state.MaxGraceEndingLeadDays)
	}
	return nil
}

// alertSettings is the alert settings in force: the stored ones with this
// run's overrides applied (contracts §23.6.3). Every threshold the daemon
// evaluates is read through it.
func (d *Daemon) alertSettings(st *state.State) state.AlertSettings {
	a := st.Settings.Alerts
	o := d.cfg.AlertOverrides
	if o.UnreachableAfter != nil {
		a.UnreachableAfter = *o.UnreachableAfter
	}
	if o.SnapshotMaxAge != nil {
		a.SnapshotMaxAge = *o.SnapshotMaxAge
	}
	if o.GraceLeadDays != nil {
		a.GraceEndingLeadDays = *o.GraceLeadDays
	}
	return a
}

// graceLead is how long before an ended pairing's data is deleted the
// grace_ending_* alerts start (alerts.grace_ending_lead_days hold days).
func (d *Daemon) graceLead(st *state.State) time.Duration {
	return time.Duration(d.alertSettings(st).GraceLeadDays()) * d.timing.HoldDay
}

// forwarderFirstPort is where the search for a new pairing's forwarder
// port starts: --forwarder-port, then the setting, then 8431.
func (d *Daemon) forwarderFirstPort(st *state.State) uint16 {
	if p := d.cfg.ForwarderFirstPort; p != nil {
		return *p
	}
	return st.Settings.FirstForwarderPort()
}

// nextForwarderPort picks a new pairing's forwarder port in the state
// being written (contracts §23.6.2): the smallest free port from the
// first port on, never the web UI's TCP port. The port is persisted with
// the pairing, so it stays when --forwarder-port is removed.
func (d *Daemon) nextForwarderPort(s *state.State) (uint16, error) {
	base := d.forwarderFirstPort(s)
	port := s.NextForwarderPort(base, d.webTCPPort(s))
	if port == 0 {
		return 0, conflict(fmt.Sprintf("no free forwarder port from %d; choose a lower first port", base))
	}
	return port, nil
}

// webTCPPort is the web UI's listen port in force (whatever its address),
// or 0 when the UI is off or its address is not understood.
func (d *Daemon) webTCPPort(st *state.State) uint16 {
	addr, _ := d.webListen(st)
	if addr == state.WebListenOff {
		return 0
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return 0
	}
	return uint16(n)
}

// overridden lists the settings this run's flags and variables override,
// as JSON paths (GET /v1/settings "overridden").
func (d *Daemon) overridden() []string {
	var out []string
	if d.cfg.ForwarderFirstPort != nil {
		out = append(out, "forwarder_first_port")
	}
	o := d.cfg.AlertOverrides
	if o.UnreachableAfter != nil {
		out = append(out, "alerts.unreachable_after_s")
	}
	if o.SnapshotMaxAge != nil {
		out = append(out, "alerts.snapshot_max_age_s")
	}
	if o.GraceLeadDays != nil {
		out = append(out, "alerts.grace_ending_lead_days")
	}
	return out
}

// ---- The per-friend set limit, storer side (contracts §23.5.2)

// setLimits is what this run learned of each partner's status requests.
type setLimits struct {
	mu sync.Mutex
	// callerMax is the max_repositories of the partner's last status
	// request, clamped to 16..1025; absent until its first request in
	// this run (then 16 applies).
	callerMax map[string]int
	// cutWarned: a listing to this partner was cut to callerMax and
	// logged (once per run).
	cutWarned map[string]bool
}

func newSetLimits() setLimits {
	return setLimits{callerMax: map[string]int{}, cutWarned: map[string]bool{}}
}

// clampCallerMax is §23.5.2's clamp of max_repositories (0: absent or
// malformed).
func clampCallerMax(n int) int {
	return min(max(n, control.LegacyMaxRepositories), control.MaxRepositoriesCeiling)
}

// callerMax is pairing pid's callerMax in this run, and whether a status
// request from it was seen.
func (d *Daemon) callerMax(pid string) (int, bool) {
	d.limits.mu.Lock()
	defer d.limits.mu.Unlock()
	n, ok := d.limits.callerMax[pid]
	if !ok {
		return control.LegacyMaxRepositories, false
	}
	return n, true
}

// setLimit is L, the most set repositories this box lets pairing pid's
// area create: min(settings.max_sets_per_friend, callerMax − 1). A box
// playing M7 (Config.M7Wire) keeps M7's 15. reason is "older_partner"
// when L is below the setting because the partner's bwf cannot see more.
func (d *Daemon) setLimit(st *state.State, pid string) (l int, reason string) {
	setting := st.Settings.SetsPerFriend()
	if d.cfg.M7Wire {
		return min(setting, state.LegacySetsPerFriend), ""
	}
	cm, seen := d.callerMax(pid)
	l = min(setting, cm-1)
	if l < setting && seen {
		reason = localapi.MaxSetsReasonOlderPartner
	}
	return l, reason
}

// noteStatusRequest records a status request's max_repositories from
// pairing pid and gives the area its new policy when L changed.
func (d *Daemon) noteStatusRequest(pid string, maxRepositories int) {
	n := clampCallerMax(maxRepositories)
	if d.cfg.M7Wire {
		n = control.LegacyMaxRepositories // an M7 box ignores the query
	}
	d.limits.mu.Lock()
	old, ok := d.limits.callerMax[pid]
	d.limits.callerMax[pid] = n
	d.limits.mu.Unlock()
	if !ok || old != n {
		d.applyPolicy(pid)
	}
}

// warnCut logs, once per run and pairing, that a status listing was cut
// to what the partner's bwf can see.
func (d *Daemon) warnCut(p state.Pairing, listed, sent int) {
	d.limits.mu.Lock()
	done := d.limits.cutWarned[p.ID]
	d.limits.cutWarned[p.ID] = true
	d.limits.mu.Unlock()
	if !done {
		d.log.Warn("the friend's bwf cannot see all its backup sets here; the status answer lists only the first ones",
			"partner", p.PartnerDisplayName, "repositories", listed, "listed", sent)
	}
}

// applyPolicies gives every served area its current policy (the set limit
// setting changed).
func (d *Daemon) applyPolicies() {
	for _, p := range d.store.Get().Pairings {
		d.applyPolicy(p.ID)
	}
}

// ---- The per-friend set limit, owner side (contracts §23.5.4)

// friendCaps is what this box knows of each friend's set limit: the set
// ids its last report lists, and its max_sets.
type friendCaps struct {
	// sets: per pairing, the set ids in the partner's last report (only
	// for pairings with a report in memory).
	sets map[string][]string
	// reported: per pairing, the max_sets of that report.
	reported map[string]int
	// m7 plays an M7 box (Config.M7Wire): its own cap of 15.
	m7 bool
}

// friendCaps collects the friends' reports. Not to be called inside a
// state write (it takes the managers' locks).
func (d *Daemon) friendCaps() friendCaps {
	c := friendCaps{sets: map[string][]string{}, reported: map[string]int{}, m7: d.cfg.M7Wire}
	d.mu.Lock()
	managers := make([]*manager, 0, len(d.managers))
	for _, m := range d.managers {
		managers = append(managers, m)
	}
	d.mu.Unlock()
	for _, m := range managers {
		report, _, _ := m.reportSnapshot()
		if report == nil {
			continue
		}
		ids := []string{}
		for _, r := range report.Repositories {
			if r.ID != defaultRepo {
				ids = append(ids, r.ID)
			}
		}
		c.sets[m.id] = ids
		c.reported[m.id] = report.MaxSets
	}
	return c
}

// limit is the friend's set limit: its report's max_sets, else the last
// one this box saw (partner_max_sets), else 15. A report without max_sets
// comes from a box older than M5b, which stores no sets: no limit applies
// here (its sets_unsupported warning says why nothing is copied).
func (c friendCaps) limit(p state.Pairing) int {
	n := friendLimit(p, c.reported[p.ID])
	if c.m7 {
		n = min(n, state.LegacySetsPerFriend)
	}
	return n
}

// friendLimit is friendCaps.limit for one pairing given its report's
// max_sets (0 when there is no report or it has none).
func friendLimit(p state.Pairing, reported int) int {
	switch {
	case reported > 0:
		return min(reported, state.MaxSetsPerFriendCeiling)
	case p.PartnerMaxSets > 0:
		return p.PartnerMaxSets
	}
	return state.LegacySetsPerFriend
}

// friendLimitNow is pairing p's friend limit from its manager's report.
func (d *Daemon) friendLimitNow(p state.Pairing) int {
	reported := 0
	if m := d.managerFor(p.ID); m != nil {
		if r, _, _ := m.reportSnapshot(); r != nil {
			reported = r.MaxSets
		}
	}
	n := friendLimit(p, reported)
	if d.cfg.M7Wire {
		n = min(n, state.LegacySetsPerFriend)
	}
	return n
}

// checkPerFriendCap checks the per-friend limit for every pairing that set
// b newly goes to (old is the set before the change, nil on create;
// contracts §23.5.4). For a friend named in b's destinations, the sets it
// already holds (its last report, deleted sets included) count together
// with those that go there: |SetsFor ∪ reported| ≤ its limit. An
// all_friends set is not checked: one full friend must not block a choice
// made for the whole household, and that friend's own 403 is the final
// word, shown on that destination alone (set_limit).
func checkPerFriendCap(s *state.State, old, b *state.BackupSet, caps friendCaps) error {
	if b.AllFriends {
		return nil
	}
	for _, p := range s.Pairings {
		if !b.GoesTo(&p) || (old != nil && old.GoesTo(&p)) {
			continue
		}
		holds := map[string]bool{}
		for _, id := range caps.sets[p.ID] {
			holds[id] = true
		}
		for _, id := range s.SetsFor(p.ID) {
			holds[id] = true
		}
		already := len(holds)
		holds[b.ID] = true
		if limit := caps.limit(p); len(holds) > limit {
			return conflict(fmt.Sprintf("%s's server accepts at most %d of your backup sets and already holds %d (a deleted set counts until its copy there is purged: bwf set purge)",
				partnerName(p), limit, already))
		}
	}
	return nil
}

// setsLimitWarnings are the sets_over_limit and
// sets_limit_older_partner warnings (contracts §23.12) of info.
func (d *Daemon) setsLimitWarnings(st *state.State, p state.Pairing, info *localapi.Partner) []localapi.Warning {
	var out []localapi.Warning
	name := p.PartnerDisplayName
	// my_data: the partner holds more of our sets than it now accepts.
	if n := info.MyData.MaxSets; n > 0 {
		held := 0
		for _, r := range info.MyData.Repositories {
			if r.ID != defaultRepo && !r.Missing {
				held++
			}
		}
		if held > n {
			out = append(out, localapi.Warning{Code: localapi.WarnSetsOverLimit, Side: localapi.SideMyData,
				Message: fmt.Sprintf("%s's server now accepts at most %d of your backup sets and keeps the %d already there; no new set can go there.", name, n, held)})
		}
	}
	// their_data: the area holds more sets than L.
	if p.Unpair == nil {
		l := info.TheirData.MaxSets
		held := 0
		for _, r := range info.TheirData.Repositories {
			if r.ID != defaultRepo {
				held++
			}
		}
		if held > l {
			out = append(out, localapi.Warning{Code: localapi.WarnSetsOverLimit, Side: localapi.SideTheirData,
				Message: fmt.Sprintf("%s has %d backup sets here; you accept %d: they are kept, new ones are refused.", name, held, l)})
		}
		if _, seen := d.callerMax(p.ID); seen && !d.cfg.M7Wire && info.TheirData.MaxSetsReason == localapi.MaxSetsReasonOlderPartner &&
			st.Settings.SetsPerFriend() > state.LegacySetsPerFriend {
			out = append(out, localapi.Warning{Code: localapi.WarnSetsLimitOlderPartner, Side: localapi.SideTheirData,
				Message: fmt.Sprintf("%s's bwf is older: this server accepts at most %d of %s's backup sets until %s updates.", name, l, name, name)})
		}
	}
	return out
}
