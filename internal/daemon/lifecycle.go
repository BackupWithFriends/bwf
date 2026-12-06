package daemon

// Unpair with a grace period (contracts §22.3): ending a pairing here or
// learning it from the partner, keeping the partner's data read-only for
// the grace period, deleting it crash-safely when it is due, removing the
// pairing record, and undo.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/alert"
	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
	"github.com/bwf/bwf/internal/rendezvous"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// Event kinds of M7 (contracts §22.9).
const (
	evUnpair  = "unpair"
	evReplace = "replace"
	evFetch   = "fetch"
)

// Lifecycle constants, in hold days (Timing.HoldDay; contracts §22.2).
const (
	graceLeadDays       = 7  // grace_ending_* alerts start this long before the deletion
	lingerDays          = 30 // a deleted pairing's record is removed at the latest this long after
	replacedRecentlyDay = 30 // the replaced_recently warning lasts this long
)

// deletingPrefix names an area being deleted: <data>/repos/.deleting-<id>
// (contracts §22.3.5). It is not 32 hex, so the storage never serves it.
const deletingPrefix = ".deleting-"

// fmtDate is how lifecycle messages show a time: local, to the minute.
func fmtDate(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

// ---- The deletion rule (contracts §22.3.5)

// graceState is §22.3.5 for an unpaired pairing p at t: whether the
// deletion of the partner's area here is due, and delete_at (zero for
// null: frozen, until approved, deleted, or not unpaired).
type graceState struct {
	due      bool
	deleteAt time.Time
	frozen   bool // either freeze flag
	waiting  bool // until_approved and not approved
	deleted  bool
}

func (d *Daemon) grace(p state.Pairing, t time.Time) graceState {
	u := p.Unpair
	if u == nil {
		return graceState{}
	}
	h := promoted(p, t)
	g := graceState{frozen: h.FrozenHere(), deleted: !u.DeletedAt.IsZero()}
	if g.deleted || g.frozen {
		return g
	}
	if !u.ApprovedAt.IsZero() {
		g.due = true // the storer's owner chose "delete now"
		return g
	}
	eff := h.Effective(t)
	if eff.UntilApproved {
		g.waiting = true
		return g
	}
	days := max(u.GraceDays, eff.Days)
	g.deleteAt = u.At.Add(time.Duration(days) * d.timing.HoldDay)
	g.due = !t.Before(g.deleteAt)
	return g
}

// storagePolicy is the storage policy of pairing p's area at t: read-only
// while unpaired (contracts §22.3.4).
func (d *Daemon) storagePolicy(p state.Pairing, t time.Time) storage.Policy {
	pol := storage.Policy{QuotaBytes: p.QuotaOfferedBytes, RefuseDeletes: d.cfg.HoldUnsupported}
	if p.Unpair != nil {
		pol.ReadOnly = true
		pol.ReadOnlyUntil = d.grace(p, t).deleteAt
	}
	return pol
}

// applyPolicy gives pairing id's served area its current policy.
func (d *Daemon) applyPolicy(id string) {
	if d.storage == nil {
		return
	}
	p, ok := d.store.Get().Pairing(id)
	r := d.storage.Repo(id)
	if !ok || r == nil {
		return
	}
	r.SetPolicy(d.storagePolicy(*p, d.now()))
}

// ---- Alert edges written inside a lifecycle write

// lcEdge is an alert edge recorded in a lifecycle write, reported as an
// event and a log line after it.
type lcEdge struct {
	partnerID, partner string
	edge               alert.Edge
}

// applyAlertEdges applies observations to pairing p's active alerts in the
// state being written, queues a notice per edge (as evaluateAlerts does),
// and returns the edges. cleared, if not "", is the message of every
// "cleared" edge.
func applyAlertEdges(s *state.State, p *state.Pairing, obs []alert.Observation, now time.Time, cleared string) ([]lcEdge, error) {
	next, es := alert.Diff(activeOf(p.Health.ActiveAlerts), obs, now)
	if len(es) == 0 {
		return nil, nil
	}
	p.Health.ActiveAlerts = storedActive(next)
	dests := configuredDests(s.Settings.Alerts)
	var out []lcEdge
	for _, e := range es {
		if e.State == alert.Cleared && cleared != "" {
			e.Message = cleared
		}
		out = append(out, lcEdge{p.ID, p.PartnerDisplayName, e})
		if len(dests) == 0 {
			continue
		}
		id, err := state.NewID()
		if err != nil {
			return nil, err
		}
		s.AlertOutbox = append(s.AlertOutbox, state.AlertNotice{
			ID: id, PartnerID: p.ID, Partner: p.PartnerDisplayName,
			Condition: e.Key.Condition, Repository: e.Key.Repository,
			State: e.State, Since: e.Since, Time: e.Time, Message: e.Message,
			Pending: slices.Clone(dests),
		})
	}
	if len(s.AlertOutbox) > state.MaxAlertOutbox {
		s.AlertOutbox, _ = trimOutbox(s.AlertOutbox, state.MaxAlertOutbox)
	}
	return out, nil
}

// clearAlerts returns "off" observations for p's active alerts for which
// keep is false.
func clearAlerts(p *state.Pairing, drop func(cond string) bool) []alert.Observation {
	var obs []alert.Observation
	for _, a := range p.Health.ActiveAlerts {
		if drop(a.Condition) {
			obs = append(obs, alert.Observation{Key: alert.Key{Condition: a.Condition, Repository: a.Repository}, Reading: alert.Off})
		}
	}
	return obs
}

// reportEdges logs and records the edges of a lifecycle write.
func (d *Daemon) reportEdges(edges []lcEdge) {
	for _, r := range edges {
		d.log.Info("alert "+r.edge.State, "partner", r.partner, "condition", r.edge.Key.String(), "message", r.edge.Message)
		d.event(evAlert, r.partnerID, r.partner, "Alert %s (%s): %s", r.edge.State, r.edge.Key, r.edge.Message)
	}
	if len(edges) > 0 {
		d.wakeDelivery()
	}
}

// ---- Recording an unpair (contracts §22.3.1, §22.3.3)

// unpairChange is what recording an unpair changed, for the steps after
// the write.
type unpairChange struct {
	noOffsite     []string              // labels of sets left without a friend
	cancelledInvs []state.PendingInvite // replace invites cancelled (local unpair only)
	edges         []lcEdge
}

// unpairedMessage is the unpaired alert's text.
func (d *Daemon) unpairedMessage(p state.Pairing, now time.Time) string {
	name := p.PartnerDisplayName
	g := d.grace(p, now)
	here := "is kept"
	switch {
	case g.deleted:
		here = "was deleted"
	case !g.deleteAt.IsZero():
		here = "will be deleted on " + fmtDate(g.deleteAt)
	case g.frozen:
		here = "is kept while it is frozen"
	case g.waiting:
		here = "is kept until you delete it"
	}
	if p.Unpair.By == state.UnpairByMe {
		return fmt.Sprintf("You ended the pairing with %s on %s. %s's data on this box %s.", name, fmtDate(p.Unpair.At), name, here)
	}
	msg := fmt.Sprintf("%s ended the pairing on %s. %s's data on this box %s.", name, fmtDate(p.Unpair.At), name, here)
	if p.Unpair.Reason == state.ReasonReplaced {
		msg = fmt.Sprintf("%s replaced this box with another one on %s; %s's box no longer accepts this one. %s's data on this box %s.",
			name, fmtDate(p.Unpair.At), name, name, here)
	}
	return msg
}

// markUnpaired records an unpair of pairing p in the state being written
// (contracts §22.3.1 steps 1 to 5): by is UnpairByMe or UnpairByPartner,
// local is true for an unpair made on this box (only that cancels a
// replace in progress, step 4).
func (d *Daemon) markUnpaired(s *state.State, p *state.Pairing, by, reason string, now time.Time, local bool) (unpairChange, error) {
	var ch unpairChange
	p.Status = state.StatusUnpaired
	p.Unpair = &state.Unpair{At: now.UTC(), By: by, Reason: reason, GraceDays: s.Settings.GraceDays()}
	// 2. Sets drop the friend; all_friends sets need no change.
	for i := range s.Sets {
		b := &s.Sets[i]
		n := len(b.Destinations)
		b.Destinations = slices.DeleteFunc(b.Destinations, func(dst state.SetDestination) bool { return dst.PairingID == p.ID })
		if len(b.Destinations) == n {
			continue
		}
		p.Unpair.DroppedSets = append(p.Unpair.DroppedSets, b.ID)
		if len(b.Destinations) == 0 && !b.AllFriends {
			ch.noOffsite = append(ch.noOffsite, b.Label)
		}
	}
	// 3. Its set purges go: the whole area is deleted anyway.
	s.SetPurges = slices.DeleteFunc(s.SetPurges, func(sp state.SetPurge) bool { return sp.PairingID == p.ID })
	// 4. A replace in progress, only for an unpair made here.
	if local {
		s.PendingInvites = slices.DeleteFunc(s.PendingInvites, func(pi state.PendingInvite) bool {
			if pi.ReplacesPairingID == p.ID {
				ch.cancelledInvs = append(ch.cancelledInvs, pi)
				return true
			}
			return false
		})
		p.ReplaceCandidate = nil
	}
	// 5. Every active alert except the hold bursts clears; unpaired
	// starts.
	obs := clearAlerts(p, func(c string) bool { return c != alert.HoldBurstTheirData && c != alert.HoldBurstMyData })
	cleared, err := applyAlertEdges(s, p, obs, now, fmt.Sprintf("Resolved: the pairing with %s has ended.", p.PartnerDisplayName))
	if err != nil {
		return ch, err
	}
	started, err := applyAlertEdges(s, p, []alert.Observation{{Key: alert.Key{Condition: alert.Unpaired}, Reading: alert.On,
		Message: d.unpairedMessage(*p, now)}}, now, "")
	if err != nil {
		return ch, err
	}
	ch.edges = append(cleared, started...)
	return ch, nil
}

// afterUnpair runs the steps after an unpair's write (contracts §22.3.1):
// the area becomes read-only, the manager is told (it notifies the
// partner and stops mirroring), events, the cancelled replace invites'
// mailboxes are deleted.
func (d *Daemon) afterUnpair(p state.Pairing, ch unpairChange) {
	d.applyPolicy(p.ID)
	name := p.PartnerDisplayName
	switch {
	case p.Unpair.By == state.UnpairByMe:
		d.event(evUnpair, p.ID, name, "You ended the pairing with %s. Its data here is read-only and kept for at least %d days.", name, p.Unpair.GraceDays)
	case p.Unpair.Reason == state.ReasonReplaced:
		d.event(evUnpair, p.ID, name, "%s replaced this box with another one; the pairing has ended.", name)
	default:
		d.event(evUnpair, p.ID, name, "%s ended the pairing. Its data here is read-only and kept for at least %d days.", name, p.Unpair.GraceDays)
	}
	d.log.Info("pairing ended", "partner", name, "partner_id", p.ID, "by", p.Unpair.By, "reason", p.Unpair.Reason)
	for _, label := range ch.noOffsite {
		d.event(evSets, p.ID, name, "Backup set %q no longer goes to any friend: the pairing with %s has ended.", label, name)
	}
	for _, pi := range ch.cancelledInvs {
		d.stopInviteWorker(pi.ID)
		d.recordOutcome(pi, localapi.InviteCancelled, "", "")
		mailbox, _ := pairing.DeriveInviteKeys(pairing.InviteSecret(pi.InviteSecret))
		d.spawn(func() { d.deleteMailbox(pi.Rendezvous, mailbox) })
	}
	d.reportEdges(ch.edges)
	if m := d.managerFor(p.ID); m != nil {
		m.kickLifecycle()
		m.stopMirrors()
	}
	d.wakeAlertCheck()
	d.kickHold()
}

// unpairLocal ends pairing id on this box (POST
// /v1/partners/{ref}/unpair). A pairing that never connected and stores
// nothing here is removed at once (contracts §22.3.8); ok is false then.
func (d *Daemon) unpairLocal(id string) (removed bool, err error) {
	st := d.store.Get()
	p, found := st.Pairing(id)
	if !found {
		return false, notFound("no such partner")
	}
	if p.Unpair != nil {
		return false, conflict(fmt.Sprintf("the pairing with %s has already ended (on %s)", p.PartnerDisplayName, fmtDate(p.Unpair.At)))
	}
	if p.FirstConnectedAt.IsZero() && d.areaEmpty(id) {
		if err := d.removePairing(id); err != nil {
			return false, err
		}
		d.event(evUnpair, id, p.PartnerDisplayName, "The pairing with %s, which never connected, is removed.", p.PartnerDisplayName)
		return true, nil
	}
	now := d.now()
	var ch unpairChange
	var after state.Pairing
	err = d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok || q.Unpair != nil {
			return errNoChange
		}
		var err error
		if ch, err = d.markUnpaired(s, q, state.UnpairByMe, state.ReasonUnpaired, now, true); err != nil {
			return err
		}
		after = *q
		return nil
	})
	if errors.Is(err, errNoChange) {
		return false, conflict("the pairing has already ended")
	}
	if err != nil {
		return false, err
	}
	d.afterUnpair(after, ch)
	return false, nil
}

