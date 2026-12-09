package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/rendezvous"
	"github.com/bwf/bwf/internal/state"
)

// Inviter worker backoff after a network error, 429 or 503 (contracts
// §12.2). Variables so that tests can shorten them.
var (
	inviteBackoffMin = time.Second
	inviteBackoffMax = 60 * time.Second
)

// inviteWorker is the goroutine that waits for the reply to one invite.
type inviteWorker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// inviteOutcome is a finished invite, kept in memory for outcomeTTL so that
// GET /v1/invites/{id} can report it (contracts §11.3).
type inviteOutcome struct {
	info localapi.InviteInfo
	at   time.Time
}

// createInvite is POST /v1/invites (contracts §12.2): make the invite and
// slot a message, persist the pending invite, PUT slot a, start the worker.
// The answer is the only place the invite string ever appears.
func (d *Daemon) createInvite(ctx context.Context, quota uint64) (localapi.InviteInfo, error) {
	return d.makeInvite(ctx, inviteSpec{quota: quota})
}

// inviteSpec is what an invite offers: a pair invite (replaces "") or a
// replace invite for one pairing (contracts §22.5.2).
type inviteSpec struct {
	quota         uint64
	replaces      string // pairing id of a replace invite
	withoutProof  bool
	proofRequired bool
	// check, if set, runs under the store's lock before the invite is
	// stored (the replace preconditions).
	check func(s *state.State) error
}

// makeInvite creates an invite of either kind.
func (d *Daemon) makeInvite(ctx context.Context, spec inviteSpec) (localapi.InviteInfo, error) {
	quota := spec.quota
	if quota > localapi.MaxQuota {
		return localapi.InviteInfo{}, badRequest("the quota is too large")
	}
	kind, skind := pairing.KindPair, state.KindPair
	if spec.replaces != "" {
		kind, skind = pairing.KindReplace, state.KindReplace
	}
	d.expireInvites(ctx)
	st := d.store.Get()
	if len(st.PendingInvites) >= maxPendingInvites {
		return localapi.InviteInfo{}, conflict(fmt.Sprintf("%d invites are already waiting; cancel one first (bwf invite --cancel ID)", maxPendingInvites))
	}
	if !pairing.ValidDisplayName(st.DisplayName) {
		return localapi.InviteInfo{}, badRequest("this server's display name is not valid; set one with: bwf settings --display-name NAME")
	}

	addr, _, err := d.rendezvous()
	if err != nil {
		return localapi.InviteInfo{}, err
	}
	rv := d.client(addr)
	if err := d.checkRendezvous(ctx, rv, addr); err != nil {
		return localapi.InviteInfo{}, err
	}

	inv, err := pairing.NewInvite(addr.Host, addr.Port)
	if err != nil {
		return localapi.InviteInfo{}, err
	}
	mailbox, key := pairing.DeriveInviteKeys(inv.Secret)
	share, err := pairing.NewSecretShare()
	if err != nil {
		return localapi.InviteInfo{}, err
	}
	msgA, err := pairing.SealMessage(key, mailbox, pairing.SlotA, pairing.Message{
		Kind:                 kind,
		PublicKey:            d.ownPub,
		DisplayName:          st.DisplayName,
		OfferedQuota:         quota,
		ProtoVersions:        d.protoVersions,
		KeyShare:             share.KeyShare(),
		Software:             d.software,
		ReplaceProofRequired: spec.proofRequired,
	})
	if err != nil {
		return localapi.InviteInfo{}, err
	}
	id, err := state.NewID()
	if err != nil {
		return localapi.InviteInfo{}, err
	}
	now := d.now()
	pi := state.PendingInvite{
		ID:                id,
		InviteSecret:      state.InviteSecret(inv.Secret),
		Rendezvous:        addr.String(),
		Kind:              skind,
		ReplacesPairingID: spec.replaces,
		WithoutProof:      spec.withoutProof,
		OfferedQuotaBytes: quota,
		SecretShare:       state.SecretShare(share),
		MessageA:          msgA,
		CreatedAt:         now,
		ExpiresAt:         now.Add(pairing.InviteTTL),
	}
	if err := d.store.Update(func(s *state.State) error {
		if len(s.PendingInvites) >= maxPendingInvites {
			return conflict(fmt.Sprintf("%d invites are already waiting; cancel one first (bwf invite --cancel ID)", maxPendingInvites))
		}
		if spec.check != nil {
			if err := spec.check(s); err != nil {
				return err
			}
		}
		s.PendingInvites = append(s.PendingInvites, pi)
		return nil
	}); err != nil {
		return localapi.InviteInfo{}, err
	}

	if err := rv.PutMailbox(ctx, mailbox, rendezvous.SlotA, msgA); err != nil {
		if _, _, rerr := d.removePendingInvite(id); rerr != nil {
			d.log.Warn("could not remove a failed invite", "invite", id, "err", rerr)
		}
		return localapi.InviteInfo{}, rendezvousError(err)
	}

	d.startInviteWorker(pi)
	d.log.Info("invite created", "invite", id, "quota_bytes", quota, "expires_at", pi.ExpiresAt)
	info := pendingInfo(pi)
	info.Invite = inv.SecretString()
	return info, nil
}

