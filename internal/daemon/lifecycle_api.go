package daemon

// The local API of the lifecycle (contracts §22.11) and the lifecycle
// part of the Partner view.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bwf/bwf/internal/alert"
	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/state"
)

// lifecycleRoutes registers the lifecycle routes.
func (d *Daemon) lifecycleRoutes(handle func(string, func(http.ResponseWriter, *http.Request) (any, error))) {
	handle("POST /v1/partners/{ref}/unpair", d.handleUnpair)
	handle("POST /v1/partners/{ref}/unpair/cancel", d.handleUndoUnpair)
	handle("POST /v1/partners/{ref}/unpair/delete", d.handleDeleteNow)
	handle("POST /v1/partners/{ref}/forget", d.handleForget)
	handle("POST /v1/partners/{ref}/removal/dismiss", d.handleDismissRemoval)
	handle("POST /v1/partners/{ref}/replace", d.handleReplace)
	handle("POST /v1/partners/{ref}/replace/confirm", d.handleConfirmReplace)
	handle("POST /v1/partners/{ref}/replace/decline", d.handleDeclineReplace)
	handle("POST /v1/partners/{ref}/block", d.handleBlock)
	handle("POST /v1/partners/{ref}/unblock", d.handleUnblock)
	handle("POST /v1/sets/{ref}/fetch", d.handleFetch)
	handle("GET /v1/fetches/{id}", d.handleFetchStatus)
	handle("POST /v1/fetches/{id}/cancel", d.handleCancelFetch)
}

// partnerAfter is the Partner view of pairing id after a change.
func (d *Daemon) partnerAfter(id string) (any, error) {
	st := d.store.Get()
	p, ok := st.Pairing(id)
	if !ok {
		return nil, notFound("the friend was removed")
	}
	return d.partnerInfo(st, *p), nil
}

// emptyBody reads a body that must be a JSON object ({} when empty).
func emptyBody(r *http.Request) error {
	var v struct{}
	return decodeBody(r, &v)
}

func (d *Daemon) handleUnpair(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	removed, err := d.unpairLocal(p.ID)
	if err != nil {
		return nil, err
	}
	if removed {
		return nil, nil // 204: a pairing that never connected is gone
	}
	return d.partnerAfter(p.ID)
}

func (d *Daemon) handleUndoUnpair(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	name := p.PartnerDisplayName
	now := d.now().UTC()
	err = d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(p.ID)
		if !ok {
			return notFound("the friend was removed")
		}
		u := q.Unpair
		switch {
		case u == nil:
			return conflict(fmt.Sprintf("the pairing with %s is active", name))
		case u.By != state.UnpairByMe:
			return conflict(fmt.Sprintf("%s ended the pairing; ask %s to undo it", name, name))
		case !u.DeletedAt.IsZero(), !u.ApprovedAt.IsZero():
			return conflict(fmt.Sprintf("%s's data here was already deleted", name))
		}
		u.CancelRequestedAt, u.CancelError = now, ""
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.event(evUnpair, p.ID, name, "You asked %s's server to resume the pairing.", name)
	if m := d.managerFor(p.ID); m != nil {
		m.mu.Lock()
		if m.stopUnpairCall != nil {
			m.stopUnpairCall() // the partner must not learn it late
		}
		m.mu.Unlock()
		m.kickLifecycle()
	}
	return d.partnerAfter(p.ID)
}