// areaEmpty reports whether pairing id's area here holds no file.
func (d *Daemon) areaEmpty(id string) bool {
	if d.storage != nil {
		if r := d.storage.Repo(id); r != nil {
			as := r.Status()
			return as.Files == 0 && as.HeldFiles == 0
		}
	}
	empty := true
	filepath.WalkDir(filepath.Join(d.cfg.DataDir, ReposDir, id), func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			empty = false
			return filepath.SkipAll
		}
		return nil
	})
	return empty
}

// receiveUnpair records that the partner ended pairing id (its POST
// /v1/unpair, a report, or a retired blob; contracts §22.3.3). On a
// pairing already unpaired only partner_unpaired_at (and partnerDeleted)
// change. It returns the pairing after the change.
func (d *Daemon) receiveUnpair(id, reason string, partnerDeleted bool) (state.Pairing, error) {
	now := d.now()
	var (
		ch    unpairChange
		after state.Pairing
		newly bool
	)
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok {
			return errPairingGone
		}
		changed := false
		if q.Unpair == nil {
			var err error
			if ch, err = d.markUnpaired(s, q, state.UnpairByPartner, reason, now, false); err != nil {
				return err
			}
			newly, changed = true, true
		} else if q.Unpair.By == state.UnpairByMe && q.Unpair.PartnerUnpairedAt.IsZero() {
			q.Unpair.PartnerUnpairedAt, changed = now.UTC(), true
		}
		if partnerDeleted && q.Unpair.PartnerDeletedAt.IsZero() {
			q.Unpair.PartnerDeletedAt, changed = now.UTC(), true
		}
		after = *q
		if !changed {
			return errNoChange
		}
		return nil
	})
	if errors.Is(err, errNoChange) {
		return after, nil
	}
	if err != nil {
		return state.Pairing{}, err
	}
	if newly {
		d.afterUnpair(after, ch)
	} else {
		d.kickHold()
	}
	return after, nil
}

