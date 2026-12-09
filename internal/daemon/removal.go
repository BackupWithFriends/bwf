package daemon

// Removals of a friend's data by this box's owner, and the notices that
// tell the friend (contracts §23.2): the removal records (storer side),
// their push (POST /v1/removal) and the status report fallback, the
// friend's handling of a notice, and its dismissal.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwf/bwf/internal/alert"
	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// MaxRemovalNoticesPerDay is how many new removal ids a friend accepts per
// pairing per HoldDay (contracts §23.2.5 "Rate bound").
const MaxRemovalNoticesPerDay = 4

// removalState is the friend side's rate bound, in memory.
type removalState struct {
	mu sync.Mutex
	// accepted: per pairing, when the ids accepted in this run were
	// learned (only the last HoldDay matters).
	accepted map[string][]time.Time
}

func newRemovalState() removalState {
	return removalState{accepted: map[string][]time.Time{}}
}

// ---- Storer side: records

// overrodeOf lists what a removal of pairing p's data goes past (contracts
// §23.2.5), from the flags in the state being written: either freeze;
// hold when removed files were not yet due under the effective hold (for a
// held purge in days mode, always; an area with held files); grace for an
// area deleted before its delete_at.
func overrodeOf(p state.Pairing, now time.Time, hold, grace bool) []string {
	var out []string
	if !p.Hold.FrozenByPartnerAt.IsZero() {
		out = append(out, state.OverrodeOwnerFreeze)
	}
	if !p.Hold.FrozenHereAt.IsZero() {
		out = append(out, state.OverrodeStorerFreeze)
	}
	if hold {
		out = append(out, state.OverrodeHold)
	}
	if grace {
		out = append(out, state.OverrodeGrace)
	}
	return state.NormalizeOverrode(out)
}

// addRemoval appends a removal record to pairing p in the state being
// written. A box playing M7 (Config.M7Wire) writes none: M7 had no
// records, and a record nobody pushes would hold the ended pairing up.
func (d *Daemon) addRemoval(p *state.Pairing, r state.Removal) {
	if d.cfg.M7Wire {
		return
	}
	added, dropped := p.AddRemoval(r)
	if dropped != nil {
		d.log.Warn("a removal record was dropped before the friend was told", "partner", p.PartnerDisplayName, "id", dropped.ID)
	}
	d.log.Info("removal recorded", "partner", p.PartnerDisplayName, "id", added.ID, "kind", added.Kind, "files", added.Files, "bytes", added.Bytes)
}

// removalNotices is the status report's removals for pairing p (newest
// last); nil plays M7.
func (d *Daemon) removalNotices(p state.Pairing) []control.RemovalNotice {
	if d.cfg.M7Wire || len(p.Removals) == 0 {
		return nil
	}
	out := make([]control.RemovalNotice, 0, len(p.Removals))
	for _, r := range p.Removals {
		out = append(out, noticeOf(r))
	}
	return out
}

func noticeOf(r state.Removal) control.RemovalNotice {
	return control.RemovalNotice{ID: r.ID, At: r.At, Kind: r.Kind, Files: r.Files, Bytes: r.Bytes,
		Overrode: slices.Clone(r.Overrode), PairingEnded: r.PairingEnded}
}

