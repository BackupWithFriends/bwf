package daemon

// Replace device (contracts §22.5) on the friend's box: the replace
// invite, the candidate, confirm and decline (the swap), block; and the
// recovery identity's registration (§22.4.2) and the control report's
// lifecycle fields (§22.7.4).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/alert"
	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/household"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/tunnel"
)

// ---- Control API (the storer's side)

// The control server's lifecycle handlers; nil plays an older box
// (Config.LifecycleUnsupported).
func (d *Daemon) lifecycleFunc(f func(string) (control.UnpairReport, error)) func(string) (control.UnpairReport, error) {
	if d.cfg.LifecycleUnsupported {
		return nil
	}
	return f
}

func (d *Daemon) cancelUnpairFunc() func(string) (bool, error) {
	if d.cfg.LifecycleUnsupported {
		return nil
	}
	return d.controlCancelUnpair
}

func (d *Daemon) registerIdentityFunc() func(string, []byte) (control.IdentityReport, error) {
	if d.cfg.LifecycleUnsupported {
		return nil
	}
	return d.controlRegisterIdentity
}

// controlRegisterIdentity handles POST /v1/recovery-identity: the
// partner's identity is stored once and never changed (contracts §22.4.2).
func (d *Daemon) controlRegisterIdentity(pid string, pub []byte) (control.IdentityReport, error) {
	var (
		stored   state.PartnerIdentity
		name     string
		new      bool
		conflict bool
		dropped  bool
		edges    []lcEdge
	)
	now := d.now().UTC()
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(pid)
		if !ok {
			return errPairingGone
		}
		name = p.PartnerDisplayName
		if p.Unpair != nil {
			return control.ErrUnpaired
		}
		if p.PartnerIdentity != nil {
			stored = *p.PartnerIdentity
			if !bytes.Equal(stored.PublicKey[:], pub) {
				conflict = true
			}
			return errNoChange
		}
		stored = state.PartnerIdentity{RegisteredAt: now}
		copy(stored.PublicKey[:], pub)
		p.PartnerIdentity = &stored
		new = true
		if c := p.ReplaceCandidate; c != nil && c.Proof != state.ProofVerified {
			// A candidate without a proof can no longer be confirmed
			// (proofStillValid): drop it.
			p.ReplaceCandidate = nil
			var err error
			edges, err = applyAlertEdges(s, p, clearAlerts(p, func(c string) bool { return c == alert.ReplaceWaiting }), now,
				fmt.Sprintf("Resolved: %s's server registered its recovery identity; the replacement without a recovery sheet check is dropped.", name))
			if err != nil {
				return err
			}
			dropped = true
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return control.IdentityReport{}, err
	}
	if conflict {
		d.mu.Lock()
		first := !d.identityWarned[pid]
		d.identityWarned[pid] = true
		d.mu.Unlock()
		if first {
			d.log.Warn("the friend tried to register another recovery identity; the first one is kept", "partner", name, "partner_id", pid)
			d.event(evReplace, pid, name, "%s's server tried to register a different recovery identity; the first one is kept.", name)
		}
		return control.IdentityReport{}, control.ErrIdentityConflict
	}
	if new {
		d.event(evReplace, pid, name, "%s's server registered its recovery identity.", name)
	}
	if dropped {
		d.reportEdges(edges)
		d.event(evReplace, pid, name, "The waiting replacement of %s's server, made without a recovery sheet check, is dropped: %s's server "+
			"registered its recovery identity. A new replacement must prove the sheet.", name, name)
	}
	return control.IdentityReport{PublicKey: slices.Clone(stored.PublicKey[:]), RegisteredAt: stored.RegisteredAt}, nil
}

// lifecycleStatus adds the lifecycle fields to a control status answer
// about pairing p's area here.
func (d *Daemon) lifecycleStatus(p state.Pairing, now time.Time, resp *control.StatusResponse) {
	if d.cfg.LifecycleUnsupported {
		return
	}
	resp.Lifecycle = control.Lifecycle
	resp.Unpair = d.unpairReport(p, now)
	if u := p.Unpair; u != nil && u.By == state.UnpairByMe && !u.CancelRequestedAt.IsZero() && u.DeletedAt.IsZero() {
		// This box is asking to undo its unpair: the report does not tell
		// of it meanwhile, as no POST /v1/unpair is sent (contracts
		// §22.3.7), so a partner that never learned it is never told.
		resp.Unpair = nil
	}
	if resp.Unpair != nil {
		for i := range resp.Repositories {
			resp.Repositories[i].GraceUntil = resp.Unpair.DeleteAt
		}
	}
	if id := p.PartnerIdentity; id != nil {
		resp.RecoveryIdentity = &control.IdentityReport{PublicKey: slices.Clone(id.PublicKey[:]), RegisteredAt: id.RegisteredAt}
	}
}