// unpairReport is the control report about the caller's area here
// (contracts §22.7.4).
func (d *Daemon) unpairReport(p state.Pairing, now time.Time) *control.UnpairReport {
	if p.Unpair == nil {
		return nil
	}
	g := d.grace(p, now)
	by := control.UnpairByStorer
	if p.Unpair.By == state.UnpairByPartner {
		by = control.UnpairByOwner
	}
	return &control.UnpairReport{
		At: p.Unpair.At, By: by, Reason: p.Unpair.Reason, DeleteAt: timePtr(g.deleteAt),
		Deleted: g.deleted, Frozen: g.frozen, WaitingApproval: g.waiting,
	}
}

// controlUnpair handles POST /v1/unpair from the partner.
func (d *Daemon) controlUnpair(pid string) (control.UnpairReport, error) {
	p, err := d.receiveUnpair(pid, state.ReasonUnpaired, false)
	if err != nil {
		return control.UnpairReport{}, err
	}
	return *d.unpairReport(p, d.now()), nil
}

// controlCancelUnpair handles POST /v1/unpair/cancel from the partner
// (contracts §22.3.7): resume when this box never decided anything.
func (d *Daemon) controlCancelUnpair(pid string) (bool, error) {
	p, ok := d.store.Get().Pairing(pid)
	if !ok {
		return false, errPairingGone
	}
	if p.Unpair == nil {
		return true, nil
	}
	switch {
	case p.Unpair.By == state.UnpairByMe:
		return false, fmt.Errorf("%w: this box ended the pairing too", control.ErrCannotResume)
	case !p.Unpair.DeletedAt.IsZero(), !p.Unpair.ApprovedAt.IsZero():
		return false, fmt.Errorf("%w: your data on this box was deleted", control.ErrCannotResume)
	}
	if _, err := d.resume(pid, false); err != nil {
		return false, err
	}
	return true, nil
}

