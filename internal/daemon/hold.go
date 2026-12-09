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
		WeekWindow:      d.timing.HoldBurstWeekWindow,
	}
}

// holdHooks are the storage callbacks of pairing pid's area.
func (d *Daemon) holdHooks(pid string) storage.Hooks {
	return storage.Hooks{
		OnHold: func(repo, object string) { d.onHold(pid, repo, object) },
		Now:    d.now,
		// The first upload of backup data is recorded before the upload
		// is answered (contracts §25.6.1 rule 1).
		OnFirstData: func() { d.recordFirstData(pid) },
	}
}

// recordFirstData persists that this box's area for pairing pid holds
// backup data (contracts §25.6.1): hold.first_data_at, set once and never
// cleared. From then on a shorter hold for the partner's data here waits
// for the old period (Hold.Apply). It is a no-op when already set.
func (d *Daemon) recordFirstData(pid string) {
	now := d.now().UTC()
	var name string
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(pid)
		if !ok || p.Hold.HoldsData() {
			return errNoChange
		}
		p.Hold.FirstDataAt = now
		name = p.PartnerDisplayName
		return nil
	})
	switch {
	case err == errNoChange:
	case err != nil:
		// The in-memory flag (storage's HasData) still closes the window
		// for this run, and the next start's scan records it.
		d.log.Warn("could not record a friend's first data", "partner_id", pid, "err", err)
	default:
		d.log.Info("a friend's first data arrived", "partner", name, "partner_id", pid)
		d.event(evHold, pid, name, "%s's first data arrived on this server. From now on a shorter delete hold for %s's data takes effect only after the old period.", name, name)
	}
}

// areaData reads what storage knows of an area now (contracts §25.6.1
// rule 3): whether it has held backup data, and whether it is known
// empty (served and no data; an area that is not served is neither). A
// hold change calls it inside its store.Update, after reading the
// persisted first_data_at: storage sets HasData at the first data upload
// (a compare-and-swap) before that upload is answered and before the
// flag is persisted, and persisting takes the store lock the hold change
// holds; so a change either sees the data or comes before an upload
// that has not been answered yet.
func areaData(r *storage.Repo) (hasData, knownEmpty bool) {
	if r == nil {
		return false, false
	}
	hasData = r.HasData()
	return hasData, !hasData
}

