package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/rendezvous"
	"github.com/backupwithfriends/bwf/internal/state"
)

// Background retry of the acceptor's slot b PUT (contracts §12.3).
// Variables so that tests can shorten them.
var (
	setupRetryMin = 30 * time.Second
	setupRetryMax = 5 * time.Minute
	setupGiveUp   = 24 * time.Hour
)

// Acceptor error messages (contracts §12.3). Tests match on parts of them.
const (
	msgInviteNotFound = "invite not found: it may have expired (invites last 24 hours), been cancelled, or the meeting point may have restarted; ask for a new invite"
	msgInviteUsed     = "this invite has already been used or cancelled, or it has expired"
	msgInviteTaken    = "this invite has already been used by another server"
)

// accept is POST /v1/accept (contracts §12.3). The exchange is synchronous:
// read slot a, check it, persist the pairing, PUT slot b. The connectivity
// check then runs in the background.
func (d *Daemon) accept(ctx context.Context, inviteStr string, quota uint64) (localapi.Partner, error) {
	return d.acceptWith(ctx, localapi.AcceptRequest{Invite: inviteStr, QuotaBytes: quota})
}

// acceptWith is POST /v1/accept with every field of the request (M7:
// without_proof for a replace invite, contracts §22.5.3).
func (d *Daemon) acceptWith(ctx context.Context, req localapi.AcceptRequest) (localapi.Partner, error) {
	inviteStr, quota := req.Invite, req.QuotaBytes
	d.acceptMu.Lock()
	defer d.acceptMu.Unlock()

	if quota > localapi.MaxQuota {
		return localapi.Partner{}, badRequest("the quota is too large")
	}
	// 1. Parse. The error messages never contain the secret.
	inv, err := pairing.ParseInvite(inviteStr)
	if err != nil {
		msg := err.Error()
		if errors.Is(err, pairing.ErrNotInvite) {
			if _, derr := pairing.ParseDeviceCode(inviteStr); derr == nil {
				// A device code typed on the box (contracts §29).
				msg += ". A connection code is entered on the client (bwf connect)."
			}
		}
		return localapi.Partner{}, pairingFailed(msg)
	}
	st := d.store.Get()
	if !pairing.ValidDisplayName(st.DisplayName) {
		return localapi.Partner{}, badRequest("this server's display name is not valid; set one with: bwf settings --display-name NAME")
	}

	// 2. Where to meet: https at the invite's host, unless our own
	// rendezvous is exactly http://<same host>:<same port> (§3.3).
	addr := d.inviteAddress(inv)
	rv := d.client(addr)
	if err := d.checkRendezvous(ctx, rv, addr); err != nil {
		return localapi.Partner{}, err
	}

	// 3. Read slot a, without waiting.
	mailbox, key := pairing.DeriveInviteKeys(inv.Secret)
	bodyA, err := rv.GetMailbox(ctx, mailbox, rendezvous.SlotA, 0)
	switch {
	case errors.Is(err, rendezvous.ErrNotFound):
		return localapi.Partner{}, pairingFailed(msgInviteNotFound)
	case errors.Is(err, rendezvous.ErrGone):
		return localapi.Partner{}, pairingFailed(msgInviteUsed)
	case err != nil:
		return localapi.Partner{}, rendezvousError(err)
	}

	// 4. Open it.
	msgA, err := pairing.OpenMessage(key, mailbox, pairing.SlotA, bodyA)
	if err != nil {
		if errors.Is(err, pairing.ErrDecrypt) {
			return localapi.Partner{}, pairingFailed("could not read the invite's message; check that the whole invite string was copied")
		}
		return localapi.Partner{}, pairingFailed("the invite's message is invalid: " + err.Error())
	}

	// 5. Check who made it.
	if msgA.PublicKey == d.ownPub {
		return localapi.Partner{}, pairingFailed("this invite was made by this server")
	}
	for _, p := range st.Pairings {
		if p.PartnerPublicKey == msgA.PublicKey {
			msg := d.alreadyPaired(p)
			if msgA.Kind == pairing.KindReplace {
				msg += "; replace is for setting up a new server"
			}
			return localapi.Partner{}, conflict(msg)
		}
	}

	// A replace invite: the recovery sheet's proof, or the explicit
	// choice to go without one (contracts §22.5.3), before anything is
	// written.
	var sign func(pairing.MailboxID, pairing.KeyShare) []byte
	if msgA.Kind == pairing.KindReplace {
		if sign, err = d.replaceProof(st, msgA, req.WithoutProof); err != nil {
			return localapi.Partner{}, err
		}
	}

	// 6. Our reply.
	share, err := pairing.NewSecretShare()
	if err != nil {
		return localapi.Partner{}, err
	}
	reply := pairing.Message{
		Kind:          msgA.Kind,
		PublicKey:     d.ownPub,
		DisplayName:   st.DisplayName,
		OfferedQuota:  quota,
		ProtoVersions: d.protoVersions,
		KeyShare:      share.KeyShare(),
		Software:      d.software,
	}
	if sign != nil {
		reply.ReplaceProof = sign(mailbox, share.KeyShare())
	}
	msgB, err := pairing.SealMessage(key, mailbox, pairing.SlotB, reply)
	if err != nil {
		return localapi.Partner{}, err
	}

	// 7. Versions. On failure, still post the reply so the inviter learns
	// our versions and shows the same error; store nothing.
	agreed, err := pairing.NegotiateVersion(d.protoVersions, msgA.ProtoVersions)
	if err != nil {
		if perr := rv.PutMailbox(ctx, mailbox, rendezvous.SlotB, msgB); perr != nil {
			d.log.Debug("could not post the version-mismatch reply", "err", perr)
		}
		d.log.Warn("pairing failed", "partner", msgA.DisplayName, "reason", err)
		return localapi.Partner{}, pairingFailed(err.Error())
	}

	// 8. Persist before the PUT, so that a crash cannot lose the pair
	// secret the inviter is about to derive. Our secret share is not
	// stored: the pair secret is all we need from it.
	pairSecret, err := pairing.DerivePairSecret(share, pairing.SlotB, msgA.KeyShare)
	if err != nil {
		return localapi.Partner{}, pairingFailed("the invite's message is invalid: " + err.Error())
	}
	id, err := state.NewID()
	if err != nil {
		return localapi.Partner{}, err
	}
	var (
		p        state.Pairing
		existing string
	)
	err = d.store.Update(func(s *state.State) error {
		// Check again under the store's lock: our inviter worker may have
		// paired with the same box since the snapshot in step 5 (both
		// sides invited each other; contracts §12.7).
		if msg := deviceKeyUse(s, msgA.PublicKey); msg != "" {
			existing = msg
			return errNoChange
		}
		for _, q := range s.Pairings {
			if q.PartnerPublicKey == msgA.PublicKey {
				existing = d.alreadyPaired(q)
				return errNoChange
			}
		}
		port, err := d.nextForwarderPort(s)
		if err != nil {
			return err
		}
		p = state.Pairing{
			ID:                 id,
			Kind:               string(msgA.Kind),
			Slot:               state.SlotB,
			Rendezvous:         addr.String(),
			PartnerPublicKey:   msgA.PublicKey,
			PartnerDisplayName: msgA.DisplayName,
			PartnerSoftware:    msgA.Software,
			PairSecret:         state.PairSecret(pairSecret),
			ProtoVersion:       agreed,
			QuotaOfferedBytes:  quota,
			QuotaReceivedBytes: msgA.OfferedQuota,
			ForwarderPort:      port,
			Status:             state.StatusActive,
			CreatedAt:          d.now(),
			Hold:               state.NewHold(d.now()),
			Setup: &state.PairingSetup{
				InviteSecret: state.InviteSecret(inv.Secret),
				Rendezvous:   addr.String(),
				MessageB:     msgB,
			},
		}
		s.Pairings = append(s.Pairings, p)
		return nil
	})
	if existing != "" {
		return localapi.Partner{}, conflict(existing)
	}
	if err != nil {
		return localapi.Partner{}, fmt.Errorf("could not store the pairing: %w", err)
	}
	if d.cfg.hooks.stopAfterAcceptPersist {
		return localapi.Partner{}, errTestStop
	}

	// 9. Post the reply.
	err = rv.PutMailbox(ctx, mailbox, rendezvous.SlotB, msgB)
	switch {
	case err == nil:
		if err := d.clearSetup(p.ID); err != nil {
			return localapi.Partner{}, err
		}
		p.Setup = nil
	case errors.Is(err, rendezvous.ErrConflict), errors.Is(err, rendezvous.ErrGone):
		// 409: someone else answered first. 410: the inviter deleted the
		// mailbox since our read (the invite was used, cancelled or
		// expired there), the same answer as a 410 on the read.
		if rerr := d.removePairing(p.ID); rerr != nil {
			d.log.Warn("could not remove the unused pairing", "err", rerr)
		}
		if errors.Is(err, rendezvous.ErrGone) {
			return localapi.Partner{}, pairingFailed(msgInviteUsed)
		}
		return localapi.Partner{}, pairingFailed(msgInviteTaken)
	}

	// 10. Peer, manager, and (if the PUT failed) the background retry.
	if aerr := d.addPeer(p); aerr != nil {
		d.log.Error("could not add the new friend to WireGuard", "partner", p.Name(), "err", aerr)
	}
	d.startManager(p)
	d.log.Info("paired", "partner", p.Name(), "public_key", p.PartnerPublicKey,
		"partner_id", p.ID, "slot", p.Slot)
	if err != nil {
		d.startSetupRetry(p)
		return localapi.Partner{}, rendezvousError(fmt.Errorf(
			"pairing saved, but the meeting point could not be reached; bwfd will keep trying (%w)", err))
	}
	return d.partnerInfo(d.store.Get(), p), nil
}