// ---- Resuming (contracts §22.3.7)

// resumePairing makes pairing p active again in the state being written:
// its record goes, its dropped destinations come back where the set still
// exists and the per-friend cap allows (the others are returned), and the
// unpaired and grace alerts clear.
func (d *Daemon) resumePairing(s *state.State, p *state.Pairing, now time.Time, msg string) (refused []string, edges []lcEdge, err error) {
	dropped := p.Unpair.DroppedSets
	p.Status, p.Unpair = state.StatusActive, nil
	for _, sid := range dropped {
		b, ok := s.BackupSet(sid)
		if !ok {
			continue
		}
		if b.AllFriends || slices.ContainsFunc(b.Destinations, func(x state.SetDestination) bool { return x.PairingID == p.ID }) {
			continue
		}
		if len(s.SetsFor(p.ID)) >= state.MaxSetsPerPartner {
			refused = append(refused, b.Label)
			continue
		}
		b.Destinations = append(b.Destinations, state.SetDestination{PairingID: p.ID, AddedAt: now.UTC()})
	}
	obs := clearAlerts(p, func(c string) bool {
		return c == alert.Unpaired || c == alert.GraceEndingTheirData || c == alert.GraceEndingMyData
	})
	edges, err = applyAlertEdges(s, p, obs, now, msg)
	return refused, edges, err
}

