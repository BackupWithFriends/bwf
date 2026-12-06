package daemon

// The delete hold: the owner's push of its wishes, and the local API
// (contracts §21.3.4, §21.10.2).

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

// controlHoldFunc and controlPutBackFunc are the control server's hold
// handlers; nil (404 unknown_api) for a box playing an older version.
func (d *Daemon) controlHoldFunc() func(string, control.HoldRequest) (control.HoldReport, error) {
	if d.cfg.HoldUnsupported {
		return nil
	}
	return d.controlHold
}

func (d *Daemon) controlPutBackFunc() func(context.Context, string, []string) (control.PutBackResult, error) {
	if d.cfg.HoldUnsupported {
		return nil
	}
	return d.controlPutBack
}

// ---- The owner's push

// kickHoldPush asks the manager's push loop to check now.
func (m *manager) kickHoldPush() {
	select {
	case m.holdKick <- struct{}{}:
	default:
	}
}

// kickHoldPushes kicks every manager's push loop (a setting took effect).
func (d *Daemon) kickHoldPushes() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.managers {
		m.kickHoldPush()
	}
}

// holdPushError returns the last push error ("" when the last succeeded).
func (m *manager) holdPushError() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.holdPushErr
}

// holdPushLoop sends POST /v1/hold with this box's wishes (the target of
// its own setting and its freeze_there wish) when the partner's report
// differs from them, after a change by the user, and with the first
// report after a connect. A failure is retried after HoldPushRetry,
// doubling up to StatusPoll. A partner without hold is never called.
func (m *manager) holdPushLoop(ctx context.Context) {
	t := m.d.timing
	retry := time.Duration(0)
	for {
		var timer <-chan time.Time
		if retry > 0 {
			timer = time.After(retry)
		}
		select {
		case <-ctx.Done():
			return
		case <-m.holdKick:
		case <-timer:
			m.mu.Lock()
			m.holdForce = true
			m.mu.Unlock()
		}
		err, tried := m.pushHold(ctx)
		switch {
		case !tried:
		case err != nil:
			retry = max(t.HoldPushRetry, min(2*retry, t.StatusPoll))
		default:
			retry = 0
		}
	}
}

// pushHold pushes if needed; tried reports whether a call was made.
func (m *manager) pushHold(ctx context.Context) (err error, tried bool) {
	if !m.connected() {
		return nil, false
	}
	report, _, _ := m.reportSnapshot()
	if report == nil || report.Hold == nil {
		return nil, false
	}
	p, ok := m.d.store.Get().Pairing(m.id)
	if !ok {
		return nil, false
	}
	// A replacement box first adopts the wishes its predecessor sent
	// (contracts §22.5.6, adoptHold): it pushes nothing before.
	if p.Kind == state.KindReplace && p.HoldAdoptedAt.IsZero() {
		return nil, false
	}
	want := ctlHoldValue(p.Hold.Mine.Target())
	freeze := !p.Hold.FreezeThereAt.IsZero()
	rh := report.Hold
	m.mu.Lock()
	force := m.holdForce
	version := m.controlVersion
	m.mu.Unlock()
	if !force && rh.Owner.Known && ctlTarget(rh.Owner) == want && rh.FrozenByOwner == freeze {
		return nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, statusFetchTimeout)
	defer cancel()
	rep, err := m.d.control.Hold(cctx, m.addr, version, control.HoldRequest{Setting: &want, Freeze: &freeze})
	if ctx.Err() != nil {
		return ctx.Err(), true
	}
	m.mu.Lock()
	if err != nil {
		m.holdPushErr = err.Error()
		m.mu.Unlock()
		m.d.log.Warn("could not send the delete hold settings to the partner", "partner", p.PartnerDisplayName, "err", err)
		return err, true
	}
	m.holdPushErr, m.holdForce = "", false
	if m.report != nil {
		r := *m.report
		r.Hold = &rep
		m.report = &r
	}
	m.mu.Unlock()
	m.d.wakeAlertCheck()
	return nil, true
}

// ---- Local API

// handleHoldList is GET /v1/hold.
func (d *Daemon) handleHoldList(_ http.ResponseWriter, _ *http.Request) (any, error) {
	st := d.store.Get()
	out := localapi.HoldList{Partners: []localapi.HoldPartner{}}
	for _, p := range st.Pairings {
		out.Partners = append(out.Partners, localapi.HoldPartner{PartnerID: p.ID, Partner: p.PartnerDisplayName, Hold: d.holdViewOf(p)})
	}
	return out, nil
}

// holdViewOf is holdView with the manager's report and push error.
func (d *Daemon) holdViewOf(p state.Pairing) localapi.HoldView {
	var report *control.StatusResponse
	pushErr := ""
	if m := d.managerFor(p.ID); m != nil {
		report, _, _ = m.reportSnapshot()
		pushErr = m.holdPushError()
	}
	return d.holdView(p, report, pushErr)
}