// inviteAddress is the rendezvous to use for an invite (contracts §3.3):
// https at the invite's host and port, except that a box whose own
// rendezvous is exactly http://<same host>:<same port> uses plain HTTP.
func (d *Daemon) inviteAddress(inv pairing.Invite) rendezvous.Address {
	if own, _, err := d.rendezvous(); err == nil && own.PlainHTTP && own.Host == inv.Host && own.Port == inv.Port {
		return own
	}
	return rendezvous.Address{Host: inv.Host, Port: inv.Port}
}

// clearSetup marks an acceptor pairing as confirmed to the inviter.
func (d *Daemon) clearSetup(id string) error {
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(id)
		if !ok || p.Setup == nil {
			return errNoChange
		}
		p.Setup = nil
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

// removePairing removes a pairing from state, stops its manager and
// removes its WireGuard peer.
func (d *Daemon) removePairing(id string) error {
	var removed state.Pairing
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(id)
		if !ok {
			return errNoChange
		}
		removed = *p
		// RemovePairing also strips the pairing from every backup set's
		// destinations (contracts §19.3.2).
		s.RemovePairing(id)
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	d.stopSetupRetry(id)
	d.stopManager(id)
	d.dropRepoDir(id)
	if err := d.tun.RemovePeer(removed.PartnerPublicKey); err != nil {
		d.log.Warn("could not remove a WireGuard peer", "partner", removed.Name(), "err", err)
	}
	return nil
}

// setupRetry is the background slot b PUT for one acceptor pairing.
type setupRetry struct {
	cancel context.CancelFunc
}

// startSetupRetry retries an acceptor's slot b PUT until it succeeds
// (contracts §12.3, "background retry and restart"):
//
//   - 200 or 201: clear setup;
//   - 409: someone else answered first; remove the pairing;
//   - 410: most likely the inviter got our reply and deleted the mailbox
//     before our PUT's answer arrived; keep the pairing and clear setup;
//   - otherwise retry every 30 s, backing off to 5 minutes, and give up
//     (removing the pairing) 24 h after it was created.
func (d *Daemon) startSetupRetry(p state.Pairing) {
	ctx, cancel := context.WithCancel(d.runCtx)
	r := &setupRetry{cancel: cancel}
	d.mu.Lock()
	if old := d.setups[p.ID]; old != nil {
		old.cancel()
	}
	d.setups[p.ID] = r
	d.mu.Unlock()

	if !d.spawn(func() {
		defer func() {
			d.mu.Lock()
			if d.setups[p.ID] == r {
				delete(d.setups, p.ID)
			}
			d.mu.Unlock()
		}()
		d.runSetupRetry(ctx, p)
	}) {
		cancel()
	}
}

// stopSetupRetry cancels a pairing's background slot b PUT, if any. It
// does not wait: a PUT already under way may still finish, and its
// outcome then finds the pairing gone and does nothing.
func (d *Daemon) stopSetupRetry(id string) {
	d.mu.Lock()
	r := d.setups[id]
	delete(d.setups, id)
	d.mu.Unlock()
	if r != nil {
		r.cancel()
	}
}

func (d *Daemon) runSetupRetry(ctx context.Context, p state.Pairing) {
	su := p.Setup
	rv, err := d.clientFor(su.Rendezvous)
	if err != nil {
		d.log.Error("pairing setup has an invalid meeting point address", "partner", p.Name())
		return
	}
	mailbox, _ := pairing.DeriveInviteKeys(pairing.InviteSecret(su.InviteSecret))
	wait := setupRetryMin
	for {
		if d.now().Sub(p.CreatedAt) > setupGiveUp {
			d.log.Warn("could not post the pairing reply for 24 hours; removing the pairing", "partner", p.Name())
			if err := d.removePairing(p.ID); err != nil {
				d.log.Warn("could not remove the pairing", "err", err)
			}
			return
		}
		err := rv.PutMailbox(ctx, mailbox, rendezvous.SlotB, su.MessageB)
		switch {
		case err == nil:
			if err := d.clearSetup(p.ID); err != nil {
				d.log.Warn("could not record that the pairing reply was posted", "err", err)
			}
			d.log.Info("posted the pairing reply", "partner", p.Name())
			return
		case errors.Is(err, rendezvous.ErrConflict):
			d.log.Warn("invite was used by another server; removing the pairing", "partner", p.Name())
			if err := d.removePairing(p.ID); err != nil {
				d.log.Warn("could not remove the pairing", "err", err)
			}
			return
		case errors.Is(err, rendezvous.ErrGone):
			d.log.Info("the invite's mailbox is already deleted; assuming the friend got the reply", "partner", p.Name())
			if err := d.clearSetup(p.ID); err != nil {
				d.log.Warn("could not record that the pairing reply was posted", "err", err)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		d.log.Warn("could not post the pairing reply; will retry", "partner", p.Name(), "err", err, "in", wait)
		next := wait
		if ra, ok := rendezvous.RetryAfter(err); ok && ra > next {
			next = ra
		}
		if !sleep(ctx, next) {
			return
		}
		wait = min(wait*2, setupRetryMax)
	}
}