// resume makes pairing id active again (undo agreed by both, or a
// replacement on an ended pairing). byUs is true when this box asked.
func (d *Daemon) resume(id string, byUs bool) ([]string, error) {
	// The cached report may still carry the partner's unpair: drop it
	// first so that it cannot unpair the pairing again.
	if m := d.managerFor(id); m != nil {
		m.dropReport()
	}
	now := d.now()
	var (
		refused []string
		edges   []lcEdge
		name    string
	)
	err := d.store.Update(func(s *state.State) error {
		p, ok := s.Pairing(id)
		if !ok || p.Unpair == nil {
			return errNoChange
		}
		name = p.PartnerDisplayName
		var err error
		refused, edges, err = d.resumePairing(s, p, now, fmt.Sprintf("Resolved: the pairing with %s is active again.", name))
		return err
	})
	if errors.Is(err, errNoChange) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.applyPolicy(id)
	d.reportEdges(edges)
	who := name + " agreed"
	if byUs {
		who = "you asked and " + name + "'s box agreed"
	}
	d.event(evUnpair, id, name, "The pairing with %s is active again (%s).", name, who)
	if len(refused) > 0 {
		d.event(evUnpair, id, name, "These backup sets no longer go to %s (the set limit there is reached): %s.", name, strings.Join(refused, ", "))
	}
	if m := d.managerFor(id); m != nil {
		m.wakeMirror()
		m.kickLifecycle()
	}
	d.wakeAlertCheck()
	return refused, nil
}

