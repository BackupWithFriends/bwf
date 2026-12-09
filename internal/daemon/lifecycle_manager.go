package daemon

// The pairing manager's lifecycle calls to the partner (contracts §22.3.2,
// §22.3.7, §22.4.2): the unpair notification, the undo request, the
// recovery identity push; and what the partner's report says about the
// lifecycle (§22.3.3, §22.3.6, §22.5.6).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/household"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/rendezvous"
	"github.com/bwf/bwf/internal/state"
)

// kickLifecycle asks the manager to check its lifecycle calls now.
func (m *manager) kickLifecycle() {
	select {
	case m.lcKick <- struct{}{}:
	default:
	}
}

// kickLifecycles wakes every manager (the household key was created or
// imported: the identity push may be due).
func (d *Daemon) kickLifecycles() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, m := range d.managers {
		m.mu.Lock()
		m.identityForce = true
		m.mu.Unlock()
		m.kickLifecycle()
	}
}

// setMirrorCancel records the cancel function of the mirror round in
// flight (nil when none).
func (m *manager) setMirrorCancel(c context.CancelFunc) {
	m.mu.Lock()
	m.mirrorCancel = c
	m.mu.Unlock()
}

// stopMirrors cancels the mirror round in flight (an unpair: the friend
// is in no destination list any more).
func (m *manager) stopMirrors() {
	m.mu.Lock()
	c := m.mirrorCancel
	m.mu.Unlock()
	if c != nil {
		c()
	}
}

// wakeMirror asks the mirror loop for a pass now.
func (m *manager) wakeMirror() {
	select {
	case m.mirrorWake <- struct{}{}:
	default:
	}
}

// dropReport forgets the partner's cached report.
func (m *manager) dropReport() {
	m.mu.Lock()
	m.report = nil
	m.reportGen.Add(1)
	m.mu.Unlock()
}

// lifecycleLoop makes the lifecycle calls when due: at once on a kick
// (every connect, a change here), after a failure every UnpairRetry
// doubling up to StatusPoll.
func (m *manager) lifecycleLoop(ctx context.Context) {
	t := m.d.timing
	backoff := t.UnpairRetry
	for {
		failed := m.lifecycleStep(ctx) != nil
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
		case <-m.lcKick:
			timer.Stop()
		}
	}
}

// lifecycleStep makes the call that is due, if the partner is connected.
func (m *manager) lifecycleStep(ctx context.Context) error {
	st := m.d.store.Get()
	p, ok := st.Pairing(m.id)
	if !ok || !p.BlockedAt.IsZero() || !m.connected() || m.d.cfg.LifecycleUnsupported {
		return nil
	}
	m.mu.Lock()
	version := m.controlVersion
	m.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, statusFetchTimeout)
	defer cancel()
	if u := p.Unpair; u != nil {
		switch {
		case u.By != state.UnpairByMe:
		case !u.CancelRequestedAt.IsZero():
			if !u.DeletedAt.IsZero() || !u.ApprovedAt.IsZero() {
				return nil // never ask to resume over a deletion (markDeleted clears it)
			}
			return m.sendCancel(cctx, *p, version)
		case u.NotifiedAt.IsZero() && u.Notify == "":
			return m.sendUnpair(cctx, *p, version)
		}
		return nil
	}
	if err := m.resync(cctx, *p, version); err != nil {
		return err
	}
	return m.pushIdentity(cctx, st, *p, version)
}

