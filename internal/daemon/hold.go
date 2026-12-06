package daemon

// The delete hold (contracts §21): the storer applies the effective hold
// to each partner's area (holdLoop: promote, rule, purge, slot release),
// answers the owner's POST /v1/hold and /v1/hold/put-back, reports the
// hold in its status answer; the owner pushes its wishes to each partner
// (holdPushLoop); both show the hold and raise the burst alerts.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bwf/bwf/internal/alert"
	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// Burst alert minimums (contracts §21.7).
const (
	holdBurstMinBytes     = 16 << 20
	holdBurstMinSnapshots = 3
)

// ---- Conversions

func ctlHoldValue(v state.HoldValue) control.HoldValue {
	return control.HoldValue{Days: v.Days, UntilApproved: v.UntilApproved}
}

func stateHoldValue(v control.HoldValue) state.HoldValue {
	return state.HoldValue{Days: v.Days, UntilApproved: v.UntilApproved}
}

func apiHoldValue(v state.HoldValue) localapi.HoldValue {
	return localapi.HoldValue{Days: v.Days, UntilApproved: v.UntilApproved}
}

func apiFromCtlValue(v control.HoldValue) localapi.HoldValue {
	return localapi.HoldValue{Days: v.Days, UntilApproved: v.UntilApproved}
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func ctlHoldSetting(r state.HoldRecord, known bool) control.HoldSetting {
	s := control.HoldSetting{Known: known, Value: ctlHoldValue(r.Value), Since: r.Since.UTC()}
	if r.Pending != nil {
		s.Pending = &control.HoldPending{Value: ctlHoldValue(r.Pending.Value), RecordedAt: r.Pending.RecordedAt.UTC(),
			EffectiveAt: timePtr(r.Pending.EffectiveAt)}
	}
	return s
}

func apiHoldSetting(r state.HoldRecord, known bool) localapi.HoldSetting {
	s := localapi.HoldSetting{Known: known, Value: apiHoldValue(r.Value), Since: r.Since.UTC()}
	if r.Pending != nil {
		s.Pending = &localapi.HoldPending{Value: apiHoldValue(r.Pending.Value), RecordedAt: r.Pending.RecordedAt.UTC(),
			EffectiveAt: timePtr(r.Pending.EffectiveAt)}
	}
	return s
}

func apiFromCtlSetting(s control.HoldSetting, known bool) localapi.HoldSetting {
	out := localapi.HoldSetting{Known: known, Value: apiFromCtlValue(s.Value), Since: s.Since}
	if s.Pending != nil {
		out.Pending = &localapi.HoldPending{Value: apiFromCtlValue(s.Pending.Value), RecordedAt: s.Pending.RecordedAt, EffectiveAt: s.Pending.EffectiveAt}
	}
	return out
}

// ctlTarget is the target of a reported setting (pending, else in force).
func ctlTarget(s control.HoldSetting) control.HoldValue {
	if s.Pending != nil {
		return s.Pending.Value
	}
	return s.Value
}

// describeHold is a hold value in words: "30 days", "until approved".
func describeHold(v state.HoldValue) string {
	if v.UntilApproved {
		return "until approved"
	}
	return fmt.Sprintf("%d days", v.Days)
}

// ---- The storer: rule, loop, purge

// promoted returns p's hold with every due pending change applied at t
// (a copy: the state is not changed).
func promoted(p state.Pairing, t time.Time) state.Hold {
	h := p.Hold
	h.Promote(t)
	return h
}

// holdRule is how the area of pairing p is treated at t (contracts
// §21.4.7): the effective hold of both settings in force, the freeze
// flags, the last approval and the clock floor (the pairing's creation).
func (d *Daemon) holdRule(p state.Pairing, t time.Time) storage.HoldRule {
	h := promoted(p, t)
	eff := h.Effective(t)
	return storage.HoldRule{
		Frozen:          h.FrozenHere(),
		UntilApproved:   eff.UntilApproved,
		Hold:            time.Duration(eff.Days) * d.timing.HoldDay,
		ApprovedThrough: h.ApprovedThrough,
		NotBefore:       p.CreatedAt,
		Window:          d.timing.HoldBurstWindow,
	}
}

// holdHooks are the storage callbacks of pairing pid's area.
func (d *Daemon) holdHooks(pid string) storage.Hooks {
	return storage.Hooks{
		OnHold: func(repo, object string) { d.onHold(pid, repo, object) },
		Now:    d.now,
	}
}

// kickHold asks the hold loop for a pass now.
func (d *Daemon) kickHold() {
	select {
	case d.holdKick <- struct{}{}:
	default:
	}
}

// holdLoop runs a pass at start, every Timing.HoldPurge, and when kicked
// (an area was added, an approval, a freeze change, a setting change).
func (d *Daemon) holdLoop(ctx context.Context) {
	for {
		d.holdPass(ctx)
		t := time.NewTimer(d.timing.HoldPurge)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-d.holdKick:
			t.Stop()
		}
	}
}