// areaKnownEmpty reports whether this box's area for pid is served and
// holds no backup data. An area that is not served (yet) is not known
// empty: a hold change then follows C1..C3 (contracts §25.6.2, failing
// closed).
func (d *Daemon) areaKnownEmpty(pid string) bool {
	if d.storage == nil {
		return false
	}
	r := d.storage.Repo(pid)
	return r != nil && !r.HasData()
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
		if res.ByApproval > 0 {
			// Files released only by the storer owner's approval that
			// its own purge did not remove (it was cut short, failed or
			// lost the race to this pass): still a removal the partner
			// is told about (contracts §23.2.2). A frozen rule purges
			// nothing, so no freeze was gone past.
			d.recordHeldRemoval(p.ID, storage.PurgeResult{Purged: res.ByApproval, PurgedBytes: res.ByApprovalBytes},
				overrodeOf(p, now, !rule.UntilApproved, false))
		}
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
	repo := d.storage.Repo(pid)
	var msgs []string
	var name string
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(pid)
		if !ok {
			return errNoChange
		}
		name = p.PartnerDisplayName
		h := &p.Hold
		// Read under the store lock, so a first upload's flag cannot be
		// set between this read and the change (areaData).
		hasData, empty := areaData(repo)
		before := h.Theirs.Value
		var changed, recChanged, atOnce bool
		if d.cfg.M7Wire {
			// M7 learned every value through C1..C3.
			recChanged = h.Theirs.Change(v, now, h.ApprovedThrough, d.timing.HoldDay)
		} else {
			// At once while this box holds none of the partner's data,
			// else C1..C3 (contracts §25.6.2). Data that storage has but
			// the state does not record yet is recorded first.
			if !h.HoldsData() && hasData {
				h.FirstDataAt, changed = now.UTC(), true
			}
			atOnce = h.ChangesAtOnce(empty)
			recChanged = h.Apply(&h.Theirs, v, now, d.timing.HoldDay, empty)
		}
		if recChanged {
			changed = true
			switch {
			case h.Theirs.Pending != nil:
				when := "at your next approval"
				if !h.Theirs.Pending.EffectiveAt.IsZero() {
					when = "on " + h.Theirs.Pending.EffectiveAt.Local().Format("2006-01-02 15:04") + " (after the old " + describeHold(before) + ")"
				}
				msgs = append(msgs, fmt.Sprintf("%s's server asks to hold deletes for %s instead of %s; this takes effect here %s.", name, describeHold(v), describeHold(before), when))
			case atOnce:
				msgs = append(msgs, fmt.Sprintf("%s's server asks to hold deletes for %s; this applies here now (%s has stored nothing here yet).", name, describeHold(h.Theirs.Value), name))
			default:
				msgs = append(msgs, fmt.Sprintf("%s's server asks to hold deletes for %s; this applies here now.", name, describeHold(h.Theirs.Value)))
			}
		}
		if !h.Theirs.Known {
			h.Theirs.Known, changed = true, true
		}
		switch {
		case *req.Freeze && h.FrozenByPartnerAt.IsZero():
			h.FrozenByPartnerAt, changed = now.UTC(), true
			msgs = append(msgs, fmt.Sprintf("%s froze its data on this server.", name))
		case !*req.Freeze && !h.FrozenByPartnerAt.IsZero():
			h.FrozenByPartnerAt, changed = time.Time{}, true
			msgs = append(msgs, fmt.Sprintf("%s unfroze its data on this server.", name))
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
		d.event(evHold, pid, p.PartnerDisplayName, "Put back %d held files (%s) of %s on this server (%d were there already, %d damaged, %d failed, %d left).",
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
			rep.WeekMovedBytes = as.WeekMovedBytes
		}
	}
	// The week window (contracts §23.3.4) and the first-data window
	// (§25.6.3); a box playing M7 has neither.
	if !d.cfg.M7Wire {
		rep.WeekWindowS = int64(d.timing.HoldBurstWeekWindow / time.Second)
		rep.FirstDataAt = timePtr(h.FirstDataAt)
		rep.ChangesAtOnce = h.ChangesAtOnce(d.areaKnownEmpty(p.ID))
	} else {
		rep.WeekMovedBytes = 0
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
		WeekMovedBytes:   r.WeekMovedBytes,
		WeekWindowS:      r.WeekWindowS,
		FirstDataAt:      deref(r.FirstDataAt),
		ChangesAtOnce:    r.ChangesAtOnce,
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
		add(localapi.SideTheirData, localapi.WarnHoldFrozen, fmt.Sprintf("%s's data on this server is %s: nothing held is deleted.", name, frozenMsg(v.Here, name, "you")))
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
		add(localapi.SideMyData, localapi.WarnHoldFrozen, fmt.Sprintf("Your data on %s's server is %s: nothing held there is deleted.", name, frozenMsg(v.There, "you", name)))
	}
	if v.There.WaitingApproval {
		add(localapi.SideMyData, localapi.WarnHoldWaitingApproval, fmt.Sprintf("%d files (%s) you deleted on %s's server are held until %s approves.",
			v.There.HeldFiles, localapi.FormatQuota(uint64(v.There.HeldBytes)), name, name))
	}
	if p := v.There.OwnerSetting.Pending; p != nil {
		add(localapi.SideMyData, localapi.WarnHoldPendingChange, fmt.Sprintf("Your shorter delete hold (%s) takes effect on %s's server %s.", describeAPIHold(p.Value), name, pendingWhen(p)))
	}
	if v.PushError != "" {
		add(localapi.SideMyData, localapi.WarnHoldPushFailed, fmt.Sprintf("Could not send your delete hold settings to %s's server: %s", name, v.PushError))
	}
	return out
}

func describeAPIHold(v localapi.HoldValue) string {
	return describeHold(state.HoldValue{Days: v.Days, UntilApproved: v.UntilApproved})
}