// ---- The replace invite (contracts §22.5.2)

// proofStillValid refuses a candidate that did not prove the recovery
// sheet on a pairing that has a registered recovery identity now: a
// registered identity can never be skipped (contracts §22.5.2), also when
// it was registered after the replace invite was made.
func proofStillValid(p *state.Pairing) error {
	if p.PartnerIdentity != nil && p.ReplaceCandidate != nil && p.ReplaceCandidate.Proof != state.ProofVerified {
		return conflict(fmt.Sprintf("%s's server registered its recovery identity after this replacement arrived, and the new server did not prove "+
			"that it holds %s's recovery sheet: decline it, and make a new replace invite", p.PartnerDisplayName, p.PartnerDisplayName))
	}
	return nil
}

// canReplace reports why pairing p cannot be replaced now, or nil.
func canReplace(p *state.Pairing) error {
	name := p.PartnerDisplayName
	if u := p.Unpair; u != nil {
		switch {
		case u.By == state.UnpairByMe:
			return conflict(fmt.Sprintf("you ended the pairing with %s; undo it first (bwf unpair %s --undo)", name, name))
		case !u.ApprovedAt.IsZero(), !u.DeletedAt.IsZero():
			return conflict(fmt.Sprintf("%s's data here was deleted; pair with %s's new server instead", name, name))
		}
	}
	return nil
}

// replaceInvite is POST /v1/partners/{ref}/replace.
func (d *Daemon) replaceInvite(ctx context.Context, id string, withoutProof bool) (localapi.InviteInfo, error) {
	st := d.store.Get()
	p, ok := st.Pairing(id)
	if !ok {
		return localapi.InviteInfo{}, notFound("no such friend")
	}
	if err := canReplace(p); err != nil {
		return localapi.InviteInfo{}, err
	}
	name := p.PartnerDisplayName
	hasIdentity := p.PartnerIdentity != nil
	switch {
	case hasIdentity && withoutProof:
		return localapi.InviteInfo{}, badRequest(fmt.Sprintf("%s's server registered a recovery identity: the new server must prove it holds the recovery sheet", name))
	case !hasIdentity && !withoutProof:
		return localapi.InviteInfo{}, conflict(fmt.Sprintf("%s's old server never registered a recovery identity with this server (it had no recovery sheet, "+
			"ran an older bwf, or was lost before it could), so bwf cannot check that the new server holds %s's sheet. Continue only if %s "+
			"is on the phone with you, and compare the six words before you confirm.", name, name, name))
	}
	info, err := d.makeInvite(ctx, inviteSpec{
		quota: p.QuotaOfferedBytes, replaces: id, withoutProof: withoutProof, proofRequired: hasIdentity,
		check: func(s *state.State) error {
			q, ok := s.Pairing(id)
			if !ok {
				return notFound("no such friend")
			}
			if err := canReplace(q); err != nil {
				return err
			}
			if q.ReplaceCandidate != nil || slices.ContainsFunc(s.PendingInvites, func(pi state.PendingInvite) bool { return pi.ReplacesPairingID == id }) {
				return conflict("a replacement is already in progress: confirm or decline the waiting replacement first, or cancel its invite")
			}
			return nil
		},
	})
	if err != nil {
		return localapi.InviteInfo{}, err
	}
	how := "with a recovery sheet check"
	if withoutProof {
		how = "WITHOUT a recovery sheet check"
	}
	d.event(evReplace, id, name, "Made an invite to replace %s's server (%s).", name, how)
	return info, nil
}

// ---- The reply (contracts §22.5.4)