// expireRemovals drops the records RemovalKeepDays old (lifecyclePass).
func (d *Daemon) expireRemovals(now time.Time) {
	err := d.store.Update(func(s *state.State) error {
		changed := false
		for i := range s.Pairings {
			changed = s.Pairings[i].ExpireRemovals(now, d.timing.HoldDay) || changed
		}
		if !changed {
			return errNoChange
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		d.log.Warn("could not drop old removal records", "err", err)
	}
}

// kickRemovals wakes pairing id's removal push.
func (d *Daemon) kickRemovals(id string) {
	if m := d.managerFor(id); m != nil {
		m.kickRemoval()
	}
}

// ---- Storer side: the push (contracts §23.2.5)

// kickRemoval asks the manager to push its undelivered removals now.
func (m *manager) kickRemoval() {
	select {
	case m.rmKick <- struct{}{}:
	default:
	}
}

// removalLoop pushes undelivered removal records: at once on a kick (a
// new record, every connect), after a failure every UnpairRetry doubling
// up to StatusPoll, and otherwise every StatusPoll.
func (m *manager) removalLoop(ctx context.Context) {
	t := m.d.timing
	backoff := t.UnpairRetry
	for {
		failed := m.pushRemovals(ctx) != nil
		next := t.StatusPoll
		if failed {
			next = backoff
			backoff = min(2*backoff, t.StatusPoll)
		} else {
			backoff = t.UnpairRetry
		}
		timer := time.NewTimer(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-m.rmKick:
			timer.Stop()
		}
	}
}

// pushRemovals sends the undelivered records, oldest first, stopping at
// the first failure (so a higher id never arrives before a lower one). A
// partner too old to be told (404, 405, 501) marks the record
// "unsupported", and the next one is tried.
func (m *manager) pushRemovals(ctx context.Context) error {
	d := m.d
	if d.cfg.M7Wire || !m.connected() {
		return nil
	}
	p, ok := d.store.Get().Pairing(m.id)
	if !ok || !p.BlockedAt.IsZero() {
		return nil
	}
	m.mu.Lock()
	version := m.controlVersion
	m.mu.Unlock()
	for _, r := range p.Removals {
		if !r.Undelivered() {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, statusFetchTimeout)
		err := d.control.Removal(cctx, m.addr, version, noticeOf(r))
		cancel()
		switch {
		case err == nil:
			m.removalDelivered(r.ID, "")
		case control.RemovalUnsupported(err):
			m.removalDelivered(r.ID, state.RemovalNotifyUnsupported)
		default:
			d.log.Debug("could not tell the friend about a removal; will retry", "partner", p.PartnerDisplayName, "id", r.ID, "err", err)
			return err
		}
	}
	return nil
}

// removalDelivered records the push's answer for record id: notified_at
// (notify "") or notify "unsupported".
func (m *manager) removalDelivered(id int64, notify string) {
	d := m.d
	now := d.now().UTC()
	var name string
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(m.id)
		if !ok {
			return errNoChange
		}
		name = q.PartnerDisplayName
		for i := range q.Removals {
			r := &q.Removals[i]
			if r.ID != id || !r.Undelivered() {
				continue
			}
			if notify == "" {
				r.NotifiedAt = now
			} else {
				r.Notify = notify
			}
			return nil
		}
		return errNoChange
	})
	if errors.Is(err, errNoChange) {
		return
	}
	if err != nil {
		d.log.Warn("could not record a removal notice's delivery", "err", err)
		return
	}
	if notify == "" {
		d.event(evHold, m.id, name, "%s's server was told that you removed its data on this server.", name)
	} else {
		d.event(evHold, m.id, name, "%s's bwf cannot be told (older version) that you removed its data on this server; tell %s yourself.", name, name)
	}
}

// ---- Friend side (contracts §23.2.5 "On the friend")

// controlRemovalFunc is control.ServerConfig.Removal: nil plays M7.
func (d *Daemon) controlRemovalFunc() func(string, control.RemovalNotice) error {
	if d.cfg.M7Wire {
		return nil
	}
	return func(pid string, n control.RemovalNotice) error {
		if d.cfg.hooks.refuseRemovalPush {
			return errors.New("test hook: removal push refused")
		}
		return d.receiveRemoval(pid, n)
	}
}