// holdPass promotes due pending changes (persisted, with events), gives
// every served area its current rule, and purges what is due.
func (d *Daemon) holdPass(ctx context.Context) {
	now := d.now()
	d.promoteHolds(now)
	// Ended pairings: deletion, removal, candidates (contracts §22.3.5,
	// §22.3.6, §22.5.4), for every pairing, served or not.
	d.lifecyclePass(ctx, now)
	if d.storage == nil {
		return
	}
	st := d.store.Get()
	changed := false
	for _, p := range st.Pairings {
		r := d.storage.Repo(p.ID)
		if r == nil {
			continue
		}
		rule := d.holdRule(p, now)
		r.SetHoldRule(rule)
		res, err := r.Purge(ctx, now)
		if err != nil && ctx.Err() == nil {
			d.log.Warn("purging held files failed", "partner", p.PartnerDisplayName, "err", err)
		}
		d.reportPurge(p, rule, res)
		changed = changed || res.Purged > 0 || len(res.Released) > 0
	}
	if changed {
		d.wakeAlertCheck()
	}
}

// reportPurge records the events of a purge pass.
func (d *Daemon) reportPurge(p state.Pairing, rule storage.HoldRule, res storage.PurgeResult) {
	name := p.PartnerDisplayName
	if res.Purged > 0 {
		why := fmt.Sprintf("more than %s ago", humanDuration(rule.Hold))
		if rule.UntilApproved || (!rule.ApprovedThrough.IsZero() && rule.Hold == 0) {
			why = "before your approval"
		}
		d.log.Info("purged held files", "partner", name, "files", res.Purged, "bytes", res.PurgedBytes)
		d.event(evHold, p.ID, name, "Purged %d files (%s) that %s deleted %s.", res.Purged, localapi.FormatQuota(uint64(res.PurgedBytes)), name, why)
	}
	if res.FloorReset > 0 {
		d.event(evHold, p.ID, name, "%d held files of %s had a time before the pairing was made; their hold starts again now (was the clock wrong?).", res.FloorReset, name)
	}
	for _, sid := range res.Released {
		d.event(evHold, p.ID, name, "%s deleted backup set %s; it has left the hold and its slot is free.", name, shortID(sid))
	}
}

// promoteHolds applies due pending changes of every pairing in the state
// and records an event for each one that took effect.
func (d *Daemon) promoteHolds(now time.Time) {
	type took struct {
		id, name, what string
	}
	var events []took
	err := d.store.Update(func(s *state.State) error {
		changed := false
		for i := range s.Pairings {
			p := &s.Pairings[i]
			h := &p.Hold
			mineP, theirsP := h.Mine.Pending, h.Theirs.Pending
			if !h.Promote(now) {
				continue
			}
			changed = true
			if mineP != nil && h.Mine.Pending == nil {
				events = append(events, took{p.ID, p.PartnerDisplayName, "Your shorter delete hold for " + p.PartnerDisplayName + " (" + describeHold(h.Mine.Value) + ") is in force now."})
			}
			if theirsP != nil && h.Theirs.Pending == nil {
				events = append(events, took{p.ID, p.PartnerDisplayName, p.PartnerDisplayName + "'s shorter delete hold (" + describeHold(h.Theirs.Value) + ") is in force here now."})
			}
		}
		if !changed {
			return errNoChange
		}
		return nil
	})
	if err != nil && err != errNoChange {
		d.log.Warn("could not store a hold setting that took effect", "err", err)
		return
	}
	for _, e := range events {
		d.event(evHold, e.id, e.name, "%s", e.what)
	}
	if len(events) > 0 {
		d.wakeAlertCheck()
		d.kickHoldPushes()
	}
}