// checkRendezvous fetches /v1/info and checks the API version, so that the
// user gets a clear error before anything is stored.
func (d *Daemon) checkRendezvous(ctx context.Context, rv *rendezvous.Client, addr rendezvous.Address) error {
	info, err := rv.Info(ctx)
	if err != nil {
		return rendezvousError(err)
	}
	if err := info.CheckVersion(addr.HostPort()); err != nil {
		return pairingFailed(err.Error())
	}
	return nil
}

// pendingInfo describes a pending (waiting) invite, without the string.
func pendingInfo(pi state.PendingInvite) localapi.InviteInfo {
	return localapi.InviteInfo{
		ID:         pi.ID,
		Kind:       pi.Kind,
		QuotaBytes: pi.OfferedQuotaBytes,
		ExpiresAt:  pi.ExpiresAt,
		State:      localapi.InviteWaiting,
		// A replace invite names its pairing (contracts §22.11).
		Replaces:     pi.ReplacesPairingID,
		WithoutProof: pi.WithoutProof,
	}
}

// resumeInvites handles pending invites at startup (contracts §11.2 step
// 8): expired ones are removed and their mailboxes deleted; the others get
// a worker.
func (d *Daemon) resumeInvites(ctx context.Context, st *state.State) {
	now := d.now()
	for _, pi := range st.PendingInvites {
		if !now.Before(pi.ExpiresAt) {
			d.spawn(func() { d.endInvite(pi.ID, localapi.InviteExpired, "", true) })
			continue
		}
		d.startInviteWorker(pi)
	}
}

// startInviteWorker starts the goroutine that waits for an invite's reply.
func (d *Daemon) startInviteWorker(pi state.PendingInvite) {
	ctx, cancel := context.WithCancel(d.runCtx)
	w := &inviteWorker{cancel: cancel, done: make(chan struct{})}
	d.mu.Lock()
	d.invites[pi.ID] = w
	d.mu.Unlock()
	if !d.spawn(func() {
		defer close(w.done)
		defer d.forgetWorker(pi.ID, w)
		d.runInviteWorker(ctx, pi)
	}) {
		cancel()
		close(w.done)
		d.forgetWorker(pi.ID, w)
	}
}

// forgetWorker removes w from the worker table if it is still there.
func (d *Daemon) forgetWorker(id string, w *inviteWorker) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.invites[id] == w {
		delete(d.invites, id)
	}
}

// stopInviteWorker cancels an invite's worker, if any, and waits for it.
func (d *Daemon) stopInviteWorker(id string) {
	d.mu.Lock()
	w := d.invites[id]
	d.mu.Unlock()
	if w != nil {
		w.cancel()
		<-w.done
	}
}