// resync handles a partner whose report says this box ended the pairing
// while it is active here (the two disagree, for example after a report
// from before an undo was acted on, or a state restored from a backup):
// this box asks it to resume, as an undo does. A partner that cannot
// resume (it deleted our data, or ended the pairing itself) is warned
// about once.
func (m *manager) resync(ctx context.Context, p state.Pairing, version int) error {
	d := m.d
	report, _, _ := m.reportSnapshot()
	if report == nil || report.Unpair == nil || report.Unpair.By != control.UnpairByOwner {
		return nil
	}
	name := p.PartnerDisplayName
	resumed, err := d.control.CancelUnpair(ctx, m.addr, version)
	switch {
	case err == nil && resumed:
		m.dropReport()
		d.log.Warn("the friend had recorded an unpair from this server that this server does not have; it resumed the pairing", "partner", name)
		d.event(evUnpair, m.id, name, "%s's server had recorded that this server ended the pairing; it is active here, so %s's server resumed it.", name, name)
		return nil
	case control.Conflict(err) == "cannot_resume":
		m.mu.Lock()
		first := !m.resyncWarned
		m.resyncWarned = true
		m.mu.Unlock()
		if first {
			d.log.Warn("the friend records that this server ended the pairing and cannot resume it", "partner", name)
			d.event(evUnpair, m.id, name, "%s's server records that this server ended the pairing, and cannot resume it (it deleted your data there, "+
				"or ended the pairing too). End the pairing here as well, and pair again if you want to.", name)
		}
		return nil
	case err != nil && !control.Unsupported(err):
		return err
	}
	return nil
}

// sendUnpair tells the partner that this box ended the pairing.
func (m *manager) sendUnpair(ctx context.Context, p state.Pairing, version int) error {
	d := m.d
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	m.mu.Lock()
	m.stopUnpairCall = stop
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.stopUnpairCall = nil
		m.mu.Unlock()
	}()
	// An undo between the state read and here: do not send.
	if q, ok := d.store.Get().Pairing(m.id); !ok || q.Unpair == nil || !q.Unpair.CancelRequestedAt.IsZero() {
		return nil
	}
	rep, err := d.control.Unpair(ctx, m.addr, version)
	unsupported := err != nil && control.Unsupported(err)
	if err != nil && !unsupported {
		d.log.Debug("could not tell the friend that the pairing ended; will retry", "partner", p.PartnerDisplayName, "err", err)
		return err
	}
	now := d.now().UTC()
	uerr := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(m.id)
		if !ok || q.Unpair == nil || q.Unpair.By != state.UnpairByMe {
			return errNoChange
		}
		if unsupported {
			q.Unpair.Notify = state.NotifyUnsupported
			return nil
		}
		q.Unpair.NotifiedAt = now
		if rep.By == control.UnpairByStorer && q.Unpair.PartnerUnpairedAt.IsZero() {
			q.Unpair.PartnerUnpairedAt = now
		}
		if rep.Deleted && q.Unpair.PartnerDeletedAt.IsZero() {
			q.Unpair.PartnerDeletedAt = now
		}
		return nil
	})
	if uerr != nil && !errors.Is(uerr, errNoChange) {
		return uerr
	}
	name := p.PartnerDisplayName
	if unsupported {
		d.event(evUnpair, m.id, name, "%s's bwf cannot end a pairing (it runs an older version): your data stays on %s's server until %s removes it by hand.", name, name, name)
	} else {
		d.event(evUnpair, m.id, name, "Told %s's server that the pairing has ended.", name)
	}
	d.kickHold()
	return nil
}

// sendCancel asks the partner to resume a pairing this box ended
// (contracts §22.3.7).
func (m *manager) sendCancel(ctx context.Context, p state.Pairing, version int) error {
	d := m.d
	name := p.PartnerDisplayName
	resumed, err := d.control.CancelUnpair(ctx, m.addr, version)
	switch {
	case err == nil && resumed, err != nil && control.Unsupported(err):
		// A partner that agreed, or an older one that never learned the
		// unpair (it answers 404 or 501): resume.
		_, rerr := d.resume(m.id, true)
		return rerr
	case control.Conflict(err) == "cannot_resume":
		msg := fmt.Sprintf("%s's server did not agree to resume: it ended the pairing too, or already deleted your data there.", name)
		uerr := d.store.Update(func(s *state.State) error {
			q, ok := s.Pairing(m.id)
			if !ok || q.Unpair == nil {
				return errNoChange
			}
			q.Unpair.CancelRequestedAt, q.Unpair.CancelError = time.Time{}, msg
			return nil
		})
		if uerr != nil && !errors.Is(uerr, errNoChange) {
			return uerr
		}
		d.event(evUnpair, m.id, name, "%s", msg)
		return nil
	case err == nil:
		return errors.New("the friend did not resume")
	default:
		d.log.Debug("could not ask the friend to resume; will retry", "partner", name, "err", err)
		return err
	}
}