// ---- Deleting and removing (contracts §22.3.5, §22.3.6)

// lifecyclePass runs in every hold pass: the deletion of due areas, the
// removal of finished records, the read-only policy's date, and the
// expiry of replace candidates.
func (d *Daemon) lifecyclePass(ctx context.Context, now time.Time) {
	for _, p := range d.store.Get().Pairings {
		if ctx.Err() != nil {
			return
		}
		if c := p.ReplaceCandidate; c != nil && !now.Before(c.ReceivedAt.Add(d.timing.ReplaceConfirm)) {
			d.expireCandidate(p.ID, c.PublicKey)
		}
		u := p.Unpair
		if u == nil {
			continue
		}
		if u.DeletedAt.IsZero() {
			d.applyPolicy(p.ID)
			if d.grace(p, now).due {
				if _, err := d.deleteArea(p.ID); err != nil {
					d.log.Warn("could not delete an ended pairing's data", "partner", p.PartnerDisplayName, "err", err)
				}
			}
			continue
		}
		if !u.PartnerDeletedAt.IsZero() || !now.Before(u.DeletedAt.Add(lingerDays*d.timing.HoldDay)) {
			if err := d.removeEnded(p.ID); err != nil {
				d.log.Warn("could not remove an ended pairing", "partner", p.PartnerDisplayName, "err", err)
			}
		}
	}
}

// deleteArea deletes pairing id's area here (contracts §22.3.5 steps 1 to
// 5) and returns the bytes it held. It can only end with the area gone:
// stop serving, rename, record, remove.
func (d *Daemon) deleteArea(id string) (int64, error) {
	st := d.store.Get()
	p, ok := st.Pairing(id)
	if !ok || p.Unpair == nil || !p.Unpair.DeletedAt.IsZero() {
		return 0, nil
	}
	name := p.PartnerDisplayName
	var size int64
	if d.storage != nil {
		if r := d.storage.Repo(id); r != nil {
			as := r.Status()
			size = int64(as.UsedBytes) + as.HeldBytes
		}
		d.storage.Remove(id) // 1.
	}
	repos := filepath.Join(d.cfg.DataDir, ReposDir)
	dir, gone := filepath.Join(repos, id), filepath.Join(repos, deletingPrefix+id)
	if size == 0 {
		size = dirSize(dir)
	}
	// 2. One atomic step; an earlier crash's leftover goes first.
	if err := os.RemoveAll(gone); err != nil {
		return 0, err
	}
	if err := os.Rename(dir, gone); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	// 3. Record it.
	now := d.now()
	var edges []lcEdge
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok || q.Unpair == nil || !q.Unpair.DeletedAt.IsZero() {
			return errNoChange
		}
		markDeleted(q, now)
		var err error
		edges, err = applyAlertEdges(s, q, clearAlerts(q, func(c string) bool { return c == alert.GraceEndingTheirData }), now,
			fmt.Sprintf("Resolved: %s's data on this box was deleted.", name))
		return err
	})
	if err != nil && !errors.Is(err, errNoChange) {
		return 0, err
	}
	if d.storage != nil {
		d.storage.Remove(id) // a storage retry may have added it meanwhile
	}
	d.scrub.mu.Lock()
	delete(d.scrub.recs, id)
	d.scrub.mu.Unlock()
	// 4. In the background.
	d.spawn(func() {
		if err := os.RemoveAll(gone); err != nil {
			d.log.Warn("could not remove a deleted partner area", "partner", name, "err", err)
		}
	})
	d.reportEdges(edges)
	days := int(now.Sub(p.Unpair.At) / d.timing.HoldDay)
	d.event(evUnpair, id, name, "Deleted %s's data on this box (%s): the pairing ended %d days ago.", name, localapi.FormatQuota(uint64(size)), days)
	d.log.Info("deleted an ended pairing's data", "partner", name, "partner_id", id, "bytes", size)
	d.wakeAlertCheck()
	return size, nil
}