// runInviteWorker is the inviter worker (contracts §12.2). It loops: PUT
// slot a (idempotent; recreates it if the rendezvous restarted), then
// long-poll slot b. It ends when the reply arrives, the invite expires or
// fails, or ctx ends (cancel or shutdown).
func (d *Daemon) runInviteWorker(ctx context.Context, pi state.PendingInvite) {
	rv, err := d.clientFor(pi.Rendezvous)
	if err != nil {
		d.endInvite(pi.ID, localapi.InviteFailed, "the invite's meeting point address is invalid", true)
		return
	}
	mailbox, key := pairing.DeriveInviteKeys(pairing.InviteSecret(pi.InviteSecret))
	backoff := inviteBackoffMin

	// retry waits after a transient error, honouring Retry-After. It
	// reports false if ctx ended.
	retry := func(err error) bool {
		wait := backoff
		if ra, ok := rendezvous.RetryAfter(err); ok && ra > wait {
			wait = ra
		}
		backoff = min(backoff*2, inviteBackoffMax)
		d.log.Debug("invite: meeting point error; retrying", "invite", pi.ID, "err", err, "in", wait)
		return sleep(ctx, wait)
	}

	for {
		if ctx.Err() != nil {
			return
		}
		untilExpiry := pi.ExpiresAt.Sub(d.now())
		if untilExpiry <= 0 {
			d.endInvite(pi.ID, localapi.InviteExpired, "", true)
			return
		}

		err := rv.PutMailbox(ctx, mailbox, rendezvous.SlotA, pi.MessageA)
		switch {
		case errors.Is(err, rendezvous.ErrConflict), errors.Is(err, rendezvous.ErrGone):
			d.endInvite(pi.ID, localapi.InviteFailed, "the invite was cancelled or tampered with at the meeting point", true)
			return
		case err != nil:
			if !retry(err) {
				return
			}
			continue
		}

		body, err := rv.GetMailbox(ctx, mailbox, rendezvous.SlotB, min(rendezvous.MaxWait, untilExpiry))
		switch {
		case err == nil:
			d.completeInvite(pi, mailbox, key, body)
			return
		case errors.Is(err, rendezvous.ErrNotFound):
			backoff = inviteBackoffMin // no reply yet; ask again
		case errors.Is(err, rendezvous.ErrGone):
			d.endInvite(pi.ID, localapi.InviteFailed, "the invite was cancelled or tampered with at the meeting point", true)
			return
		default:
			if !retry(err) {
				return
			}
		}
	}
}