// receiveRemoval records a removal notice from the partner of pairing pid
// (its push, or an entry of its report). A notice whose id is not above
// the last one learned changes nothing. Otherwise one write records it as
// partner_removal and queues one notice per configured destination; the
// event follows. Nothing else changes: a notice never enters a rule. At
// most MaxRemovalNoticesPerDay new ids per pairing per HoldDay are
// accepted (ErrTooMany beyond it).
func (d *Daemon) receiveRemoval(pid string, n control.RemovalNotice) error {
	if n.ID < 1 || n.ID > control.MaxRemovalID || !state.ValidRemovalKind(n.Kind) || n.Files < 0 || n.Bytes < 0 {
		return nil // validated by the control package; a later kind is ignored
	}
	p, ok := d.store.Get().Pairing(pid)
	if !ok {
		return nil
	}
	if r := p.PartnerRemoval; r != nil && r.ID >= n.ID {
		return nil // already learned (idempotent)
	}
	now := d.now().UTC()
	if !d.takeRemovalSlot(pid, now) {
		return control.ErrTooMany
	}
	var (
		name, msg string
		learned   bool
	)
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(pid)
		if !ok {
			return errNoChange
		}
		if r := q.PartnerRemoval; r != nil && r.ID >= n.ID {
			return errNoChange
		}
		q.PartnerRemoval = &state.PartnerRemoval{
			ID: n.ID, At: n.At.UTC(), LearnedAt: now, Kind: n.Kind, Files: n.Files, Bytes: n.Bytes,
			Overrode: state.NormalizeOverrode(n.Overrode), PairingEnded: n.PairingEnded,
		}
		name = partnerName(*q)
		msg = removalMessage(name, *q.PartnerRemoval)
		if dests := configuredDests(s.Settings.Alerts); len(dests) > 0 {
			id, err := state.NewID()
			if err != nil {
				return err
			}
			s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
				ID: id, PartnerID: q.ID, Partner: q.PartnerDisplayName,
				Condition: alert.RemovedMyData, State: state.AlertNoticeState,
				Since: now, Time: now, Message: msg, Pending: dests,
			})
			if len(s.AlertOutbox) > state.MaxAlertOutbox {
				var dropped int
				if s.AlertOutbox, dropped = trimOutbox(s.AlertOutbox, state.MaxAlertOutbox); dropped > 0 {
					d.alerts.dropped.Add(int64(dropped))
				}
			}
		}
		learned = true
		return nil
	})
	if errors.Is(err, errNoChange) {
		d.giveBackRemovalSlot(pid, now)
		return nil
	}
	if err != nil {
		d.giveBackRemovalSlot(pid, now)
		return err
	}
	if learned {
		kind := evHold
		if n.Kind == state.RemovalArea {
			kind = evUnpair
		}
		d.event(kind, pid, name, "%s", msg)
		d.event(evAlert, pid, name, "Notice (%s): %s", alert.RemovedMyData, msg)
		d.log.Info("the friend removed this server's data there", "partner", name, "id", n.ID, "kind", n.Kind, "files", n.Files, "bytes", n.Bytes)
		d.wakeDelivery()
	}
	return nil
}

// takeRemovalSlot counts a new id against the rate bound; false when the
// pairing used its MaxRemovalNoticesPerDay in the last HoldDay.
func (d *Daemon) takeRemovalSlot(pid string, now time.Time) bool {
	d.removals.mu.Lock()
	defer d.removals.mu.Unlock()
	recent := slices.DeleteFunc(d.removals.accepted[pid], func(t time.Time) bool { return now.Sub(t) >= d.timing.HoldDay })
	if len(recent) >= MaxRemovalNoticesPerDay {
		d.removals.accepted[pid] = recent
		return false
	}
	d.removals.accepted[pid] = append(recent, now)
	return true
}

// giveBackRemovalSlot undoes takeRemovalSlot for a notice not recorded.
func (d *Daemon) giveBackRemovalSlot(pid string, at time.Time) {
	d.removals.mu.Lock()
	defer d.removals.mu.Unlock()
	if i := slices.Index(d.removals.accepted[pid], at); i >= 0 {
		d.removals.accepted[pid] = slices.Delete(d.removals.accepted[pid], i, i+1)
	}
}

// forgetRemovalSlots drops pairing pid's rate bound counts (a confirmed
// replace: the new box's notices start again).
func (d *Daemon) forgetRemovalSlots(pid string) {
	d.removals.mu.Lock()
	defer d.removals.mu.Unlock()
	delete(d.removals.accepted, pid)
}