// onHold is called by the storage service after an object of pairing
// pid's repository repo moved into the hold. A scrub record that lists
// the object as damaged drops it (contracts §21.8.4): the damage is gone
// from the served tree. When the list empties while more damage was
// counted, the repository's last pass is reset so the next scrub lists
// the rest.
func (d *Daemon) onHold(pid, repo, object string) {
	d.scrub.mu.Lock()
	rec, ok := d.scrub.recs[pid][repo]
	if !ok || !slices.Contains(rec.CorruptObjects, object) {
		d.scrub.mu.Unlock()
		return
	}
	rec.CorruptObjects = slices.DeleteFunc(slices.Clone(rec.CorruptObjects), func(n string) bool { return n == object })
	rec.Corrupt = max(rec.Corrupt-1, 0)
	if len(rec.CorruptObjects) == 0 && rec.Corrupt > 0 {
		rec.LastPassAt = time.Time{}
	}
	d.scrub.recs[pid][repo] = rec
	d.scrub.mu.Unlock()
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(pid)
		if !ok {
			return errNoChange
		}
		for i := range p.Health.Scrub {
			if p.Health.Scrub[i].Repository == repo {
				p.Health.Scrub[i] = rec
				return nil
			}
		}
		return errNoChange
	})
	if err != nil && err != errNoChange {
		d.log.Warn("could not store the scrub record after a repair", "err", err)
	}
	d.wakeAlertCheck()
}

// ---- The storer: control API

// controlHold handles POST /v1/hold from the owner pid (contracts
// §21.3.2): its setting (rule C1 makes a re-send a no-op) and only its
// own freeze flag.
func (d *Daemon) controlHold(pid string, req control.HoldRequest) (control.HoldReport, error) {
	if d.storage == nil || d.storage.Repo(pid) == nil {
		return control.HoldReport{}, errors.New("the area is not served")
	}
	v := stateHoldValue(*req.Setting)
	if !v.Valid() {
		return control.HoldReport{}, control.ErrBadHold
	}
	now := d.now()
	var msgs []string
	var name string
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(pid)
		if !ok {
			return errNoChange
		}
		name = p.PartnerDisplayName
		h := &p.Hold
		before := h.Theirs.Value
		changed := h.Theirs.Change(v, now, h.ApprovedThrough, d.timing.HoldDay)
		if changed {
			if h.Theirs.Pending != nil {
				when := "at your next approval"
				if !h.Theirs.Pending.EffectiveAt.IsZero() {
					when = "on " + h.Theirs.Pending.EffectiveAt.Local().Format("2006-01-02 15:04") + " (after the old " + describeHold(before) + ")"
				}
				msgs = append(msgs, fmt.Sprintf("%s's box asks to hold deletes for %s instead of %s; this takes effect here %s.", name, describeHold(v), describeHold(before), when))
			} else {
				msgs = append(msgs, fmt.Sprintf("%s's box asks to hold deletes for %s; this applies here now.", name, describeHold(h.Theirs.Value)))
			}
		}
		if !h.Theirs.Known {
			h.Theirs.Known, changed = true, true
		}
		switch {
		case *req.Freeze && h.FrozenByPartnerAt.IsZero():
			h.FrozenByPartnerAt, changed = now.UTC(), true
			msgs = append(msgs, fmt.Sprintf("%s froze its data on this box.", name))
		case !*req.Freeze && !h.FrozenByPartnerAt.IsZero():
			h.FrozenByPartnerAt, changed = time.Time{}, true
			msgs = append(msgs, fmt.Sprintf("%s unfroze its data on this box.", name))
		}
		if !changed {
			return errNoChange
		}
		return nil
	})
	if err != nil && err != errNoChange {
		return control.HoldReport{}, err
	}
	for _, m := range msgs {
		d.event(evHold, pid, name, "%s", m)
	}
	if len(msgs) > 0 {
		d.kickHold()
		d.wakeAlertCheck()
	}
	p, ok := d.store.Get().Pairing(pid)
	if !ok {
		return control.HoldReport{}, errors.New("no such pairing")
	}
	rep := d.holdReport(*p)
	return *rep, nil
}