// handleDeleteNow is POST /v1/partners/{ref}/unpair/delete: the storer's
// owner deletes the partner's data here now (contracts §22.3.5, §23.2.3,
// §23.2.4). On an ended pairing it approves the deletion; on an active one
// it first ends the pairing, in the same write. While frozen it needs
// override_freeze; while the burst alert is on, confirm_burst.
func (d *Daemon) handleDeleteNow(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req localapi.DeleteNowRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	if req.Through == nil || req.Through.IsZero() {
		return nil, badRequest("through is required: the as_of time of the hold view shown to the user")
	}
	name := p.PartnerDisplayName
	active := p.Unpair == nil
	if active && p.FirstConnectedAt.IsZero() && d.areaEmpty(p.ID) {
		// A pairing that never connected and stores nothing is removed
		// at once, with no record and no notice (contracts §22.3.8,
		// §23.2.4).
		// If it connected meanwhile, unpairLocal ended it instead: the
		// deletion below goes on (through is still not checked).
		if removed, err := d.unpairLocal(p.ID); err != nil || removed {
			return nil, err
		}
	}
	now := d.now().UTC()
	var (
		cancelled []state.PendingInvite
		edges     []lcEdge
		ch        unpairChange
		ended     *state.Pairing
	)
	err = d.store.Update(func(s *state.State) error {
		ended = nil
		q, ok := s.Pairing(p.ID)
		if !ok {
			return notFound("the friend was removed")
		}
		verb := "bwf unpair " + partnerName(*q) + " --delete-now"
		switch {
		case q.Unpair != nil && !q.Unpair.DeletedAt.IsZero():
			return conflict(fmt.Sprintf("%s's data here was already deleted", name))
		case q.Hold.FrozenHere() && !req.OverrideFreeze:
			return frozenOverrideConflict(*q, verb)
		case !active && req.Through.Before(q.Unpair.At):
			// Nothing enters the hold after the unpair (the area is
			// read-only), so a view from after it is current. An active
			// pairing's request is not checked: the whole area goes,
			// whatever it holds (contracts §23.2.4).
			return conflict(fmt.Sprintf("%s's data changed since you looked; look again", name))
		case burstActive(*q) && !req.ConfirmBurst:
			return conflict(fmt.Sprintf("%s's server deleted much of its data here recently (the burst alert is on). Look at it first; "+
				"delete again confirming the alert, or freeze the data: bwf freeze %s --here.", name, name))
		}
		if q.Unpair == nil {
			// (c): the local unpair first (contracts §22.3.1 steps 1 to 5).
			var err error
			if ch, err = d.markUnpairedAs(s, q, state.UnpairByMe, state.ReasonUnpaired, now, true, true); err != nil {
				return err
			}
			e := *q
			ended = &e
		}
		u := q.Unpair
		u.ApprovedAt = now
		// The override is decided here, from the flags in this write.
		u.OverrideFreeze = req.OverrideFreeze && q.Hold.FrozenHere()
		// The approval ends a waiting replacement and its invites (they
		// would resume the pairing over deleted data; contracts
		// §22.3.5); a pending undo ends with the deletion (markDeleted).
		var err error
		cancelled, edges, err = dropReplace(s, q, now, fmt.Sprintf("Resolved: you deleted %s's data on this server; the replacement is dropped.", name))
		return err
	})
	if err != nil {
		return nil, err
	}
	if ended != nil {
		ch.deleting = true
		d.afterUnpair(*ended, ch)
	}
	d.afterCancelledInvites(cancelled)
	d.reportEdges(edges)
	if ended == nil {
		d.event(evUnpair, p.ID, name, "You chose to delete %s's data on this server now.", name)
	}
	size, err := d.deleteArea(p.ID)
	if errors.Is(err, errNotDue) {
		return nil, conflict(fmt.Sprintf("%s's data here was frozen meanwhile; look again", name))
	}
	if err != nil {
		return nil, err
	}
	var overrode []string
	if q, ok := d.store.Get().Pairing(p.ID); ok && len(q.Removals) > 0 {
		if last := q.Removals[len(q.Removals)-1]; last.Kind == state.RemovalArea && !last.At.Before(now) {
			overrode = slices.Clone(last.Overrode)
			// The lifecycle pass may have run the deletion first (the
			// write above wakes it): the record has the size then.
			size = max(size, last.Bytes)
		}
	}
	info, err := d.partnerAfter(p.ID)
	if err != nil {
		return nil, err
	}
	return localapi.DeleteNowResult{DeletedBytes: size, Partner: info.(localapi.Partner), Overrode: overrode}, nil
}

func (d *Daemon) handleForget(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	if p.Unpair == nil || p.Unpair.DeletedAt.IsZero() {
		return nil, conflict(fmt.Sprintf("delete %s's data here first", p.PartnerDisplayName))
	}
	return nil, d.removeEnded(p.ID)
}

func (d *Daemon) handleReplace(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req localapi.ReplaceRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	return d.replaceInvite(r.Context(), p.ID, req.WithoutProof)
}

func (d *Daemon) handleConfirmReplace(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req localapi.ReplaceConfirmRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	if err := d.confirmReplace(p.ID, req.PublicKey, req.WordsMatch); err != nil {
		return nil, err
	}
	return d.partnerAfter(p.ID)
}