// removalMessage words a partner removal on this box (contracts §23.2.5
// step 4): the partner sends no text, only the fields. name is this box's
// name for the partner.
func removalMessage(name string, r state.PartnerRemoval) string {
	size := localapi.FormatQuota(uint64(max(r.Bytes, 0)))
	var why []string
	ownerFrozen := slices.Contains(r.Overrode, state.OverrodeOwnerFreeze)
	storerFrozen := slices.Contains(r.Overrode, state.OverrodeStorerFreeze)
	switch {
	case ownerFrozen && storerFrozen:
		why = append(why, fmt.Sprintf("although you and %s had frozen it", name))
	case ownerFrozen:
		why = append(why, "although you had frozen it")
	case storerFrozen:
		why = append(why, fmt.Sprintf("although %s had frozen it", name))
	}
	if r.Kind == state.RemovalHeld {
		if slices.Contains(r.Overrode, state.OverrodeHold) {
			why = append(why, "before the hold ended")
		}
		tail := ""
		if len(why) > 0 {
			tail = ", " + strings.Join(why, " and ")
		}
		return fmt.Sprintf("%s removed %d files (%s) of your data that %s's server was holding after your server deleted them%s. They cannot be put back.",
			name, r.Files, size, name, tail)
	}
	if slices.Contains(r.Overrode, state.OverrodeGrace) {
		why = append(why, "before the grace period ended")
	}
	tail := ""
	if len(why) > 0 {
		tail = ", " + strings.Join(why, " and ")
	}
	return fmt.Sprintf("%s removed all of your data from %s's server (%s) on %s%s; the pairing has ended: your backup sets no longer have a copy there.",
		name, name, size, fmtDate(r.At), tail)
}

// afterReportRemovals acts on the follow-up parts of a new partner report
// (statusLoop): the partner's max_sets is persisted when it changed
// (contracts §23.5.4), and each removal not learned yet is received
// (§23.2.5 "Fallback"); entries beyond the rate bound wait for the next
// report.
func (m *manager) afterReportRemovals() {
	d := m.d
	report, _, _ := m.reportSnapshot()
	if report == nil {
		return
	}
	if !d.cfg.M7Wire {
		ms := min(max(report.MaxSets, 0), state.MaxSetsPerFriendCeiling)
		err := d.store.Update(func(s *state.State) error {
			q, ok := s.Pairing(m.id)
			if !ok || q.PartnerMaxSets == ms {
				return errNoChange
			}
			q.PartnerMaxSets = ms
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			d.log.Warn("could not record the friend's set limit", "partner", m.partnerName(), "err", err)
		}
		for _, n := range report.Removals {
			if err := d.receiveRemoval(m.id, n); err != nil {
				break // the rate bound: the next report carries the rest
			}
		}
	}
}

// ---- Friend side: dismissing (POST /v1/partners/{ref}/removal/dismiss)

func (d *Daemon) handleDismissRemoval(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req struct{}
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	now := d.now().UTC()
	err = d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(p.ID)
		if !ok {
			return notFound("the friend was removed")
		}
		if q.PartnerRemoval == nil {
			return notFound(fmt.Sprintf("%s has not removed any of your data", partnerName(*q)))
		}
		if !q.PartnerRemoval.DismissedAt.IsZero() {
			return errNoChange
		}
		q.PartnerRemoval.DismissedAt = now
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return nil, err
	}
	return d.partnerAfter(p.ID)
}

// ---- Views and warnings (contracts §23.9.1, §23.12)