// completeReplace handles the new box's reply to a replace invite: it is
// checked (the proof too), and stored as the pairing's candidate.
func (d *Daemon) completeReplace(pi state.PendingInvite, mailbox pairing.MailboxID, msgB pairing.Message, agreed int) {
	st := d.store.Get()
	p, ok := st.Pairing(pi.ReplacesPairingID)
	name := "the friend"
	if ok {
		name = p.PartnerDisplayName
	}
	fail := func(msg string) {
		d.log.Warn("replace invite failed", "invite", pi.ID, "partner", name, "reason", msg)
		d.event(evReplace, pi.ReplacesPairingID, name, "The replacement was refused: %s.", msg)
		d.endInvite(pi.ID, localapi.InviteFailed, msg, true)
	}
	if !ok {
		fail("the pairing no longer exists")
		return
	}
	if err := canReplace(p); err != nil {
		fail(err.Error())
		return
	}
	if msgB.PublicKey == p.PartnerPublicKey {
		fail("the reply came from " + name + "'s current server, not a new one")
		return
	}
	for _, q := range st.Pairings {
		if q.PartnerPublicKey == msgB.PublicKey || (q.ReplaceCandidate != nil && q.ReplaceCandidate.PublicKey == msgB.PublicKey) {
			fail("the new server is already paired with this server")
			return
		}
	}
	shareA := pairing.SecretShare(pi.SecretShare).KeyShare()
	proof := state.ProofNone
	if id := p.PartnerIdentity; id != nil {
		tr := pairing.ReplaceTranscript(mailbox, d.ownPub, shareA, msgB.PublicKey, msgB.KeyShare)
		if len(msgB.ReplaceProof) == 0 || !household.VerifyProof(id.PublicKey[:], tr, msgB.ReplaceProof) {
			fail(fmt.Sprintf("the new server could not prove that it holds %s's recovery sheet; nothing was changed", name))
			return
		}
		proof = state.ProofVerified
	} else if !pi.WithoutProof {
		// Defensive: an invite is made without without_proof only when
		// the pairing has an identity, and an identity is never removed,
		// so this branch cannot be reached today. It stays so that a
		// future change cannot turn "no identity" into "no check".
		fail("this invite needs a recovery sheet check, but there is nothing to check it against")
		return
	}
	pairSecret, err := pairing.DerivePairSecret(pairing.SecretShare(pi.SecretShare), pairing.SlotA, msgB.KeyShare)
	if err != nil {
		fail("the reply to this invite is invalid: " + err.Error())
		return
	}
	now := d.now()
	var (
		edges      []lcEdge
		inviteGone bool
	)
	d.inviteMu.Lock()
	err = d.store.Update(func(s *state.State) error {
		i := pendingIndex(s, pi.ID)
		if i < 0 {
			inviteGone = true
			return errNoChange
		}
		q, ok := s.Pairing(pi.ReplacesPairingID)
		if !ok {
			return errPairingGone
		}
		if err := canReplace(q); err != nil {
			return err
		}
		if proof != state.ProofVerified && q.PartnerIdentity != nil {
			return conflict(fmt.Sprintf("%s's server registered its recovery identity meanwhile; the new server did not prove that it holds %s's "+
				"recovery sheet; nothing was changed", name, name))
		}
		s.PendingInvites = slices.Delete(s.PendingInvites, i, i+1)
		q.ReplaceCandidate = &state.ReplaceCandidate{
			PublicKey: msgB.PublicKey, DisplayName: msgB.DisplayName, Software: msgB.Software,
			PairSecret: state.PairSecret(pairSecret), ProtoVersion: agreed, QuotaReceivedBytes: msgB.OfferedQuota,
			Rendezvous: pi.Rendezvous, ReceivedAt: now.UTC(), Proof: proof,
		}
		var err error
		edges, err = applyAlertEdges(s, q, []alert.Observation{{Key: alert.Key{Condition: alert.ReplaceWaiting}, Reading: alert.On,
			Message: d.replaceWaitingMessage(*q)}}, now, "")
		return err
	})
	if err == nil {
		info := pendingInfo(pi)
		info.State = localapi.InviteConfirmNeeded
		d.mu.Lock()
		d.outcomes[pi.ID] = inviteOutcome{info: info, at: time.Now()}
		d.mu.Unlock()
	}
	d.inviteMu.Unlock()
	switch {
	case inviteGone:
		return
	case err != nil:
		fail(err.Error())
		return
	}
	d.deleteMailbox(pi.Rendezvous, mailbox)
	d.reportEdges(edges)
	checked := "its recovery sheet proof was checked"
	if proof == state.ProofNone {
		checked = "WITHOUT a recovery sheet check"
	}
	d.log.Info("a replacement server is waiting for confirmation", "partner", name, "candidate_key", msgB.PublicKey, "proof", proof)
	d.event(evReplace, p.ID, name, "%s's new server (%q, key %s) answered the replace invite (%s). Compare the six words and confirm it.",
		name, msgB.DisplayName, msgB.PublicKey, checked)
}