func (d *Daemon) handleDeclineReplace(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	if err := d.declineReplace(p.ID); err != nil {
		return nil, err
	}
	return d.partnerAfter(p.ID)
}

func (d *Daemon) handleBlock(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	if err := d.block(p.ID); err != nil {
		return nil, err
	}
	return d.partnerAfter(p.ID)
}

func (d *Daemon) handleUnblock(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	if err := d.unblock(p.ID); err != nil {
		return nil, err
	}
	return d.partnerAfter(p.ID)
}

// ---- The Partner view

// lifecycleInfo fills the lifecycle fields and warnings of a Partner
// view.
func (d *Daemon) lifecycleInfo(st *state.State, p state.Pairing, info *localapi.Partner) {
	now := d.now()
	name := p.PartnerDisplayName
	info.Status = p.Status
	info.BlockedAt = p.BlockedAt
	var report = func() *reportView {
		if m := d.managerFor(p.ID); m != nil {
			if r, _, _ := m.reportSnapshot(); r != nil {
				return &reportView{lifecycle: r.Lifecycle, unpair: r.Unpair, identity: r.RecoveryIdentity != nil}
			}
		}
		return nil
	}()
	warn := func(side, code, format string, args ...any) {
		info.Warnings = append(info.Warnings, localapi.Warning{Side: side, Code: code, Message: fmt.Sprintf(format, args...)})
	}

	// The recovery identity, both directions.
	ri := localapi.RecoveryIdentityView{}
	if id := p.PartnerIdentity; id != nil {
		ri.Here, ri.RegisteredAt = true, id.RegisteredAt
	}
	_, _, haveKey := identityFor(st, p)
	switch {
	case !haveKey:
		ri.There = localapi.IdentityNoKey
	case p.IdentityPush == state.IdentityConflict:
		ri.There = localapi.IdentityConflict
	case p.IdentityPush == state.IdentityUnsupported || (report != nil && report.lifecycle == 0):
		ri.There = localapi.IdentityUnsupported
	case p.IdentityPush == state.IdentityRegistered:
		ri.There = localapi.IdentityRegistered
	default:
		ri.There = localapi.IdentityPending
	}
	info.RecoveryIdentity = ri
	if p.Unpair == nil && p.BlockedAt.IsZero() {
		switch ri.There {
		case localapi.IdentityConflict:
			warn(localapi.SideMyData, localapi.WarnRecoveryIdentityConflict, "%s's server holds a different recovery identity for your household: "+
				"replacing this server at %s's will be refused. This happens when the household key changed after the first registration; "+
				"to fix it, unpair from %s and pair again.", name, name, name)
		case localapi.IdentityUnsupported:
			warn(localapi.SideMyData, localapi.WarnRecoveryIdentityUnsupported, "%s's bwf cannot check your recovery sheet (it runs an older "+
				"version): if this server is lost, %s can only replace it without that check.", name, name)
		}
	}

	// Replace.
	var rv localapi.ReplaceView
	show := false
	for _, pi := range st.PendingInvites {
		if pi.ReplacesPairingID == p.ID {
			rv.InviteID, rv.WithoutProof, show = pi.ID, pi.WithoutProof, true
			warn(localapi.SideTheirData, localapi.WarnReplaceInProgress, "You made an invite to replace %s's server; it is valid until %s.", name, fmtDate(pi.ExpiresAt))
		}
	}
	if c := p.ReplaceCandidate; c != nil {
		phrase, _ := pairing.VerificationPhrase(st.PrivateKey.PublicKey(), c.PublicKey)
		rv.Candidate = &localapi.CandidateView{
			PublicKey: c.PublicKey.String(), DisplayName: c.DisplayName, Software: c.Software, VerificationPhrase: phrase,
			Proof: c.Proof, ReceivedAt: c.ReceivedAt, ExpiresAt: c.ReceivedAt.Add(d.timing.ReplaceConfirm),
		}
		rv.WithoutProof = c.Proof == state.ProofNone
		show = true
	}
	if !p.PartnerReplacedAt.IsZero() {
		rv.ReplacedAt, show = p.PartnerReplacedAt, true
		if now.Before(p.PartnerReplacedAt.Add(replacedRecentlyDay * d.timing.HoldDay)) {
			warn(localapi.SideTheirData, localapi.WarnReplacedRecently, "%s's server was replaced on %s.", name, fmtDate(p.PartnerReplacedAt))
		}
		if done, total := d.copiesDone(st, p); done < total {
			warn(localapi.SideMyData, localapi.WarnCopiesLost, "Your copies on %s's old server were lost with it. bwf is copying your "+
				"backup sets to the new server again: %d of %d done.", name, done, total)
		}
	}
	if p.Kind == state.KindReplace && unconfirmed(&p) {
		rv.WaitingConfirmation, show = true, true
	}
	if show {
		info.Replace = &rv
	}
	if !p.BlockedAt.IsZero() {
		warn(localapi.SideTheirData, localapi.WarnBlocked, "You blocked %s's server on %s. Its data here is kept. Replace the server, or unblock it.",
			name, fmtDate(p.BlockedAt))
	}

	// Unpair.
	u := p.Unpair
	if u == nil {
		return
	}
	g := d.grace(p, now)
	uv := &localapi.UnpairView{
		At: u.At, By: u.By, Reason: u.Reason, GraceDays: u.GraceDays,
		TheirDataDeleteAt: timePtr(g.deleteAt), TheirDataDeleted: g.deleted,
		MyDataDeleted:     !u.PartnerDeletedAt.IsZero(),
		CancelRequestedAt: u.CancelRequestedAt, CancelError: u.CancelError,
	}
	h := p.Hold
	switch {
	case !h.FrozenHereAt.IsZero() && !h.FrozenByPartnerAt.IsZero():
		uv.TheirDataFrozen = "both"
	case !h.FrozenHereAt.IsZero():
		uv.TheirDataFrozen = "here"
	case !h.FrozenByPartnerAt.IsZero():
		uv.TheirDataFrozen = "partner"
	}
	if report != nil && report.unpair != nil {
		uv.MyDataDeleteAt = report.unpair.DeleteAt
		uv.MyDataDeleted = uv.MyDataDeleted || report.unpair.Deleted
	}
	switch {
	case u.By != state.UnpairByMe:
		uv.Notified = localapi.NotifiedNA
	case !u.NotifiedAt.IsZero():
		uv.Notified = localapi.NotifiedYes
	case u.Notify == state.NotifyUnsupported:
		uv.Notified = localapi.NotifiedUnsupported
	default:
		uv.Notified = localapi.NotifiedPending
	}
	uv.CanUndo = u.By == state.UnpairByMe && u.ApprovedAt.IsZero() && u.DeletedAt.IsZero()
	// Also while frozen: the UI then asks for the override (contracts
	// §23.9.1).
	uv.CanDeleteNow = u.DeletedAt.IsZero()
	uv.CanForget = !u.DeletedAt.IsZero()
	info.Unpair = uv

	// The warnings of an ended pairing (contracts §22.9).
	switch {
	case g.deleted:
	case !g.deleteAt.IsZero():
		warn(localapi.SideTheirData, localapi.WarnGracePeriod, "%s's data here is read-only and will be deleted on %s.", name, fmtDate(g.deleteAt))
	case g.frozen:
		who := "you"
		if !h.FrozenByPartnerAt.IsZero() {
			who = name
		}
		warn(localapi.SideTheirData, localapi.WarnUnpairFrozen, "Not deleted while frozen (by %s).", who)
	case g.waiting:
		warn(localapi.SideTheirData, localapi.WarnUnpairWaitingApproval, "%s's data here is kept until you delete it: you chose hold until approved.", name)
	}
	switch {
	case uv.MyDataDeleted:
	case uv.MyDataDeleteAt != nil:
		warn(localapi.SideMyData, localapi.WarnGracePeriod, "Your data on %s's server is read-only and kept until %s.", name, fmtDate(*uv.MyDataDeleteAt))
	case !u.DeletedAt.IsZero():
		warn(localapi.SideMyData, localapi.WarnGracePeriod, "Your data on %s's server is still there; restore what you need before %s.",
			name, fmtDate(u.DeletedAt.Add(lingerDays*d.timing.HoldDay)))
	}
	if u.By == state.UnpairByMe {
		switch {
		case uv.Notified == localapi.NotifiedPending && u.CancelRequestedAt.IsZero():
			warn(localapi.SideMyData, localapi.WarnUnpairNotifyPending, "%s's server has not been told yet that the pairing has ended; bwf tells it when it connects.", name)
		case uv.Notified == localapi.NotifiedUnsupported:
			warn(localapi.SideMyData, localapi.WarnUnpairUnsupported, "%s's bwf cannot end a pairing (it runs an older version): your data stays on "+
				"%s's server until %s removes it by hand; this server deletes %s's data here as usual.", name, name, name, name)
		}
		switch {
		case !u.CancelRequestedAt.IsZero():
			warn(localapi.SideMyData, localapi.WarnUnpairUndoPending, "You asked %s's server to resume the pairing; waiting for its answer.", name)
		case u.CancelError != "":
			warn(localapi.SideMyData, localapi.WarnUnpairUndoPending, "%s", u.CancelError)
		}
	}
	if u.By == state.UnpairByPartner && u.Reason == state.ReasonReplaced {
		warn(localapi.SideMyData, localapi.WarnReplacedElsewhere, "%s replaced this server with another one on %s; %s's server no longer accepts this one.",
			name, fmtDate(u.At), name)
	}
}