// partnerAfter returns the pairing ref names after a change.
func (d *Daemon) pairingByID(id string) (state.Pairing, error) {
	p, ok := d.store.Get().Pairing(id)
	if !ok {
		return state.Pairing{}, notFound("the partner was removed")
	}
	return *p, nil
}

// handleSetHold is PUT /v1/partners/{ref}/hold: change(mine, v, now).
func (d *Daemon) handleSetHold(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req localapi.HoldValue
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	v := state.HoldValue{Days: req.Days, UntilApproved: req.UntilApproved}
	if !v.Valid() {
		return nil, badRequest(fmt.Sprintf("a hold is a number of days from %d to %d, or until_approved", state.MinHoldDays, state.MaxHoldDays))
	}
	now := d.now()
	var msg string
	err = d.store.Update(func(s *state.State) error {
		sp, ok := s.Pairing(p.ID)
		if !ok {
			return notFound("the partner was removed")
		}
		h := &sp.Hold
		before := h.Mine.Value
		if !h.Mine.Change(v, now, h.ApprovedThrough, d.timing.HoldDay) {
			return errNoChange
		}
		if h.Mine.Pending != nil {
			when := "at your next approval"
			if !h.Mine.Pending.EffectiveAt.IsZero() {
				when = "on " + h.Mine.Pending.EffectiveAt.Local().Format("2006-01-02 15:04")
			}
			msg = fmt.Sprintf("Your delete hold for %s changes from %s to %s %s (here; %s's box applies its own delay).", sp.PartnerDisplayName, describeHold(before), describeHold(v), when, sp.PartnerDisplayName)
		} else {
			msg = fmt.Sprintf("Your delete hold for %s is %s now.", sp.PartnerDisplayName, describeHold(h.Mine.Value))
		}
		return nil
	})
	if err != nil && err != errNoChange {
		return nil, err
	}
	if msg != "" {
		d.event(evHold, p.ID, p.PartnerDisplayName, "%s", msg)
		d.kickHold()
		d.wakeAlertCheck()
		if m := d.managerFor(p.ID); m != nil {
			m.mu.Lock()
			m.holdForce = true
			m.mu.Unlock()
			m.kickHoldPush()
		}
	}
	np, err := d.pairingByID(p.ID)
	if err != nil {
		return nil, err
	}
	return d.holdViewOf(np), nil
}

// frozenConflict is the 409 of an approval while frozen.
func frozenConflict(p state.Pairing) error {
	h := p.Hold
	by := "by you"
	switch {
	case !h.FrozenHereAt.IsZero() && !h.FrozenByPartnerAt.IsZero():
		by = "by you and by " + p.PartnerDisplayName
	case !h.FrozenByPartnerAt.IsZero():
		by = "by " + p.PartnerDisplayName
	}
	return conflict(fmt.Sprintf("%s's data on this box is frozen (%s); unfreeze it first.", p.PartnerDisplayName, by))
}

// handleApproveHold is POST /v1/partners/{ref}/hold/approve (§21.5.2):
// releases every file held at or before the request's through time (the
// as_of of the hold view the user was shown, at most now) and completes
// the pending changes recorded by then that wait for an approval.
// Refused while frozen, and while the burst alert is on unless the
// request confirms it.
func (d *Daemon) handleApproveHold(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req localapi.HoldApprove
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	if req.Through.IsZero() {
		return nil, badRequest("through is required: the as_of time of the hold view shown to the user")
	}
	now := d.now()
	through := req.Through.UTC()
	if through.After(now) {
		through = now.UTC()
	}
	err = d.store.Update(func(s *state.State) error {
		sp, ok := s.Pairing(p.ID)
		if !ok {
			return notFound("the partner was removed")
		}
		if sp.Hold.FrozenHere() {
			return frozenConflict(*sp)
		}
		if burstActive(*sp) && !req.ConfirmBurst {
			return conflict(fmt.Sprintf("%s's box deleted much of its data here recently (the burst alert is on). Look at it first; approve again confirming the alert, or freeze the data: bwf freeze %s --here.",
				sp.PartnerDisplayName, sp.PartnerDisplayName))
		}
		// Never move an approval back: files released by an earlier one
		// are gone anyway, and a pending change it completed stays done.
		if through.After(sp.Hold.ApprovedThrough) {
			sp.Hold.ApprovedThrough = through
		}
		sp.Hold.Promote(now)
		return nil
	})
	if err != nil {
		return nil, err
	}
	res := localapi.HoldActionResult{}
	np, err := d.pairingByID(p.ID)
	if err != nil {
		return nil, err
	}
	if d.storage != nil {
		if repo := d.storage.Repo(p.ID); repo != nil {
			rule := d.holdRule(np, now)
			repo.SetHoldRule(rule)
			pr, perr := repo.Purge(r.Context(), now)
			if perr != nil {
				d.log.Warn("purging after an approval failed", "partner", p.PartnerDisplayName, "err", perr)
			}
			res.Released, res.ReleasedBytes = pr.Purged, pr.PurgedBytes
			res.StillHeld = repo.Status().HeldFiles
			for _, sid := range pr.Released {
				d.event(evHold, p.ID, p.PartnerDisplayName, "%s deleted backup set %s; it has left the hold and its slot is free.", p.PartnerDisplayName, shortID(sid))
			}
		}
	}
	res.Message = fmt.Sprintf("Approved: %d held files (%s) of %s deleted now.", res.Released, localapi.FormatQuota(uint64(res.ReleasedBytes)), p.PartnerDisplayName)
	if res.StillHeld > 0 {
		res.Message += fmt.Sprintf(" %d held files are not covered by this approval (deleted after the page or prompt you approved was shown, or not purged yet).", res.StillHeld)
	}
	d.event(evHold, p.ID, p.PartnerDisplayName, "You approved the deletion of what was held for %s up to %s: %d files (%s).", p.PartnerDisplayName, through.Local().Format("2006-01-02 15:04:05"), res.Released, localapi.FormatQuota(uint64(res.ReleasedBytes)))
	d.kickHoldPushes()
	d.wakeAlertCheck()
	res.Hold = d.holdViewOf(np)
	return res, nil
}