// replaceWaitingMessage is the replace_waiting alert's text.
func (d *Daemon) replaceWaitingMessage(p state.Pairing) string {
	c := p.ReplaceCandidate
	phrase, _ := pairing.VerificationPhrase(d.ownPub, c.PublicKey)
	name := p.PartnerDisplayName
	return fmt.Sprintf("%s's new server (%q) is waiting for you to confirm the replacement. Compare the six words with %s: %s. Confirm or decline before %s.",
		name, c.DisplayName, name, phrase, fmtDate(c.ReceivedAt.Add(d.timing.ReplaceConfirm)))
}

// dropCandidate removes pairing id's candidate (if its key is still key)
// and clears replace_waiting with msg.
func (d *Daemon) dropCandidate(id string, key tunnel.PublicKey, msg string) (bool, error) {
	var edges []lcEdge
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok || q.ReplaceCandidate == nil || q.ReplaceCandidate.PublicKey != key {
			return errNoChange
		}
		q.ReplaceCandidate = nil
		var err error
		edges, err = applyAlertEdges(s, q, clearAlerts(q, func(c string) bool { return c == alert.ReplaceWaiting }), d.now(), msg)
		return err
	})
	if errors.Is(err, errNoChange) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	d.reportEdges(edges)
	return true, nil
}

// expireCandidate drops a candidate that waited Timing.ReplaceConfirm.
func (d *Daemon) expireCandidate(id string, key tunnel.PublicKey) {
	p, _ := d.store.Get().Pairing(id)
	if ok, err := d.dropCandidate(id, key, "Resolved: the replacement was not confirmed in time."); err != nil {
		d.log.Warn("could not drop an expired replacement", "err", err)
	} else if ok && p != nil {
		d.event(evReplace, id, p.PartnerDisplayName, "The replacement of %s's server was not confirmed in time and was dropped.", p.PartnerDisplayName)
	}
}

// declineReplace is POST /v1/partners/{ref}/replace/decline.
func (d *Daemon) declineReplace(id string) error {
	p, ok := d.store.Get().Pairing(id)
	if !ok {
		return notFound("no such friend")
	}
	if p.ReplaceCandidate == nil {
		return conflict("no replacement is waiting for " + p.PartnerDisplayName)
	}
	if _, err := d.dropCandidate(id, p.ReplaceCandidate.PublicKey, "Resolved: you declined the replacement."); err != nil {
		return err
	}
	d.event(evReplace, id, p.PartnerDisplayName, "You declined the replacement of %s's server.", p.PartnerDisplayName)
	return nil
}

// ---- The swap (contracts §22.5.5)