// controlPutBack handles POST /v1/hold/put-back from the owner pid.
func (d *Daemon) controlPutBack(ctx context.Context, pid string, repos []string) (control.PutBackResult, error) {
	if d.storage == nil || d.storage.Repo(pid) == nil {
		return control.PutBackResult{}, errors.New("the area is not served")
	}
	res, err := d.putBackHere(ctx, pid, repos)
	if errors.Is(err, storage.ErrNotFrozen) {
		return control.PutBackResult{}, fmt.Errorf("%w", control.ErrNotFrozen)
	}
	if err != nil {
		return control.PutBackResult{}, err
	}
	return control.PutBackResult{PutBack: res.PutBack, PutBackBytes: res.PutBackBytes, AlreadyThere: res.AlreadyThere,
		Damaged: res.Damaged, Failed: res.Failed, Remaining: res.Remaining}, nil
}

// putBackHere runs one bounded put back of pairing pid's area here (the
// rule is refreshed first, so a freeze just set counts).
func (d *Daemon) putBackHere(ctx context.Context, pid string, repos []string) (storage.PutBackResult, error) {
	p, ok := d.store.Get().Pairing(pid)
	r := d.storage.Repo(pid)
	if !ok || r == nil {
		return storage.PutBackResult{}, errors.New("the area is not served")
	}
	r.SetHoldRule(d.holdRule(*p, d.now()))
	res, err := r.PutBack(ctx, repos)
	if err == nil && (res.PutBack > 0 || res.AlreadyThere > 0 || res.Failed > 0) {
		d.event(evHold, pid, p.PartnerDisplayName, "Put back %d held files (%s) of %s on this box (%d were there already, %d damaged, %d failed, %d left).",
			res.PutBack, localapi.FormatQuota(uint64(res.PutBackBytes)), p.PartnerDisplayName, res.AlreadyThere, res.Damaged, res.Failed, res.Remaining)
		d.wakeAlertCheck()
	}
	return res, err
}

// holdReport is the "hold" object of the status answer for pairing p's
// area here (contracts §21.3.1). storer is this box's own setting (its
// mine), owner the partner's as recorded here (its theirs).
func (d *Daemon) holdReport(p state.Pairing) *control.HoldReport {
	now := d.now()
	h := promoted(p, now)
	rep := &control.HoldReport{
		Storer:           ctlHoldSetting(h.Mine, false),
		Owner:            ctlHoldSetting(h.Theirs, h.Theirs.Known),
		Effective:        ctlHoldValue(h.Effective(now)),
		FrozenByOwner:    !h.FrozenByPartnerAt.IsZero(),
		FrozenByOwnerAt:  timePtr(h.FrozenByPartnerAt),
		FrozenByStorer:   !h.FrozenHereAt.IsZero(),
		FrozenByStorerAt: timePtr(h.FrozenHereAt),
		ApprovedThrough:  timePtr(h.ApprovedThrough),
		WindowS:          int64(d.timing.HoldBurstWindow / time.Second),
	}
	if d.storage != nil {
		if r := d.storage.Repo(p.ID); r != nil {
			as := r.Status()
			rep.HeldBytes, rep.HeldFiles = as.HeldBytes, as.HeldFiles
			rep.OldestHeldAt, rep.NextPurgeAt = timePtr(as.OldestHeldAt), timePtr(as.NextPurgeAt)
			rep.MovedBytes, rep.MovedSnapshots = as.MovedBytes, as.MovedSnapshots
		}
	}
	return rep
}

// ---- Views

// holdView is Partner.Hold (contracts §21.10.1).
func (d *Daemon) holdView(p state.Pairing, report *control.StatusResponse, pushErr string) localapi.HoldView {
	now := d.now()
	h := promoted(p, now)
	v := localapi.HoldView{
		Mine:            apiHoldSetting(h.Mine, true),
		Theirs:          apiHoldSetting(h.Theirs, h.Theirs.Known),
		FreezeRequested: !h.FreezeThereAt.IsZero(),
		PushError:       pushErr,
		// Read before the held counts below (holdReport): a file held
		// after AsOf may be counted, but an approval through AsOf never
		// releases a file that was not counted (contracts §21.5.2).
		AsOf:      now.UTC(),
		BurstHere: burstActive(p),
	}
	here := d.holdReport(p)
	v.Here = areaView(*here)
	v.Here.Supported = true
	if report != nil && report.Hold != nil {
		v.There = areaView(*report.Hold)
		v.There.Supported = true
	}
	return v
}