// removalInfo fills the removal fields and warnings of a partner's view.
func (d *Daemon) removalInfo(p state.Pairing, info *localapi.Partner, now time.Time) {
	info.Removals = []localapi.RemovalView{}
	name := partnerName(p)
	notTold, unsupported := false, false
	for _, r := range p.Removals {
		v := localapi.RemovalView{ID: r.ID, At: r.At, Kind: r.Kind, Files: r.Files, Bytes: r.Bytes,
			Overrode: append([]string{}, r.Overrode...), PairingEnded: r.PairingEnded, Notified: localapi.RemovalNotifiedPending}
		switch {
		case !r.NotifiedAt.IsZero():
			v.Notified = localapi.RemovalNotifiedYes
		case r.Notify == state.RemovalNotifyUnsupported:
			v.Notified = localapi.RemovalNotifiedUnsupported
			unsupported = true
		default:
			notTold = true
		}
		info.Removals = append(info.Removals, v)
	}
	if notTold {
		msg := fmt.Sprintf("%s has not been told yet that you removed %s's data on this server; bwf keeps trying.", name, name)
		switch {
		case !p.BlockedAt.IsZero():
			// pushRemovals skips a blocked pairing, and a blocked box
			// cannot fetch the report.
			msg = fmt.Sprintf("%s has not been told yet that you removed %s's data on this server, and cannot be while %s's server is blocked: unblock it, or tell %s yourself.", name, name, name, name)
		case p.Unpair != nil && !p.Unpair.DeletedAt.IsZero():
			// The record goes with the ended pairing's record.
			msg = fmt.Sprintf("%s has not been told yet that you removed %s's data on this server; bwf keeps trying until %s, when this ended pairing is removed. Tell %s yourself if %s's server does not come back by then.",
				name, name, fmtDate(p.Unpair.DeletedAt.Add(lingerDays*d.timing.HoldDay)), name, name)
		}
		info.Warnings = append(info.Warnings, localapi.Warning{Code: localapi.WarnRemovalNotTold, Side: localapi.SideTheirData, Message: msg})
	}
	if unsupported {
		info.Warnings = append(info.Warnings, localapi.Warning{Code: localapi.WarnRemovalUnsupported, Side: localapi.SideTheirData,
			Message: fmt.Sprintf("%s's bwf cannot be told (older version) that you removed %s's data on this server; tell %s yourself.", name, name, name)})
	}
	if r := p.PartnerRemoval; r != nil {
		msg := removalMessage(name, *r)
		info.RemovedByPartner = &localapi.PartnerRemovalView{ID: r.ID, Kind: r.Kind, Files: r.Files, Bytes: r.Bytes,
			Overrode: append([]string{}, r.Overrode...), PairingEnded: r.PairingEnded, At: r.At, LearnedAt: r.LearnedAt,
			DismissedAt: r.DismissedAt, Message: msg}
		keep := time.Duration(state.RemovalKeepDays) * d.timing.HoldDay
		if r.DismissedAt.IsZero() && now.Sub(r.LearnedAt) < keep {
			info.Warnings = append(info.Warnings, localapi.Warning{Code: localapi.WarnRemovedByPartner, Side: localapi.SideMyData,
				Message: msg + " Dismiss: bwf friend " + name + " dismiss-removal."})
		}
	}
}

// ---- Held purge results (contracts §23.2.2)

// recordHeldRemoval appends the record of a held purge (step 6) when it
// removed something, with overrode from the flags the approving write
// saw.
func (d *Daemon) recordHeldRemoval(pid string, pr storage.PurgeResult, overrode []string) {
	if pr.Purged <= 0 {
		return
	}
	now := d.now().UTC()
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(pid)
		if !ok {
			return errNoChange
		}
		d.addRemoval(q, state.Removal{At: now, Kind: state.RemovalHeld, Files: pr.Purged, Bytes: pr.PurgedBytes,
			Overrode: overrode, PairingEnded: q.Unpair != nil})
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		// A known gap (contracts §23.17): the friend is not told.
		d.log.Warn("could not record a removal; the friend will not be told", "err", err)
		return
	}
	d.kickRemovals(pid)
}

// overrodeText is the ", although NAME had frozen it" part of a storer's
// message or event.
func overrodeText(name string, overrode []string) string {
	o, s := slices.Contains(overrode, state.OverrodeOwnerFreeze), slices.Contains(overrode, state.OverrodeStorerFreeze)
	switch {
	case o && s:
		return fmt.Sprintf(", although %s and you had frozen it", name)
	case o:
		return fmt.Sprintf(", although %s had frozen it", name)
	case s:
		return ", although you had frozen it"
	}
	return ""
}

// frozenOverrideConflict is the 409 of a removal while frozen without
// override_freeze (contracts §23.2.2 step 2): it names the way out.
// verb is the CLI command that deletes ("bwf hold Bob approve").
func frozenOverrideConflict(p state.Pairing, verb string) error {
	name := partnerName(p)
	h := p.Hold
	var parts []string
	if !h.FrozenByPartnerAt.IsZero() {
		parts = append(parts, fmt.Sprintf("%s froze its data on this server (since %s). You can still delete it: %s --override-freeze. %s's server will be told.",
			name, fmtDate(h.FrozenByPartnerAt), verb, name))
	}
	if !h.FrozenHereAt.IsZero() {
		parts = append(parts, fmt.Sprintf("You froze %s's data on this server (since %s); unfreeze it, or delete anyway with --override-freeze.",
			name, fmtDate(h.FrozenHereAt)))
	}
	return conflict(strings.Join(parts, " "))
}