// completeInvite handles the acceptor's reply (contracts §12.2 steps 3-8).
func (d *Daemon) completeInvite(pi state.PendingInvite, mailbox pairing.MailboxID, key pairing.PairingKey, body []byte) {
	fail := func(msg string) {
		d.log.Warn("invite failed", "invite", pi.ID, "reason", msg)
		d.endInvite(pi.ID, localapi.InviteFailed, msg, true)
	}

	msgB, err := pairing.OpenMessage(key, mailbox, pairing.SlotB, body)
	if err != nil {
		if errors.Is(err, pairing.ErrDecrypt) {
			// Someone who knows the mailbox ID wrote junk.
			fail("the reply to this invite could not be decrypted")
		} else {
			fail("the reply to this invite is invalid: " + err.Error())
		}
		return
	}
	// Single use and expiry (plan §15.7) are enforced here too: after a
	// rendezvous restart the worker's re-PUT starts a new 24 h there.
	if !d.now().Before(pi.ExpiresAt) {
		d.endInvite(pi.ID, localapi.InviteExpired, "", true)
		return
	}
	if string(msgB.Kind) != pi.Kind {
		fail(fmt.Sprintf("the reply is for a %q invite, but this is a %q invite", msgB.Kind, pi.Kind))
		return
	}
	if msgB.PublicKey == d.ownPub {
		fail("the reply came from this server itself")
		return
	}
	agreed, err := pairing.NegotiateVersion(d.protoVersions, msgB.ProtoVersions)
	if err != nil {
		fail(err.Error())
		return
	}
	if pi.Kind == state.KindReplace {
		d.completeReplace(pi, mailbox, msgB, agreed) // replace.go
		return
	}

	pairSecret, err := pairing.DerivePairSecret(pairing.SecretShare(pi.SecretShare), pairing.SlotA, msgB.KeyShare)
	if err != nil {
		fail("the reply to this invite is invalid: " + err.Error())
		return
	}
	pairingID, err := state.NewID()
	if err != nil {
		fail(err.Error())
		return
	}
	var (
		p          state.Pairing
		existing   string
		replaced   *state.Pairing // a crossed acceptor pairing this one replaces
		inviteGone bool
	)
	d.inviteMu.Lock()
	err = d.store.Update(func(s *state.State) error {
		i := pendingIndex(s, pi.ID)
		if i < 0 {
			inviteGone = true // cancelled or expired meanwhile
			return errNoChange
		}
		// A device's key is never a friend's (contracts §24.5.1).
		if msg := deviceKeyUse(s, msgB.PublicKey); msg != "" {
			existing = msg
			return errNoChange
		}
		for _, q := range s.Pairings {
			if q.PartnerPublicKey != msgB.PublicKey {
				continue
			}
			if q.Unpair != nil || !d.crossedLoser(q) {
				existing = d.alreadyPaired(q)
				return errNoChange
			}
			old := q
			replaced = &old
			// RemovePairing also strips it from every backup set's
			// destinations (contracts §19.3.2).
			s.RemovePairing(q.ID)
			break
		}
		port, err := d.nextForwarderPort(s)
		if err != nil {
			return err
		}
		p = state.Pairing{
			ID:                 pairingID,
			Kind:               state.KindPair,
			Slot:               state.SlotA,
			Rendezvous:         pi.Rendezvous,
			PartnerPublicKey:   msgB.PublicKey,
			PartnerDisplayName: msgB.DisplayName,
			PartnerSoftware:    msgB.Software,
			PairSecret:         state.PairSecret(pairSecret),
			ProtoVersion:       agreed,
			QuotaOfferedBytes:  pi.OfferedQuotaBytes,
			QuotaReceivedBytes: msgB.OfferedQuota,
			ForwarderPort:      port,
			Status:             state.StatusActive,
			CreatedAt:          d.now(),
			Hold:               state.NewHold(d.now()),
		}
		s.PendingInvites = append(s.PendingInvites[:i], s.PendingInvites[i+1:]...)
		s.Pairings = append(s.Pairings, p)
		return nil
	})
	if err == nil {
		d.recordOutcome(pi, localapi.InvitePaired, p.ID, "")
	}
	d.inviteMu.Unlock()
	switch {
	case inviteGone:
		return
	case existing != "":
		fail(existing)
		return
	case err != nil:
		fail("could not store the pairing: " + err.Error())
		return
	}

	if replaced != nil {
		// Crossed invites (contracts §12.7): retire the acceptor pairing
		// with the same box. Its peer has the same public key, so remove
		// it before adding the new one.
		d.log.Warn("this server and its friend accepted each other's invites at the same time; keeping the pairing from this server's invite",
			"partner", p.PartnerDisplayName, "replaced_partner_id", replaced.ID, "partner_id", p.ID)
		d.stopSetupRetry(replaced.ID)
		d.stopManager(replaced.ID) // also stops serving its repository: same /128 as p
		d.dropRepoDir(replaced.ID)
		if err := d.tun.RemovePeer(replaced.PartnerPublicKey); err != nil {
			d.log.Warn("could not remove a WireGuard peer", "partner", replaced.PartnerDisplayName, "err", err)
		}
	}
	if err := d.addPeer(p); err != nil {
		d.log.Error("could not add the new friend to WireGuard", "partner", p.PartnerDisplayName, "err", err)
	}
	d.deleteMailbox(pi.Rendezvous, mailbox)
	d.log.Info("paired", "invite", pi.ID, "partner", p.PartnerDisplayName,
		"public_key", p.PartnerPublicKey, "partner_id", p.ID, "slot", p.Slot)
	d.startManager(p)
}