// confirmReplace is POST /v1/partners/{ref}/replace/confirm: the new box
// takes the pairing over in one write.
func (d *Daemon) confirmReplace(id, publicKey string, wordsMatch bool) error {
	if publicKey == "" || !wordsMatch {
		return badRequest("public_key and words_match: true are required")
	}
	st := d.store.Get()
	p, ok := st.Pairing(id)
	if !ok {
		return notFound("no such friend")
	}
	c := p.ReplaceCandidate
	switch {
	case c == nil:
		return conflict("no replacement is waiting for " + p.PartnerDisplayName)
	case !d.now().Before(c.ReceivedAt.Add(d.timing.ReplaceConfirm)):
		return conflict("the replacement waited too long and has expired; make a new replace invite")
	case c.PublicKey.String() != strings.TrimSpace(publicKey):
		return conflict("the waiting replacement has another key than the one you confirmed; look again")
	}
	if err := proofStillValid(p); err != nil {
		return err
	}
	old := *p
	name := old.PartnerDisplayName
	// The old manager stops first: nothing may publish at the old pair_id
	// after the retired blob.
	d.stopSetupRetry(id)
	d.stopManager(id)
	now := d.now()
	var (
		edges []lcEdge
		after state.Pairing
	)
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok || q.ReplaceCandidate == nil || q.ReplaceCandidate.PublicKey != c.PublicKey {
			return conflict("the replacement changed meanwhile; look again")
		}
		// Checked again under the write: the pairing's data here may have
		// been deleted, or its identity registered, since the candidate
		// arrived (contracts §22.3.4, §22.5.2).
		if err := canReplace(q); err != nil {
			return err
		}
		if err := proofStillValid(q); err != nil {
			return err
		}
		rb, err := retiredBlob(*q, pairing.RetiredReplaced, now)
		if err != nil {
			return err
		}
		s.RetiredBlobs = appendRetired(s.RetiredBlobs, rb)
		if q.Unpair != nil {
			_, es, err := d.resumePairing(s, q, now, fmt.Sprintf("Resolved: %s's server was replaced; the pairing is active again.", name))
			if err != nil {
				return err
			}
			edges = append(edges, es...)
		}
		es, err := swapPairing(s, q, now, fmt.Sprintf("Resolved: %s's server was replaced; checking again.", name))
		if err != nil {
			return err
		}
		edges = append(edges, es...)
		after = *q
		return nil
	})
	if err != nil {
		// Nothing changed: the old pairing runs on.
		if q, ok := d.store.Get().Pairing(id); ok {
			d.startManager(*q)
		}
		return err
	}
	if old.BlockedAt.IsZero() {
		if err := d.tun.RemovePeer(old.PartnerPublicKey); err != nil {
			d.log.Warn("could not remove the replaced server's WireGuard peer", "partner", name, "err", err)
		}
	}
	if err := d.addPeer(after); err != nil {
		d.log.Error("could not add the new server to WireGuard", "partner", name, "err", err)
	}
	// The set copies on the old box are gone: the mirror's live state
	// for this friend starts again.
	d.runner.mu.Lock()
	for _, l := range d.runner.sets {
		delete(l.mirrors, id)
	}
	d.runner.mu.Unlock()
	// The removal notices' rate bound counted the old box's ids.
	d.forgetRemovalSlots(id)
	d.startManager(after)
	d.kickRetired()
	d.reportEdges(edges)
	d.log.Info("friend server replaced", "partner", name, "partner_id", id, "old_key", old.PartnerPublicKey, "new_key", after.PartnerPublicKey)
	d.event(evReplace, id, name, "%s's server was replaced by %q. %s's old server can no longer connect.", name, c.DisplayName, name)
	d.wakeAlertCheck()
	return nil
}

// swapPairing moves pairing p to its candidate in the state being written
// (contracts §22.5.5): the §12.4 fields from the candidate; the hold, the
// identity and Alice's data here kept; this box's copies on the lost box
// reset.
func swapPairing(s *state.State, p *state.Pairing, now time.Time, cleared string) ([]lcEdge, error) {
	c := p.ReplaceCandidate
	p.PartnerPublicKey, p.PairSecret = c.PublicKey, c.PairSecret
	p.Slot, p.Rendezvous = state.SlotA, c.Rendezvous
	p.PartnerDisplayName, p.PartnerSoftware = c.DisplayName, c.Software
	p.ProtoVersion, p.QuotaReceivedBytes = c.ProtoVersion, c.QuotaReceivedBytes
	p.PartnerBlobCounter, p.OurBlobCounter = 0, 0
	p.FirstConnectedAt = time.Time{}
	p.Setup = nil
	// This box's data on the lost box is gone: its sets start again there
	// (my_data/default is kept, so a bring-your-own repository's
	// not_initialized_my_data fires).
	p.Health.InitializedSeen = slices.DeleteFunc(p.Health.InitializedSeen, func(k string) bool {
		return strings.HasPrefix(k, localapi.SideMyData+"/") && k != localapi.SideMyData+"/"+defaultRepo
	})
	for i := range s.Sets {
		s.Sets[i].Run.Mirrors = slices.DeleteFunc(s.Sets[i].Run.Mirrors, func(m state.SetMirror) bool { return m.PairingID == p.ID })
	}
	// What this box learned from the lost box about its own data there
	// goes with it (contracts §22.5.5, §23.2.5): the new box keeps its
	// own removal ids, starting at 1, and its own set limit. Keeping the
	// old box's last removal id would make every notice of the new box
	// look already learned, so the friend would never be told.
	p.PartnerRemoval, p.PartnerMaxSets = nil, 0
	p.Health.LastSeenAt = now.UTC()
	p.BlockedAt, p.ReplaceCandidate, p.PartnerReplacedAt = time.Time{}, nil, now.UTC()
	obs := clearAlerts(p, func(cond string) bool {
		return cond == alert.Unreachable || cond == alert.SnapshotOld || alertSide(cond) == localapi.SideMyData || cond == alert.ReplaceWaiting ||
			cond == alert.QuotaMyData || cond == alert.HoldBurstMyData
	})
	return applyAlertEdges(s, p, obs, now, cleared)
}