// identityFor derives this box's recovery identity for pairing p's
// partner; ok is false without a household key.
func identityFor(st *state.State, p state.Pairing) (pub []byte, key household.IdentityKey, ok bool) {
	hk, err := householdKey(st)
	if err != nil {
		return nil, household.IdentityKey{}, false
	}
	pk, priv, err := household.RecoveryIdentity(hk, p.PartnerPublicKey)
	if err != nil {
		return nil, household.IdentityKey{}, false
	}
	return pk, priv, true
}

// pushIdentity registers this box's recovery identity with the partner
// when its report does not show it (contracts §22.4.2).
func (m *manager) pushIdentity(ctx context.Context, st *state.State, p state.Pairing, version int) error {
	d := m.d
	report, _, _ := m.reportSnapshot()
	if report == nil {
		return nil
	}
	if report.Lifecycle == 0 {
		return m.setIdentityPush(state.IdentityUnsupported)
	}
	pub, _, ok := identityFor(st, p)
	if !ok {
		return nil // no household key: nothing to register yet
	}
	m.mu.Lock()
	force := m.identityForce
	m.identityForce = false
	m.mu.Unlock()
	if ri := report.RecoveryIdentity; ri != nil && bytes.Equal(ri.PublicKey, pub) {
		return m.setIdentityPush(state.IdentityRegistered)
	}
	if p.IdentityPush == state.IdentityConflict && !force {
		m.mu.Lock()
		recent := time.Since(m.identityAt) < d.timing.HoldDay
		m.mu.Unlock()
		if recent {
			return nil // a conflict is retried once a day
		}
	}
	rep, err := d.control.RegisterIdentity(ctx, m.addr, version, pub)
	switch {
	case err == nil:
		m.mu.Lock()
		if m.report != nil {
			r := *m.report
			r.RecoveryIdentity = &rep
			m.report = &r
		}
		m.mu.Unlock()
		if p.IdentityPush != state.IdentityRegistered {
			d.event(evReplace, m.id, p.PartnerDisplayName, "Registered this server's recovery identity with %s's server.", p.PartnerDisplayName)
		}
		return m.setIdentityPush(state.IdentityRegistered)
	case control.Conflict(err) == "identity_conflict":
		m.mu.Lock()
		m.identityAt = time.Now()
		m.mu.Unlock()
		if p.IdentityPush != state.IdentityConflict {
			d.log.Warn("the friend holds a different recovery identity for this household", "partner", p.PartnerDisplayName)
			d.event(evReplace, m.id, p.PartnerDisplayName, "%s's server holds a different recovery identity for your household.", p.PartnerDisplayName)
		}
		return m.setIdentityPush(state.IdentityConflict)
	case control.Conflict(err) == "unpaired":
		return nil
	case control.Unsupported(err):
		return m.setIdentityPush(state.IdentityUnsupported)
	default:
		d.log.Debug("could not register the recovery identity; will retry", "partner", p.PartnerDisplayName, "err", err)
		return err
	}
}

// setIdentityPush stores the last identity push answer.
func (m *manager) setIdentityPush(v string) error {
	err := m.d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(m.id)
		if !ok || q.IdentityPush == v {
			return errNoChange
		}
		q.IdentityPush = v
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	m.d.wakeAlertCheck()
	return err
}