// markDeleted records the deletion of p's area in the state being
// written: deleted_at, and the scrub records and their_data
// initialized_seen entries go.
func markDeleted(p *state.Pairing, now time.Time) {
	p.Unpair.DeletedAt = now.UTC()
	p.Health.Scrub = nil
	p.Health.InitializedSeen = slices.DeleteFunc(p.Health.InitializedSeen, func(k string) bool {
		return strings.HasPrefix(k, localapi.SideTheirData+"/")
	})
}

// dirSize is the size of the regular files under dir.
func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// reconcileDeletions runs at start, before any area is served (contracts
// §22.3.5 step 4): leftovers of deletions are removed, and an unpaired
// pairing whose due deletion was cut off between the rename and the write
// is recorded as deleted.
func (d *Daemon) reconcileDeletions() {
	repos := filepath.Join(d.cfg.DataDir, ReposDir)
	ents, _ := os.ReadDir(repos)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), deletingPrefix) {
			if err := os.RemoveAll(filepath.Join(repos, e.Name())); err != nil {
				d.log.Warn("could not remove a deleted partner area", "dir", e.Name(), "err", err)
			}
		}
	}
	now := d.now()
	err := d.store.Update(func(s *state.State) error {
		changed := false
		for i := range s.Pairings {
			p := &s.Pairings[i]
			if p.Unpair == nil || !p.Unpair.DeletedAt.IsZero() || !d.grace(*p, now).due {
				continue
			}
			if _, err := os.Stat(filepath.Join(repos, p.ID)); errors.Is(err, fs.ErrNotExist) {
				markDeleted(p, now)
				changed = true
			}
		}
		if !changed {
			return errNoChange
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		d.log.Warn("could not record an interrupted deletion", "err", err)
	}
}

// removeEnded removes an ended pairing's record after its deletion
// (contracts §22.3.6): the manager stops first (so nothing publishes over
// the retired blob), the retired blob is sealed and stored in the same
// write as the removal, then the peer goes.
func (d *Daemon) removeEnded(id string) error {
	st := d.store.Get()
	p, ok := st.Pairing(id)
	if !ok || p.Unpair == nil || p.Unpair.DeletedAt.IsZero() {
		return nil
	}
	name := p.PartnerDisplayName
	d.stopSetupRetry(id)
	d.stopManager(id)
	var edges []lcEdge
	err := d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(id)
		if !ok {
			return errNoChange
		}
		rb, err := retiredBlob(*q, pairing.RetiredUnpaired, d.now())
		if err != nil {
			return err
		}
		edges, err = applyAlertEdges(s, q, clearAlerts(q, func(string) bool { return true }), d.now(),
			fmt.Sprintf("Resolved: the pairing with %s is removed.", name))
		if err != nil {
			return err
		}
		s.RemovePairing(id)
		s.RetiredBlobs = appendRetired(s.RetiredBlobs, rb)
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		// Nothing was removed: the pairing keeps running.
		if p, ok := d.store.Get().Pairing(id); ok {
			d.startManager(*p)
		}
		return err
	}
	if err := d.tun.RemovePeer(p.PartnerPublicKey); err != nil && p.BlockedAt.IsZero() {
		d.log.Warn("could not remove a WireGuard peer", "partner", name, "err", err)
	}
	d.dropRepoDir(id)
	d.reportEdges(edges)
	d.kickRetired()
	d.event(evUnpair, id, name, "The pairing with %s is removed.", name)
	d.log.Info("ended pairing removed", "partner", name, "partner_id", id)
	return nil
}

// ---- Retired blobs (contracts §22.3.6 step 2, §22.7.2)