func pendingWhen(p *localapi.HoldPending) string {
	if p.EffectiveAt == nil {
		return "at the next approval on the storing server"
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

// burstCounts is one repository's (or the area's) burst inputs: what
// moved into the hold within the 24-hour window (bytes, snapshot files,
// key files), what is served now (bytes, snapshot files), and what moved
// within the week window (bytes; weekKnown false when the storer does not
// report it, an M7 storer). repo: one repository (the snapshot count
// applies to repositories only).
type burstCounts struct {
	movedB, servedB, movedS, servedS, movedK int64
	weekB                                    int64
	weekKnown, repo                          bool
}

// Burst criteria, in the order their messages are chosen (contracts
// §23.3.2).
type burstCriterion int

const (
	burstNone burstCriterion = iota
	burstKeys
	burstPct24
	burstBytes24
	burstSnaps24
	burstPct7
)

// burstWhich evaluates the burst condition (contracts §21.7, §23.3.2) and
// returns the first criterion that holds, or burstNone:
//
//   - keys: any key file moved while any burst setting is above 0 (keys
//     are tiny, so they never count in the percentages, yet without them
//     the repository cannot be decrypted; bwf itself never deletes a key);
//   - pct24: more than p % of the bytes (at least holdBurstMinBytes) or of
//     the snapshot files (at least holdBurstMinSnapshots) within 24 h;
//   - bytes24: at least B bytes within 24 h;
//   - snaps24: at least S snapshot files within 24 h (repositories only);
//   - pct7: more than w % of the bytes (at least holdBurstMinBytes)
//     within the week window, bytes only.
//
// Every setting 0 turns all of it off.
func burstWhich(cfg state.AlertSettings, c burstCounts) burstCriterion {
	p, B, S, w := int64(cfg.HoldBurstPercent), cfg.HoldBurstBytes, cfg.HoldBurstSnapshots, int64(cfg.HoldBurstWeekPercent)
	switch {
	case !cfg.BurstOff() && c.movedK > 0:
		return burstKeys
	case p > 0 && ((c.movedB >= holdBurstMinBytes && c.movedB*100 > p*(c.servedB+c.movedB)) ||
		(c.movedS >= holdBurstMinSnapshots && c.movedS*100 > p*(c.servedS+c.movedS))):
		return burstPct24
	case B > 0 && c.movedB >= B:
		return burstBytes24
	case S > 0 && c.repo && c.movedS >= S:
		return burstSnaps24
	case w > 0 && c.weekKnown && c.weekB >= holdBurstMinBytes && c.weekB*100 > w*(c.servedB+c.weekB):
		return burstPct7
	}
	return burstNone
}

// burstOn reports whether any burst criterion holds.
func burstOn(cfg state.AlertSettings, c burstCounts) bool { return burstWhich(cfg, c) != burstNone }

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

// formatSize shows a size setting: whole GiB or MiB as such (the setting's
// own unit, "10 GiB"), otherwise in decimal units.
func formatSize(n int64) string {
	switch {
	case n > 0 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n > 0 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return localapi.FormatQuota(uint64(max(n, 0)))
}

// burstWhat is the first sentence of a burst message (contracts §23.3.2):
// who deleted what, by the criterion that holds. subject is "NAME's box
// deleted" or "WHAT lost"; what names the repository ("backup set
// 0d3c5e7a", "its data"); where is " on this box" or "".
func burstWhat(cfg state.AlertSettings, crit burstCriterion, c burstCounts, subject, what, where, window, week string) string {
	switch crit {
	case burstBytes24:
		return fmt.Sprintf("%s %s of %s%s within %s (the alert amount is %s).", subject, localapi.FormatQuota(uint64(c.movedB)), what, where, window, formatSize(cfg.HoldBurstBytes))
	case burstSnaps24:
		return fmt.Sprintf("%s %d snapshot files of %s%s within %s (the alert count is %d).", subject, c.movedS, what, where, window, cfg.HoldBurstSnapshots)
	case burstPct7:
		return fmt.Sprintf("%s %d %% of %s%s within %s (%s).", subject, burstPercent(c.weekB, c.servedB), what, where, week, localapi.FormatQuota(uint64(c.weekB)))
	}
	// keys and pct24: the M7 text.
	return fmt.Sprintf("%s %d %% of %s%s within %s (%s, %d snapshots).%s", subject, burstPercent(c.movedB, c.servedB), what, where, window,
		localapi.FormatQuota(uint64(c.movedB)), c.movedS, keysNote(c.movedK))
}

// theirBurstObservations: the partner's data here, per repository and for
// the whole area.
func (d *Daemon) theirBurstObservations(cfg state.AlertSettings, p state.Pairing, area *storage.AreaStatus, now time.Time) []alert.Observation {
	var out []alert.Observation
	name := p.PartnerDisplayName
	window := humanDuration(d.timing.HoldBurstWindow)
	week := humanDuration(d.timing.HoldBurstWeekWindow)
	rule := d.holdRule(p, now)
	until := "until you approve"
	if !rule.UntilApproved {
		until = "until " + now.Add(rule.Hold).Local().Format("2006-01-02") + " at the earliest"
	}
	tail := fmt.Sprintf(" The files are held %s. If %s did not mean this, freeze the data: bwf freeze %s --here.", until, name, name)
	total := burstCounts{weekKnown: true}
	for _, rs := range area.Repositories {
		c := burstCounts{movedB: rs.MovedBytes, servedB: int64(rs.UsedBytes), movedS: rs.MovedSnapshots, servedS: rs.SnapshotFiles,
			movedK: rs.MovedKeys, weekB: rs.WeekMovedBytes, weekKnown: true, repo: true}
		total.movedB, total.servedB, total.movedS = total.movedB+c.movedB, total.servedB+c.servedB, total.movedS+c.movedS
		total.servedS, total.movedK, total.weekB = total.servedS+c.servedS, total.movedK+c.movedK, total.weekB+c.weekB
		what := "repository"
		if rs.ID != defaultRepo {
			what = "backup set " + shortID(rs.ID)
		}
		crit := burstWhich(cfg, c)
		o := alert.Observation{Key: alert.Key{Condition: alert.HoldBurstTheirData, Repository: rs.ID}, Reading: reading(crit != burstNone)}
		if crit != burstNone {
			o.Message = burstWhat(cfg, crit, c, name+"'s server deleted", what, " on this server", window, week) + tail
		}
		out = append(out, o)
	}
	crit := burstWhich(cfg, total)
	o := alert.Observation{Key: alert.Key{Condition: alert.HoldBurstTheirData}, Reading: reading(crit != burstNone)}
	if crit != burstNone {
		o.Message = burstWhat(cfg, crit, total, name+"'s server deleted", "its data", " on this server", window, week) + tail
	}
	return append(out, o)
}

// myBurstObservations: our data on the partner's box, from its report,
// with this box's own settings; unknown without hold in the report. The
// week criterion needs the report's week_window_s (not from an M7 storer,
// contracts §23.3.5).
func myBurstObservations(cfg state.AlertSettings, st *state.State, p state.Pairing, report *control.StatusResponse, known []string) []alert.Observation {
	if report.Hold == nil {
		return nil // unknown: no reading changes anything
	}
	var out []alert.Observation
	name := p.PartnerDisplayName
	window := humanDuration(time.Duration(report.Hold.WindowS) * time.Second)
	weekKnown := report.Hold.WeekWindowS > 0
	week := humanDuration(time.Duration(report.Hold.WeekWindowS) * time.Second)
	tail := fmt.Sprintf(" %s's server holds the files. If you did not mean this, freeze it: bwf freeze %s --there.", name, name)
	total := burstCounts{weekKnown: weekKnown}
	for _, r := range report.Repositories {
		c := burstCounts{movedB: r.MovedBytes, servedB: int64(r.UsedBytes), movedS: r.MovedSnapshots, servedS: r.SnapshotFiles,
			movedK: r.MovedKeys, weekB: r.WeekMovedBytes, weekKnown: weekKnown, repo: true}
		total.movedB, total.servedB, total.movedS = total.movedB+c.movedB, total.servedB+c.servedB, total.movedS+c.movedS
		total.servedS, total.movedK, total.weekB = total.servedS+c.servedS, total.movedK+c.movedK, total.weekB+c.weekB
		if !slices.Contains(known, r.ID) {
			continue
		}
		what := "your repository"
		if b, ok := st.BackupSet(r.ID); ok {
			what = fmt.Sprintf("your backup set %q", b.Label)
		}
		crit := burstWhich(cfg, c)
		o := alert.Observation{Key: alert.Key{Condition: alert.HoldBurstMyData, Repository: r.ID}, Reading: reading(crit != burstNone)}
		switch crit {
		case burstNone:
		case burstKeys, burstPct24:
			o.Message = fmt.Sprintf("%s lost %d %% of its copy on %s's server within %s (%s, %d snapshots, %d key files);%s",
				what, burstPercent(c.movedB, c.servedB), name, window, localapi.FormatQuota(uint64(c.movedB)), c.movedS, c.movedK, tail)
		default:
			o.Message = burstWhat(cfg, crit, c, name+"'s server deleted", what, " there", window, week) + tail
		}
		out = append(out, o)
	}
	crit := burstWhich(cfg, total)
	o := alert.Observation{Key: alert.Key{Condition: alert.HoldBurstMyData}, Reading: reading(crit != burstNone)}
	switch crit {
	case burstNone:
	case burstKeys, burstPct24:
		o.Message = fmt.Sprintf("Your data on %s's server lost %d %% within %s (%s, %d snapshots, %d key files);%s",
			name, burstPercent(total.movedB, total.servedB), window, localapi.FormatQuota(uint64(total.movedB)), total.movedS, total.movedK, tail)
	default:
		o.Message = burstWhat(cfg, crit, total, name+"'s server deleted", "your data", " there", window, week) + tail
	}
	return append(out, o)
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
		o.Message = fmt.Sprintf("%s's server asks to shorten the delete hold for its data here from %s to %s; this takes effect %s.",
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