// afterReport acts on a new partner report: an unpair it tells of, our
// data there deleted, and a replacement box's adoption of the hold.
func (m *manager) afterReport() {
	d := m.d
	if d.cfg.LifecycleUnsupported {
		return // a box older than M7 reads none of this (tests only)
	}
	m.mu.Lock()
	report, gen := m.report, m.reportGen.Load()
	m.mu.Unlock()
	if report == nil {
		return
	}
	p, ok := d.store.Get().Pairing(m.id)
	if !ok {
		return
	}
	// A report dropped meanwhile (a resume) must not unpair again.
	current := func() bool { return m.reportGen.Load() == gen }
	if u := report.Unpair; u != nil {
		var (
			newUnpair  = p.Unpair == nil && u.By == control.UnpairByStorer
			theirsToo  = p.Unpair != nil && p.Unpair.By == state.UnpairByMe && u.By == control.UnpairByStorer && p.Unpair.PartnerUnpairedAt.IsZero()
			newDeleted = p.Unpair != nil && u.Deleted && p.Unpair.PartnerDeletedAt.IsZero()
		)
		if newUnpair || theirsToo || newDeleted {
			if _, err := d.receiveUnpair(m.id, state.ReasonUnpaired, u.Deleted, current); err != nil {
				d.log.Warn("could not record the friend's unpair", "partner", p.PartnerDisplayName, "err", err)
			}
		}
	}
	if p.Kind == state.KindReplace && p.HoldAdoptedAt.IsZero() && report.Hold != nil {
		m.adoptHold(*report.Hold)
	}
	m.kickLifecycle()
}

// adoptHold makes a replacement box take over its predecessor's wishes
// for its data on the partner's box (contracts §22.5.6): the hold setting
// in force or pending there, and the owner's freeze.
func (m *manager) adoptHold(rh control.HoldReport) {
	d := m.d
	now := d.now().UTC()
	v := stateHoldValue(ctlTarget(rh.Owner))
	var name string
	frozen := rh.FrozenByOwner || rh.FrozenByOwnerAt != nil
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(m.id)
		if !ok || !q.HoldAdoptedAt.IsZero() {
			return errNoChange
		}
		name = q.PartnerDisplayName
		if rh.Owner.Known && v.Valid() {
			q.Hold.Mine.Value, q.Hold.Mine.Since, q.Hold.Mine.Pending = v, now, nil
		}
		if frozen {
			q.Hold.FreezeThereAt = now
		}
		q.HoldAdoptedAt = now
		return nil
	})
	if err != nil {
		if !errors.Is(err, errNoChange) {
			d.log.Warn("could not adopt the delete hold of the replaced server", "partner", name, "err", err)
		}
		return
	}
	msg := fmt.Sprintf("Kept the delete protection your old server asked %s for: %s", name, describeHold(v))
	if frozen {
		since := ""
		if rh.FrozenByOwnerAt != nil {
			since = " since " + fmtDate(*rh.FrozenByOwnerAt)
		}
		msg += "; frozen" + since
	}
	d.event(evHold, m.id, name, "%s.", msg)
	m.kickHoldPush()
}

// publishBlocked publishes one endpoint blob with no candidates for a
// blocked pairing (contracts §22.5.9), retrying until it succeeds, then
// waits for the end.
func (m *manager) publishBlocked(ctx context.Context) {
	for {
		err := m.publishEmpty(ctx)
		if err == nil || errors.Is(err, errPairingGone) {
			<-ctx.Done()
			return
		}
		if !sleep(ctx, jitter(m.d.timing.PublishRetry)) {
			return
		}
	}
}

// publishEmpty seals and uploads a blob with no candidates.
func (m *manager) publishEmpty(ctx context.Context) error {
	now := m.d.now()
	var counter uint64
	err := m.d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(m.id)
		if !ok {
			return errPairingGone
		}
		counter = pairing.NextCounter(p.OurBlobCounter, now)
		p.OurBlobCounter = counter
		return nil
	})
	if err != nil {
		return err
	}
	body, err := pairing.SealEndpointBlob(m.keys.SealKey(m.slot), m.keys.PairID, m.slot, pairing.EndpointBlob{Timestamp: now, Counter: counter})
	if err != nil {
		return err
	}
	return m.rv.PutEndpoint(ctx, m.keys.PairID, rendezvous.Slot(m.slot), body)
}