// crossedLoser reports whether q, an existing pairing with the box that
// just answered one of our invites, is the losing half of crossed invites
// and should be replaced by the pairing from our invite (contracts §12.7).
//
// Crossed invites happen when two people invite each other and each
// accepts the other's invite before either inviter has read its reply.
// Each box then holds an acceptor (slot b) pairing made from the other's
// invite, with different pair secrets, so the tunnel can never come up.
// Both boxes settle it the same way: the pairing from the invite of the
// box with the smaller public key wins. So:
//
//   - the box with the smaller key replaces its acceptor pairing with the
//     pairing from its own invite;
//   - the box with the larger key keeps its acceptor pairing (which came
//     from the smaller key's invite) and fails its own invite as "already
//     paired".
//
// Only a pairing that has never connected is replaced. The reply's key is
// vouched for only by the invite secret, so without this condition anyone
// holding one of our invites could pose as an existing partner and
// replace a working pairing.
func (d *Daemon) crossedLoser(q state.Pairing) bool {
	return q.Slot == state.SlotB &&
		q.FirstConnectedAt.IsZero() &&
		bytes.Compare(d.ownPub[:], q.PartnerPublicKey[:]) < 0
}

// endInvite finishes an invite without a pairing: it removes the pending
// invite from state (if it is still there), records the outcome, and
// deletes its mailbox at the rendezvous (best effort). It does nothing if
// the invite is already gone, so concurrent endings are harmless.
//
// With waitDelete false the DELETE runs in the background, so that a local
// API request that noticed an expired invite does not wait on the
// rendezvous (contracts §12.2); the invite is removed and its outcome
// recorded before endInvite returns either way.
func (d *Daemon) endInvite(id, outcome, msg string, waitDelete bool) bool {
	d.inviteMu.Lock()
	pi, ok, err := d.removePendingInvite(id)
	if ok {
		d.recordOutcome(pi, outcome, "", msg)
	}
	d.inviteMu.Unlock()
	if err != nil {
		d.log.Warn("could not remove an invite", "invite", id, "err", err)
		return false
	}
	if !ok {
		return false
	}
	mailbox, _ := pairing.DeriveInviteKeys(pairing.InviteSecret(pi.InviteSecret))
	if waitDelete {
		d.deleteMailbox(pi.Rendezvous, mailbox)
	} else {
		d.spawn(func() { d.deleteMailbox(pi.Rendezvous, mailbox) })
	}
	if outcome != localapi.InviteFailed { // failures are logged by the caller
		d.log.Info("invite ended", "invite", id, "outcome", outcome)
	}
	return true
}

// pendingInvite returns a pending invite from state.
func (d *Daemon) pendingInvite(id string) (state.PendingInvite, bool) {
	st := d.store.Get()
	if i := pendingIndex(st, id); i >= 0 {
		return st.PendingInvites[i], true
	}
	return state.PendingInvite{}, false
}

// removePendingInvite removes a pending invite from state and returns it.
// ok is false if it was not there.
func (d *Daemon) removePendingInvite(id string) (pi state.PendingInvite, ok bool, err error) {
	err = d.store.Update(func(s *state.State) error {
		i := pendingIndex(s, id)
		if i < 0 {
			return errNoChange
		}
		pi, ok = s.PendingInvites[i], true
		s.PendingInvites = append(s.PendingInvites[:i], s.PendingInvites[i+1:]...)
		return nil
	})
	if errors.Is(err, errNoChange) {
		err = nil
	}
	return pi, ok, err
}

func pendingIndex(s *state.State, id string) int {
	for i := range s.PendingInvites {
		if s.PendingInvites[i].ID == id {
			return i
		}
	}
	return -1
}

// deleteMailbox deletes a mailbox, best effort, up to 3 tries of at most
// 10 s each. If it fails the mailbox expires at the rendezvous within 24 h
// anyway. It runs under the daemon's run context, not the caller's, so
// that it still runs while an invite worker is being stopped, and stops
// at shutdown.
func (d *Daemon) deleteMailbox(rvAddr string, mailbox pairing.MailboxID) {
	rv, err := d.clientFor(rvAddr)
	if err != nil {
		return
	}
	for try := 0; try < 3; try++ {
		cctx, cancel := context.WithTimeout(d.runCtx, 10*time.Second)
		err = rv.DeleteMailbox(cctx, mailbox)
		cancel()
		if err == nil {
			return
		}
		if !sleep(d.runCtx, time.Duration(try+1)*200*time.Millisecond) {
			return
		}
	}
	d.log.Warn("could not delete an invite's mailbox at the meeting point; it expires there within 24 hours", "err", err)
}