// areaView converts a hold report to the local API form.
func areaView(r control.HoldReport) localapi.HoldArea {
	a := localapi.HoldArea{
		Effective:        apiFromCtlValue(r.Effective),
		StorerSetting:    apiFromCtlSetting(r.Storer, true),
		OwnerSetting:     apiFromCtlSetting(r.Owner, r.Owner.Known),
		FrozenByOwner:    r.FrozenByOwner,
		FrozenByOwnerAt:  deref(r.FrozenByOwnerAt),
		FrozenByStorer:   r.FrozenByStorer,
		FrozenByStorerAt: deref(r.FrozenByStorerAt),
		ApprovedThrough:  deref(r.ApprovedThrough),
		HeldBytes:        r.HeldBytes,
		HeldFiles:        r.HeldFiles,
		OldestHeldAt:     deref(r.OldestHeldAt),
		NextPurgeAt:      deref(r.NextPurgeAt),
		MovedBytes:       r.MovedBytes,
		MovedSnapshots:   r.MovedSnapshots,
		WindowS:          r.WindowS,
	}
	a.WaitingApproval = r.Effective.UntilApproved && r.HeldFiles > 0
	return a
}

// holdWarnings are the §21.7 warnings of one pairing.
func holdWarnings(name string, v localapi.HoldView, reportHasHold, haveReport bool) []localapi.Warning {
	var out []localapi.Warning
	add := func(side, code, msg string) {
		out = append(out, localapi.Warning{Code: code, Side: side, Message: msg})
	}
	frozenMsg := func(a localapi.HoldArea, owner, storer string) string {
		switch {
		case a.FrozenByOwner && a.FrozenByStorer:
			return fmt.Sprintf("frozen by %s (since %s) and by %s (since %s)", owner, a.FrozenByOwnerAt.Local().Format("2006-01-02 15:04"), storer, a.FrozenByStorerAt.Local().Format("2006-01-02 15:04"))
		case a.FrozenByOwner:
			return fmt.Sprintf("frozen by %s since %s", owner, a.FrozenByOwnerAt.Local().Format("2006-01-02 15:04"))
		default:
			return fmt.Sprintf("frozen by %s since %s", storer, a.FrozenByStorerAt.Local().Format("2006-01-02 15:04"))
		}
	}
	if v.Here.Frozen() {
		add(localapi.SideTheirData, localapi.WarnHoldFrozen, fmt.Sprintf("%s's data on this box is %s: nothing held is deleted.", name, frozenMsg(v.Here, name, "you")))
	}
	if v.Here.WaitingApproval {
		add(localapi.SideTheirData, localapi.WarnHoldWaitingApproval, fmt.Sprintf("%d files (%s) %s deleted are held until you approve: bwf hold %s approve.",
			v.Here.HeldFiles, localapi.FormatQuota(uint64(v.Here.HeldBytes)), name, name))
	}
	if p := v.Theirs.Pending; p != nil {
		add(localapi.SideTheirData, localapi.WarnHoldPendingChange, fmt.Sprintf("%s asked to shorten the delete hold for its data here to %s; this takes effect %s.",
			name, describeAPIHold(p.Value), pendingWhen(p)))
	}
	if !haveReport {
		return out
	}
	if !reportHasHold {
		add(localapi.SideMyData, localapi.WarnHoldUnsupported, fmt.Sprintf("%s's bwf cannot delete yet (it runs an older version): your copies there only grow.", name))
		return out
	}
	if v.There.Frozen() {
		add(localapi.SideMyData, localapi.WarnHoldFrozen, fmt.Sprintf("Your data on %s's box is %s: nothing held there is deleted.", name, frozenMsg(v.There, "you", name)))
	}
	if v.There.WaitingApproval {
		add(localapi.SideMyData, localapi.WarnHoldWaitingApproval, fmt.Sprintf("%d files (%s) you deleted on %s's box are held until %s approves.",
			v.There.HeldFiles, localapi.FormatQuota(uint64(v.There.HeldBytes)), name, name))
	}
	if p := v.There.OwnerSetting.Pending; p != nil {
		add(localapi.SideMyData, localapi.WarnHoldPendingChange, fmt.Sprintf("Your shorter delete hold (%s) takes effect on %s's box %s.", describeAPIHold(p.Value), name, pendingWhen(p)))
	}
	if v.PushError != "" {
		add(localapi.SideMyData, localapi.WarnHoldPushFailed, fmt.Sprintf("Could not send your delete hold settings to %s's box: %s", name, v.PushError))
	}
	return out
}