// ---- Block (contracts §22.5.9)

// block is POST /v1/partners/{ref}/block.
func (d *Daemon) block(id string) error {
	p, ok := d.store.Get().Pairing(id)
	if !ok {
		return notFound("no such friend")
	}
	name := p.PartnerDisplayName
	switch {
	case !p.BlockedAt.IsZero():
		return conflict(name + "'s server is already blocked")
	case p.Unpair != nil:
		return conflict(fmt.Sprintf("the pairing with %s has ended", name))
	}
	now := d.now()
	var edges []lcEdge
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok || !q.BlockedAt.IsZero() {
			return errNoChange
		}
		q.BlockedAt = now.UTC()
		var err error
		edges, err = applyAlertEdges(s, q, clearAlerts(q, func(cond string) bool {
			return cond == alert.Unreachable || cond == alert.SnapshotOld || alertSide(cond) == localapi.SideMyData && cond != alert.HoldBurstMyData ||
				cond == alert.QuotaMyData
		}), now, fmt.Sprintf("Resolved: you blocked %s's server.", name))
		return err
	})
	if errors.Is(err, errNoChange) {
		return conflict(name + "'s server is already blocked")
	}
	if err != nil {
		return err
	}
	d.stopManager(id)
	if err := d.tun.RemovePeer(p.PartnerPublicKey); err != nil {
		d.log.Warn("could not remove a blocked server's WireGuard peer", "partner", name, "err", err)
	}
	if q, ok := d.store.Get().Pairing(id); ok {
		d.startManager(*q) // blocked mode: storage and one empty blob
	}
	d.reportEdges(edges)
	d.log.Warn("friend server blocked", "partner", name, "partner_id", id)
	d.event(evReplace, id, name, "You blocked %s's server. Its data here is kept.", name)
	d.wakeAlertCheck()
	return nil
}

// unblock is POST /v1/partners/{ref}/unblock.
func (d *Daemon) unblock(id string) error {
	p, ok := d.store.Get().Pairing(id)
	if !ok {
		return notFound("no such friend")
	}
	if p.BlockedAt.IsZero() {
		return conflict(p.PartnerDisplayName + "'s server is not blocked")
	}
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok || q.BlockedAt.IsZero() {
			return errNoChange
		}
		q.BlockedAt = time.Time{}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return err
	}
	q, ok := d.store.Get().Pairing(id)
	if !ok {
		return nil
	}
	d.stopManager(id)
	if err := d.addPeer(*q); err != nil {
		d.log.Error("could not add the unblocked server to WireGuard", "partner", q.PartnerDisplayName, "err", err)
	}
	d.startManager(*q)
	d.event(evReplace, id, q.PartnerDisplayName, "You unblocked %s's server.", q.PartnerDisplayName)
	return nil
}

// ---- Accepting a replace invite on the new box (contracts §22.5.3)

// replaceProof prepares the proof of a replace invite's reply: with a
// household key, the identity for the inviter's key signs the transcript
// once msgB's key share is known (sign); without one, the accept must be
// allowed without a proof. It runs before slot b is written.
func (d *Daemon) replaceProof(st *state.State, msgA pairing.Message, withoutProof bool) (sign func(mailbox pairing.MailboxID, shareB pairing.KeyShare) []byte, err error) {
	hk, kerr := householdKey(st)
	if kerr != nil {
		if msgA.ReplaceProofRequired {
			return nil, conflict(fmt.Sprintf("This is a replace invite from %s. %s's server needs your recovery sheet: import it first "+
				"(bwf recovery import, or Recover in the web UI), then accept this invite again; it stays valid for 24 hours after %s made it.",
				msgA.DisplayName, msgA.DisplayName, msgA.DisplayName))
		}
		if !withoutProof {
			return nil, conflict(fmt.Sprintf("%s's server cannot check your recovery sheet; continue only while you are on the phone with %s "+
				"(accept with --without-proof).", msgA.DisplayName, msgA.DisplayName))
		}
		return nil, nil
	}
	_, key, err := household.RecoveryIdentity(hk, msgA.PublicKey)
	if err != nil {
		return nil, err
	}
	return func(mailbox pairing.MailboxID, shareB pairing.KeyShare) []byte {
		return key.Sign(pairing.ReplaceTranscript(mailbox, msgA.PublicKey, msgA.KeyShare, d.ownPub, shareB))
	}, nil
}