// recordOutcome remembers a finished invite for outcomeTTL.
func (d *Daemon) recordOutcome(pi state.PendingInvite, outcome, partnerID, msg string) {
	info := pendingInfo(pi)
	info.State = outcome
	info.PartnerID = partnerID
	info.Error = msg
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outcomes[pi.ID] = inviteOutcome{info: info, at: time.Now()}
	for id, o := range d.outcomes {
		if time.Since(o.at) > outcomeTTL {
			delete(d.outcomes, id)
		}
	}
}

// inviteInfo returns the current state of an invite: waiting (from state)
// or its outcome (from memory). ok is false if it is unknown.
func (d *Daemon) inviteInfo(ctx context.Context, id string) (localapi.InviteInfo, bool) {
	d.expireInvites(ctx)
	d.inviteMu.Lock()
	defer d.inviteMu.Unlock()
	st := d.store.Get()
	if i := pendingIndex(st, id); i >= 0 {
		return pendingInfo(st.PendingInvites[i]), true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	o, ok := d.outcomes[id]
	return o.info, ok
}

// cancelReadTimeout bounds cancelInvite's last look at the mailbox.
var cancelReadTimeout = 10 * time.Second

// cancelInvite is DELETE /v1/invites/{id}.
//
// Before it deletes the mailbox it reads slot b once (contracts §12.2):
// if the partner has already replied, its box has already stored the
// pairing, and deleting the mailbox unread would leave that box paired
// with nobody. The reply is then completed like any other, and the
// cancel answers 409 naming the partner.
func (d *Daemon) cancelInvite(ctx context.Context, id string) error {
	d.stopInviteWorker(id)
	if pi, ok := d.pendingInvite(id); ok {
		mailbox, key := pairing.DeriveInviteKeys(pairing.InviteSecret(pi.InviteSecret))
		if rv, err := d.clientFor(pi.Rendezvous); err == nil {
			rctx, cancel := context.WithTimeout(ctx, cancelReadTimeout)
			body, err := rv.GetMailbox(rctx, mailbox, rendezvous.SlotB, 0)
			cancel()
			if err == nil {
				d.completeInvite(pi, mailbox, key, body)
			}
		}
	}
	if d.endInvite(id, localapi.InviteCancelled, "", true) {
		return nil
	}
	d.mu.Lock()
	o, ok := d.outcomes[id]
	d.mu.Unlock()
	if !ok {
		return notFound("unknown invite (finished, or bwfd restarted)")
	}
	if o.info.State == localapi.InviteConfirmNeeded {
		name := "the friend"
		if p, ok := d.store.Get().Pairing(o.info.Replaces); ok {
			name = p.PartnerDisplayName
		}
		return conflict("this invite has already been used: " + name + "'s new server is waiting for your confirmation")
	}
	if o.info.State == localapi.InvitePaired {
		name := "the friend"
		if p, ok := d.store.Get().Pairing(o.info.PartnerID); ok {
			name = p.PartnerDisplayName
		}
		return conflict("this invite has already been used: " + name + " accepted it and is now paired with this server")
	}
	return conflict("this invite has already ended (" + o.info.State + ")")
}

// expireInvites ends every pending invite whose expiry has passed (plan
// §15.7). It runs every 30 s, and before the local API reads or creates
// invites, so that an injected clock takes effect at once in tests.
func (d *Daemon) expireInvites(ctx context.Context) {
	now := d.now()
	for _, pi := range d.store.Get().PendingInvites {
		if now.Before(pi.ExpiresAt) {
			continue
		}
		d.stopInviteWorker(pi.ID)
		d.endInvite(pi.ID, localapi.InviteExpired, "", false)
	}
}

// inviteSweepLoop runs expireInvites periodically.
func (d *Daemon) inviteSweepLoop(ctx context.Context) {
	for sleep(ctx, inviteSweepInterval) {
		d.expireInvites(ctx)
	}
}