// reportView is what the Partner view needs of the partner's report.
type reportView struct {
	lifecycle int
	unpair    *control.UnpairReport
	identity  bool
}

// copiesDone counts the sets going to p that had a complete round after
// the partner's box was replaced, of all that go there (the copies_lost
// warning, contracts §22.5.8).
func (d *Daemon) copiesDone(st *state.State, p state.Pairing) (done, total int) {
	for i := range st.Sets {
		b := &st.Sets[i]
		if !b.GoesTo(&p) {
			continue
		}
		total++
		for _, m := range b.Run.Mirrors {
			if m.PairingID == p.ID && m.LastMirroredAt.After(p.PartnerReplacedAt) {
				done++
			}
		}
	}
	return done, total
}

// ---- Alert observations of the lifecycle (contracts §22.9)

// lifecycleObservations are the pairing-wide lifecycle conditions of p.
func (d *Daemon) lifecycleObservations(st *state.State, p state.Pairing, now time.Time) []alert.Observation {
	name := p.PartnerDisplayName
	obs := []alert.Observation{
		{Key: alert.Key{Condition: alert.Unpaired}, Reading: reading(p.Unpair != nil)},
		{Key: alert.Key{Condition: alert.ReplaceWaiting}, Reading: reading(p.ReplaceCandidate != nil)},
		{Key: alert.Key{Condition: alert.RecoveryIdentityConflict}, Reading: reading(p.IdentityPush == state.IdentityConflict && p.Unpair == nil)},
	}
	if p.Unpair != nil {
		obs[0].Message = d.unpairedMessage(p, now)
	}
	if p.ReplaceCandidate != nil {
		obs[1].Message = d.replaceWaitingMessage(p)
	}
	if p.IdentityPush == state.IdentityConflict {
		obs[2].Message = fmt.Sprintf("%s's server holds a different recovery identity for your household: replacing this server at %s's will be refused. "+
			"This happens when the household key changed after the first registration; to fix it, unpair from %s and pair again.", name, name, name)
	}
	lead := d.graceLead(st) // alerts.grace_ending_lead_days (contracts §23.6.2)
	g := d.grace(p, now)
	theirs := alert.Observation{Key: alert.Key{Condition: alert.GraceEndingTheirData}, Reading: reading(!g.deleteAt.IsZero() && g.deleteAt.Sub(now) <= lead)}
	if theirs.Reading == alert.On {
		theirs.Message = fmt.Sprintf("%s's data on this server will be deleted on %s (in %s).", name, fmtDate(g.deleteAt), humanDuration(g.deleteAt.Sub(now)))
	}
	obs = append(obs, theirs)
	mine := alert.Observation{Key: alert.Key{Condition: alert.GraceEndingMyData}, Reading: alert.Unknown}
	if m := d.managerFor(p.ID); m != nil {
		if r, _, _ := m.reportSnapshot(); r != nil {
			on := p.Unpair != nil && r.Unpair != nil && r.Unpair.DeleteAt != nil && !r.Unpair.Deleted && r.Unpair.DeleteAt.Sub(now) <= lead
			mine.Reading = reading(on)
			if on {
				mine.Message = fmt.Sprintf("Your data on %s's server will be deleted on %s (in %s): restore what you need before then.",
					name, fmtDate(*r.Unpair.DeleteAt), humanDuration(r.Unpair.DeleteAt.Sub(now)))
			}
		}
	}
	if p.Unpair == nil {
		mine.Reading = alert.Off
	}
	return append(obs, mine)
}