func describeAPIHold(v localapi.HoldValue) string {
	return describeHold(state.HoldValue{Days: v.Days, UntilApproved: v.UntilApproved})
}

func pendingWhen(p *localapi.HoldPending) string {
	if p.EffectiveAt == nil {
		return "at the next approval on the storing box"
	}
	return "on " + p.EffectiveAt.Local().Format("2006-01-02 15:04")
}

// ---- Alerts (contracts §21.7)

// burstActive reports whether a hold_burst_their_data alert (of the area
// or of one repository) is on for pairing p.
func burstActive(p state.Pairing) bool {
	return slices.ContainsFunc(p.Health.ActiveAlerts, func(a state.ActiveAlert) bool {
		return a.Condition == alert.HoldBurstTheirData
	})
}

// burstOn evaluates the burst condition (contracts §21.7) for what moved
// into the hold within the window (bytes, snapshot files, key files)
// against what is served plus what moved: more than p % of the bytes
// (at least holdBurstMinBytes) or of the snapshot files (at least
// holdBurstMinSnapshots), or any key file. Keys are tiny, so they never
// count in the percentages, yet without them the repository cannot be
// decrypted; bwf itself never deletes a key (only "restic key remove" or
// "restic key passwd" by the owner does). p <= 0 turns all of it off.
func burstOn(p int, movedB, servedB, movedS, servedS, movedK int64) bool {
	if p <= 0 {
		return false
	}
	if movedK > 0 {
		return true
	}
	baseB, baseS := servedB+movedB, servedS+movedS
	return (movedB >= holdBurstMinBytes && movedB*100 > int64(p)*baseB) ||
		(movedS >= holdBurstMinSnapshots && movedS*100 > int64(p)*baseS)
}

// keysNote is the burst message's part about key files.
func keysNote(movedK int64) string {
	if movedK == 0 {
		return ""
	}
	return fmt.Sprintf(" It deleted %d key files: without a key the copy cannot be read, unless this was a restic password change.", movedK)
}

func burstPercent(moved, served int64) int64 {
	if moved+served == 0 {
		return 0
	}
	return moved * 100 / (moved + served)
}

// theirBurstObservations: the partner's data here, per repository and for
// the whole area.
func (d *Daemon) theirBurstObservations(cfg state.AlertSettings, p state.Pairing, area *storage.AreaStatus, now time.Time) []alert.Observation {
	var out []alert.Observation
	name := p.PartnerDisplayName
	pct := cfg.HoldBurstPercent
	window := humanDuration(d.timing.HoldBurstWindow)
	rule := d.holdRule(p, now)
	until := "until you approve"
	if !rule.UntilApproved {
		until = "until " + now.Add(rule.Hold).Local().Format("2006-01-02") + " at the earliest"
	}
	var tb, tsb, tm, tms, tmk int64
	for _, rs := range area.Repositories {
		served := int64(rs.UsedBytes)
		tb, tsb, tm, tms, tmk = tb+served, tsb+rs.SnapshotFiles, tm+rs.MovedBytes, tms+rs.MovedSnapshots, tmk+rs.MovedKeys
		what := "repository"
		if rs.ID != defaultRepo {
			what = "backup set " + shortID(rs.ID)
		}
		on := burstOn(pct, rs.MovedBytes, served, rs.MovedSnapshots, rs.SnapshotFiles, rs.MovedKeys)
		out = append(out, alert.Observation{Key: alert.Key{Condition: alert.HoldBurstTheirData, Repository: rs.ID}, Reading: reading(on),
			Message: fmt.Sprintf("%s's box deleted %d %% of %s on this box within %s (%s, %d snapshots).%s The files are held %s. If %s did not mean this, freeze the data: bwf freeze %s --here.",
				name, burstPercent(rs.MovedBytes, served), what, window, localapi.FormatQuota(uint64(rs.MovedBytes)), rs.MovedSnapshots, keysNote(rs.MovedKeys), until, name, name)})
	}
	on := burstOn(pct, tm, tb, tms, tsb, tmk)
	out = append(out, alert.Observation{Key: alert.Key{Condition: alert.HoldBurstTheirData}, Reading: reading(on),
		Message: fmt.Sprintf("%s's box deleted %d %% of its data on this box within %s (%s, %d snapshots).%s The files are held %s. If %s did not mean this, freeze the data: bwf freeze %s --here.",
			name, burstPercent(tm, tb), window, localapi.FormatQuota(uint64(tm)), tms, keysNote(tmk), until, name, name)})
	return out
}