// retiredBlob seals the final blob of pairing p's slot with its keys: no
// candidates, "retired" set, the next counter.
func retiredBlob(p state.Pairing, why string, now time.Time) (state.RetiredBlob, error) {
	slot, err := pairing.ParseSlot(p.Slot)
	if err != nil {
		return state.RetiredBlob{}, err
	}
	keys := pairing.DerivePairKeys(pairing.PairSecret(p.PairSecret))
	counter := pairing.NextCounter(p.OurBlobCounter, now)
	body, err := pairing.SealEndpointBlob(keys.SealKey(slot), keys.PairID, slot, pairing.EndpointBlob{
		Retired: why, Timestamp: now, Counter: counter,
	})
	if err != nil {
		return state.RetiredBlob{}, err
	}
	return state.RetiredBlob{Rendezvous: p.Rendezvous, PairID: keys.PairID, Slot: p.Slot, Blob: body, Since: now.UTC()}, nil
}

// appendRetired adds rb to the outbox, dropping the oldest beyond the cap.
func appendRetired(out []state.RetiredBlob, rb state.RetiredBlob) []state.RetiredBlob {
	out = append(out, rb)
	if n := len(out) - state.MaxRetiredBlobs; n > 0 {
		out = out[n:]
	}
	return out
}

// kickRetired wakes the retired blob sender.
func (d *Daemon) kickRetired() {
	select {
	case d.retiredKick <- struct{}{}:
	default:
	}
}

// retiredLoop publishes the retired_blobs outbox: each entry is PUT at its
// rendezvous and removed on success; a failure retries with the publish
// back-off, and an entry older than state.RetiredBlobTTL is dropped.
func (d *Daemon) retiredLoop(ctx context.Context) {
	wait := d.timing.PublishRetry
	for {
		failed := false
		for _, rb := range d.store.Get().RetiredBlobs {
			if ctx.Err() != nil {
				return
			}
			drop := !d.now().Before(rb.Since.Add(state.RetiredBlobTTL))
			if !drop {
				rv, err := d.clientFor(rb.Rendezvous)
				var slot pairing.Slot
				if err == nil {
					slot, err = pairing.ParseSlot(rb.Slot)
				}
				if err == nil {
					err = rv.PutEndpoint(ctx, rb.PairID, rendezvous.Slot(slot), rb.Blob)
				}
				if err != nil {
					failed = true
					d.log.Debug("could not publish a retired endpoint blob; will retry", "err", err)
					continue
				}
			} else {
				d.log.Warn("dropped a retired endpoint blob that could not be published for 7 days")
			}
			d.store.Update(func(s *state.State) error {
				n := len(s.RetiredBlobs)
				s.RetiredBlobs = slices.DeleteFunc(s.RetiredBlobs, func(x state.RetiredBlob) bool {
					return x.PairID == rb.PairID && x.Slot == rb.Slot && x.Since.Equal(rb.Since)
				})
				if len(s.RetiredBlobs) == n {
					return errNoChange
				}
				return nil
			})
		}
		next := time.Hour
		if failed {
			next = jitter(wait)
			wait = min(2*wait, d.timing.Publish)
		} else {
			wait = d.timing.PublishRetry
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-d.retiredKick:
			t.Stop()
		}
	}
}

// alreadyPaired is the 409 text of an invite or accept with a box that
// is already paired with this one (contracts §22.3.4: an unpaired
// pairing is in its grace period; only an undo leads back).
func (d *Daemon) alreadyPaired(q state.Pairing) string {
	name := q.PartnerDisplayName
	if q.Unpair == nil {
		return "already paired with " + name
	}
	until := ""
	if g := d.grace(q, d.now()); !g.deleteAt.IsZero() {
		until = " (until " + fmtDate(g.deleteAt) + ")"
	}
	return fmt.Sprintf("you are still in the grace period of an earlier pairing with %s%s; undo it (bwf unpair %s --undo), "+
		"or delete it first (bwf unpair %s --delete-now, then --forget)", name, until, name, name)
}