// whereOf checks a freeze/unfreeze body.
func whereOf(r *http.Request, allowBoth bool) (localapi.HoldWhere, error) {
	var req localapi.HoldWhere
	if err := decodeStrict(r, &req); err != nil {
		return req, err
	}
	switch req.Where {
	case localapi.WhereHere, localapi.WhereThere:
	case localapi.WhereBoth:
		if !allowBoth {
			return req, badRequest(`where must be "here" or "there"`)
		}
	default:
		return req, badRequest(`where must be "here", "there" or "both"`)
	}
	return req, nil
}

// handleFreeze is POST /v1/partners/{ref}/hold/freeze and .../unfreeze
// (§21.5.3): only this box's own flags.
func (d *Daemon) handleFreeze(freeze bool) func(http.ResponseWriter, *http.Request) (any, error) {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		p, err := findPartner(d.store.Get(), r.PathValue("ref"))
		if err != nil {
			return nil, err
		}
		req, err := whereOf(r, true)
		if err != nil {
			return nil, err
		}
		here := req.Where != localapi.WhereThere
		there := req.Where != localapi.WhereHere
		now := d.now().UTC()
		var msgs []string
		err = d.store.Update(func(s *state.State) error {
			sp, ok := s.Pairing(p.ID)
			if !ok {
				return notFound("the partner was removed")
			}
			h := &sp.Hold
			name := sp.PartnerDisplayName
			changed := false
			if here && freeze == h.FrozenHereAt.IsZero() {
				if freeze {
					h.FrozenHereAt = now
					msgs = append(msgs, fmt.Sprintf("You froze %s's data on this box: nothing held is deleted.", name))
				} else {
					h.FrozenHereAt = time.Time{}
					msgs = append(msgs, fmt.Sprintf("You unfroze %s's data on this box.", name))
				}
				changed = true
			}
			if there && freeze == h.FreezeThereAt.IsZero() {
				if freeze {
					h.FreezeThereAt = now
					msgs = append(msgs, fmt.Sprintf("You asked %s's box to freeze your data there.", name))
				} else {
					h.FreezeThereAt = time.Time{}
					msgs = append(msgs, fmt.Sprintf("You asked %s's box to unfreeze your data there.", name))
				}
				changed = true
			}
			if !changed {
				return errNoChange
			}
			return nil
		})
		if err != nil && err != errNoChange {
			return nil, err
		}
		for _, m := range msgs {
			d.event(evHold, p.ID, p.PartnerDisplayName, "%s", m)
		}
		if len(msgs) > 0 {
			d.kickHold()
			d.wakeAlertCheck()
			if m := d.managerFor(p.ID); m != nil {
				m.mu.Lock()
				m.holdForce = true
				m.mu.Unlock()
				m.kickHoldPush()
				// A freeze there stops deletes at once (§21.5.3); an
				// unfreeze lets the next round send them.
				select {
				case m.mirrorWake <- struct{}{}:
				default:
				}
			}
		}
		np, err := d.pairingByID(p.ID)
		if err != nil {
			return nil, err
		}
		return d.holdViewOf(np), nil
	}
}