// myBurstObservations: our data on the partner's box, from its report,
// with this box's own threshold; unknown without hold in the report.
func myBurstObservations(cfg state.AlertSettings, st *state.State, p state.Pairing, report *control.StatusResponse, known []string) []alert.Observation {
	if report.Hold == nil {
		return nil // unknown: no reading changes anything
	}
	var out []alert.Observation
	name := p.PartnerDisplayName
	window := humanDuration(time.Duration(report.Hold.WindowS) * time.Second)
	var tb, tsb, tm, tms, tmk int64
	for _, r := range report.Repositories {
		served := int64(r.UsedBytes)
		tb, tsb, tm, tms, tmk = tb+served, tsb+r.SnapshotFiles, tm+r.MovedBytes, tms+r.MovedSnapshots, tmk+r.MovedKeys
		if !slices.Contains(known, r.ID) {
			continue
		}
		what := "your repository"
		if b, ok := st.BackupSet(r.ID); ok {
			what = fmt.Sprintf("your backup set %q", b.Label)
		}
		on := burstOn(cfg.HoldBurstPercent, r.MovedBytes, served, r.MovedSnapshots, r.SnapshotFiles, r.MovedKeys)
		out = append(out, alert.Observation{Key: alert.Key{Condition: alert.HoldBurstMyData, Repository: r.ID}, Reading: reading(on),
			Message: fmt.Sprintf("%s lost %d %% of its copy on %s's box within %s (%s, %d snapshots, %d key files); %s's box holds the files. If you did not mean this, freeze it: bwf freeze %s --there.",
				what, burstPercent(r.MovedBytes, served), name, window, localapi.FormatQuota(uint64(r.MovedBytes)), r.MovedSnapshots, r.MovedKeys, name, name)})
	}
	on := burstOn(cfg.HoldBurstPercent, tm, tb, tms, tsb, tmk)
	out = append(out, alert.Observation{Key: alert.Key{Condition: alert.HoldBurstMyData}, Reading: reading(on),
		Message: fmt.Sprintf("Your data on %s's box lost %d %% within %s (%s, %d snapshots, %d key files); %s's box holds the files. If you did not mean this, freeze it: bwf freeze %s --there.",
			name, burstPercent(tm, tb), window, localapi.FormatQuota(uint64(tm)), tms, tmk, name, name)})
	return out
}

// holdShorteningObservation: the partner's shorter setting is pending here.
func holdShorteningObservation(p state.Pairing, now time.Time) alert.Observation {
	h := promoted(p, now)
	o := alert.Observation{Key: alert.Key{Condition: alert.HoldShortening}, Reading: alert.Off}
	if pend := h.Theirs.Pending; pend != nil {
		when := "at your next approval"
		if !pend.EffectiveAt.IsZero() {
			when = "on " + pend.EffectiveAt.Local().Format("2006-01-02")
		}
		o.Reading = alert.On
		o.Message = fmt.Sprintf("%s's box asks to shorten the delete hold for its data here from %s to %s; this takes effect %s.",
			p.PartnerDisplayName, describeHold(h.Theirs.Value), describeHold(pend.Value), when)
	}
	return o
}

func reading(on bool) alert.Reading {
	if on {
		return alert.On
	}
	return alert.Off
}