// handlePutBack is POST /v1/partners/{ref}/hold/put-back (§21.5.4).
func (d *Daemon) handlePutBack(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	req, err := whereOf(r, false)
	if err != nil {
		return nil, err
	}
	for _, id := range req.Repositories {
		if id != defaultRepo && !state.ValidID(id) {
			return nil, badRequest("invalid repository id " + id)
		}
	}
	var out localapi.PutBackResult
	if req.Where == localapi.WhereHere {
		if d.storage == nil || d.storage.Repo(p.ID) == nil {
			return nil, conflict(p.PartnerDisplayName + "'s data on this box is not being served now")
		}
		res, err := d.putBackHere(r.Context(), p.ID, req.Repositories)
		if errors.Is(err, storage.ErrNotFrozen) {
			return nil, conflict(fmt.Sprintf("Put back needs %s's data on this box to be frozen: bwf freeze %s --here.", p.PartnerDisplayName, p.PartnerDisplayName))
		}
		if err != nil {
			return nil, err
		}
		out = localapi.PutBackResult{PutBack: res.PutBack, PutBackBytes: res.PutBackBytes, AlreadyThere: res.AlreadyThere, Damaged: res.Damaged, Failed: res.Failed, Remaining: res.Remaining}
		out.Message = fmt.Sprintf("Put back %d files (%s) of %s on this box; %d were there already, %d damaged, %d left.",
			out.PutBack, localapi.FormatQuota(uint64(out.PutBackBytes)), p.PartnerDisplayName, out.AlreadyThere, out.Damaged, out.Remaining)
		if out.Failed > 0 {
			out.Message += fmt.Sprintf(" %d could not be moved back and stay held (see the bwfd log).", out.Failed)
		}
	} else {
		m := d.managerFor(p.ID)
		if m == nil || !m.connected() {
			return nil, conflict(p.PartnerDisplayName + "'s box is not connected now")
		}
		report, _, _ := m.reportSnapshot()
		if report == nil || report.Hold == nil {
			return nil, conflict(p.PartnerDisplayName + "'s bwf cannot put back held files (it runs an older version)")
		}
		m.mu.Lock()
		version := m.controlVersion
		m.mu.Unlock()
		res, err := d.control.PutBack(r.Context(), m.addr, version, req.Repositories)
		var re *control.ResponseError
		if errors.As(err, &re) && re.Code == "not_frozen" {
			return nil, conflict(fmt.Sprintf("Put back needs your data on %s's box to be frozen: bwf freeze %s --there.", p.PartnerDisplayName, p.PartnerDisplayName))
		}
		if err != nil {
			return nil, &apiError{http.StatusBadGateway, localapi.CodeInternal, "the put back on " + p.PartnerDisplayName + "'s box failed: " + err.Error()}
		}
		out = localapi.PutBackResult{PutBack: res.PutBack, PutBackBytes: res.PutBackBytes, AlreadyThere: res.AlreadyThere, Damaged: res.Damaged, Failed: res.Failed, Remaining: res.Remaining}
		out.Message = fmt.Sprintf("%s's box put back %d files (%s); %d left.", p.PartnerDisplayName, out.PutBack, localapi.FormatQuota(uint64(out.PutBackBytes)), out.Remaining)
		if out.Failed > 0 {
			out.Message += fmt.Sprintf(" %d could not be moved back there and stay held.", out.Failed)
		}
		d.event(evHold, p.ID, p.PartnerDisplayName, "You asked %s's box to put back your held files: %d put back so far.", p.PartnerDisplayName, out.PutBack)
		if res.Remaining > 0 {
			d.spawn(func() { d.putBackThere(m, p.ID, p.PartnerDisplayName, req.Repositories) })
		}
	}
	np, err := d.pairingByID(p.ID)
	if err != nil {
		return nil, err
	}
	out.Hold = d.holdViewOf(np)
	return out, nil
}

// putBackThere repeats the put back on the partner until nothing is left
// (each call works at most 20 s there), then records an event.
func (d *Daemon) putBackThere(m *manager, pid, name string, repos []string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	go func() {
		select {
		case <-m.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	var total, failed int64
	for ctx.Err() == nil {
		m.mu.Lock()
		version := m.controlVersion
		m.mu.Unlock()
		res, err := d.control.PutBack(ctx, m.addr, version, repos)
		if err != nil {
			d.event(evHold, pid, name, "The put back on %s's box stopped: %v.", name, err)
			return
		}
		total += res.PutBack
		failed += res.Failed
		if res.Remaining == 0 {
			if failed > 0 {
				d.event(evHold, pid, name, "%s's box finished putting back your held files (%d more; %d could not be moved back and stay held).", name, total, failed)
				return
			}
			d.event(evHold, pid, name, "%s's box finished putting back your held files (%d more).", name, total)
			return
		}
	}
}
