package daemon

// Set purge (contracts §21.6.2): the owner deletes a deleted set's copy on
// a friend through the friend's hold, so that the friend's slot is freed.
// A purge record per (set id, friend) is kept in the state until the
// friend's report no longer lists the set.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/mirror"
	"github.com/bwf/bwf/internal/state"
)

// purgeLive is the in-memory progress of one set purge (worker only, under
// runner.mu).
type purgeLive struct {
	filesLeft int64
	lastErr   string
	nextAt    time.Time
	backoff   time.Duration
}

// purgeKey names a purge in memory.
func purgeKey(setID, pid string) string { return setID + "/" + pid }

// purgeOf returns the live progress of a purge, creating it.
func (d *Daemon) purgeOf(setID, pid string) *purgeLive {
	d.runner.mu.Lock()
	defer d.runner.mu.Unlock()
	if d.runner.purges == nil {
		d.runner.purges = map[string]*purgeLive{}
	}
	pl := d.runner.purges[purgeKey(setID, pid)]
	if pl == nil {
		pl = &purgeLive{}
		d.runner.purges[purgeKey(setID, pid)] = pl
	}
	return pl
}

// freezeThereWanted reports whether this box asks pairing pid to freeze
// its data there (its own wish, before the push arrived).
func (d *Daemon) freezeThereWanted(pid string) bool {
	p, ok := d.store.Get().Pairing(pid)
	return ok && !p.Hold.FreezeThereAt.IsZero()
}

// reportLists reports whether the friend's last report lists set id, and
// the report (nil when none).
func (d *Daemon) reportLists(pid, id string) (bool, *control.StatusResponse) {
	m := d.managerFor(pid)
	if m == nil {
		return false, nil
	}
	report, _, _ := m.reportSnapshot()
	if report == nil {
		return false, nil
	}
	return slices.ContainsFunc(report.Repositories, func(r control.RepoStatus) bool { return r.ID == id }), report
}

// setPurgeView is the local API form of a purge record.
func (d *Daemon) setPurgeView(st *state.State, sp state.SetPurge) localapi.SetPurge {
	v := localapi.SetPurge{SetID: sp.SetID, PartnerID: sp.PairingID, RequestedAt: sp.RequestedAt, ObjectsGoneAt: sp.ObjectsGoneAt,
		State: localapi.PurgeWaiting}
	if p, ok := st.Pairing(sp.PairingID); ok {
		v.Partner = p.PartnerDisplayName
	}
	pl := d.purgeOf(sp.SetID, sp.PairingID)
	d.runner.mu.Lock()
	v.FilesLeft, v.LastError = pl.filesLeft, pl.lastErr
	d.runner.mu.Unlock()
	_, report := d.reportLists(sp.PairingID, sp.SetID)
	switch {
	case report == nil:
	case report.Hold == nil:
		v.State = localapi.PurgeUnsupported
	case report.Hold.Frozen() || d.freezeThereWanted(sp.PairingID):
		v.State = localapi.PurgeFrozen
	case !sp.ObjectsGoneAt.IsZero():
		v.State = localapi.PurgeHeld
	default:
		v.State = localapi.PurgeDeleting
	}
	if report != nil {
		for _, r := range report.Repositories {
			if r.ID == sp.SetID {
				v.HeldBytes = r.HeldBytes
			}
		}
		if report.Hold != nil && report.Hold.NextPurgeAt != nil {
			v.NextPurgeAt = *report.Hold.NextPurgeAt
		}
	}
	return v
}

func (d *Daemon) setPurgeList(st *state.State) localapi.SetPurgeList {
	out := localapi.SetPurgeList{Purges: []localapi.SetPurge{}}
	for _, sp := range st.SetPurges {
		out.Purges = append(out.Purges, d.setPurgeView(st, sp))
	}
	return out
}

// addPurges records purges of set id for pairings pids in s (an existing
// record is kept). 409 when a friend would hold more than
// MaxSetPurgesPerPairing.
func addPurges(s *state.State, id string, pids []string, now time.Time) error {
	for _, pid := range pids {
		if _, ok := s.SetPurge(id, pid); ok {
			continue
		}
		n := 0
		for _, sp := range s.SetPurges {
			if sp.PairingID == pid {
				n++
			}
		}
		if n >= state.MaxSetPurgesPerPairing {
			return conflict(fmt.Sprintf("too many set deletions are waiting for one friend (at most %d)", state.MaxSetPurgesPerPairing))
		}
		s.SetPurges = append(s.SetPurges, state.SetPurge{SetID: id, PairingID: pid, RequestedAt: now.UTC()})
	}
	return nil
}

// handleDeleteSetPurging is DELETE /v1/sets/{ref}?purge_friends=true: the
// definition goes and every friend that holds the set gets a purge
// record: its effective destinations and every friend whose last report
// lists the id.
func (d *Daemon) handleDeleteSetPurging(_ http.ResponseWriter, r *http.Request) (any, error) {
	st := d.store.Get()
	b, err := findSet(st, r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if err := deviceSetDeletable(st, b); err != nil {
		return nil, err
	}
	id := b.ID
	var pids []string
	for _, p := range st.Pairings {
		if !p.Active() {
			continue // an ended pairing's whole area is deleted anyway (contracts §22.3.4)
		}
		if listed, _ := d.reportLists(p.ID, id); listed || b.GoesTo(&p) {
			pids = append(pids, p.ID)
		}
	}
	// Record first (a 409 leaves the definition), then delete it.
	err = d.store.Update(func(s *state.State) error {
		return addPurges(s, id, pids, d.now())
	})
	if err != nil {
		return nil, err
	}
	removed, err := d.deleteSetDefinition(r.PathValue("ref"))
	if err != nil {
		_ = d.store.Update(func(s *state.State) error {
			s.SetPurges = slices.DeleteFunc(s.SetPurges, func(sp state.SetPurge) bool {
				return sp.SetID == id && slices.Contains(pids, sp.PairingID) && sp.ObjectsGoneAt.IsZero()
			})
			return nil
		})
		return nil, err
	}
	st = d.store.Get()
	out := localapi.SetDeleteResult{Set: removed, Purges: []localapi.SetPurge{}}
	for _, sp := range st.SetPurges {
		if sp.SetID == id {
			out.Purges = append(out.Purges, d.setPurgeView(st, sp))
		}
	}
	d.event(evHold, "", "", "Backup set %q is being deleted from %d friends' servers, through their delete hold; the local repository stays (%s).", removed.Label, len(out.Purges), d.setLocalRepo(id))
	d.wakeMirrors("")
	return out, nil
}

// handleSetPurges is GET /v1/set-purges.
func (d *Daemon) handleSetPurges(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return d.setPurgeList(d.store.Get()), nil
}

// handleCreateSetPurge is POST /v1/set-purges: purge an orphan.
func (d *Daemon) handleCreateSetPurge(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req localapi.SetPurgeRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	if !state.ValidID(req.SetID) {
		return nil, badRequest("set_id must be 32 lowercase hex characters")
	}
	st := d.store.Get()
	var pids []string
	if len(req.Partners) == 0 {
		for _, p := range st.Pairings {
			if !p.Active() {
				continue // an ended pairing's whole area is deleted anyway (contracts §22.3.4)
			}
			if listed, _ := d.reportLists(p.ID, req.SetID); listed {
				pids = append(pids, p.ID)
			}
		}
		if len(pids) == 0 {
			return nil, notFound("no friend's report lists that set")
		}
	} else {
		for _, ref := range req.Partners {
			p, err := findPartner(st, ref)
			if err != nil {
				return nil, err
			}
			if !p.Active() {
				return nil, conflict(fmt.Sprintf("the pairing with %s has ended; its data there is deleted with the rest of your data on %s's server",
					p.PartnerDisplayName, p.PartnerDisplayName))
			}
			pids = append(pids, p.ID)
		}
	}
	if b, ok := st.BackupSet(req.SetID); ok {
		for _, pid := range pids {
			if st.GoesTo(b, pid) {
				p, _ := st.Pairing(pid)
				return nil, conflict(fmt.Sprintf("backup set %q still goes to %s: remove %s from the set's friends first", b.Label, p.PartnerDisplayName, p.PartnerDisplayName))
			}
		}
	}
	if err := d.store.Update(func(s *state.State) error { return addPurges(s, req.SetID, pids, d.now()) }); err != nil {
		return nil, err
	}
	d.event(evHold, "", "", "Backup set %s is being deleted from %d friends' servers, through their delete hold.", shortID(req.SetID), len(pids))
	d.wakeMirrors("")
	return d.setPurgeList(d.store.Get()), nil
}

// handleCancelSetPurge is DELETE /v1/set-purges/{set_id}?partner=REF.
func (d *Daemon) handleCancelSetPurge(_ http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("set_id")
	st := d.store.Get()
	pid := ""
	if ref := r.URL.Query().Get("partner"); ref != "" {
		p, err := findPartner(st, ref)
		if err != nil {
			return nil, err
		}
		pid = p.ID
	}
	match := func(sp state.SetPurge) bool { return sp.SetID == id && (pid == "" || sp.PairingID == pid) }
	if !slices.ContainsFunc(st.SetPurges, match) {
		return nil, notFound("no deletion of that set from a friend is waiting")
	}
	if err := d.store.Update(func(s *state.State) error {
		s.SetPurges = slices.DeleteFunc(s.SetPurges, match)
		return nil
	}); err != nil {
		return nil, err
	}
	d.event(evHold, "", "", "The deletion of backup set %s from friends' servers was cancelled; what is already held there stays held (and can be put back).", shortID(id))
	return d.setPurgeList(d.store.Get()), nil
}

// purgeRecordDone reports whether a purge record requested at requestedAt
// can be dropped, given whether the friend's report lists the set and
// when that report was asked for (contracts §21.6.2). The friend no longer
// stores the set (its slot was released, §21.6.1) only if a report asked
// for after the purge was recorded says so. An older report may predate
// the set's arrival there (a set created, copied and deleted between two
// status polls): dropping the record on it would leave the copy on the
// friend for ever, so the record waits for a newer report.
func purgeRecordDone(listed bool, reportAskedAt, requestedAt time.Time) bool {
	return !listed && reportAskedAt.After(requestedAt)
}

// purgeRounds runs the purge rounds of pairing m (in its mirror worker,
// after the rounds of defined sets): only while connected, with hold, and
// not frozen. Records the friend no longer lists are dropped.
func (d *Daemon) purgeRounds(ctx context.Context, m *manager, client *http.Client) (wait time.Duration) {
	wait = d.timing.MirrorInterval
	st := d.store.Get()
	if p, ok := st.Pairing(m.id); !ok || !p.Active() {
		return wait // no set purge towards an ended pairing (contracts §22.3.4)
	}
	report, askedAt := m.reportAsked()
	if report == nil {
		return wait
	}
	var drop []string
	for _, sp := range st.SetPurges {
		if sp.PairingID != m.id {
			continue
		}
		listed := slices.ContainsFunc(report.Repositories, func(r control.RepoStatus) bool { return r.ID == sp.SetID })
		if !listed {
			if purgeRecordDone(listed, askedAt, sp.RequestedAt) {
				drop = append(drop, sp.SetID)
			}
			continue
		}
		if report.Hold == nil || report.Hold.Frozen() || d.freezeThereWanted(m.id) || !sp.ObjectsGoneAt.IsZero() {
			continue
		}
		pl := d.purgeOf(sp.SetID, m.id)
		d.runner.mu.Lock()
		due := !time.Now().Before(pl.nextAt)
		next := pl.nextAt
		d.runner.mu.Unlock()
		if !due {
			wait = min(wait, time.Until(next))
			continue
		}
		if ctx.Err() != nil || !m.storageReady() {
			return wait
		}
		res, err := mirror.PurgeRound(ctx, mirror.PurgeConfig{RemoteURL: m.mirrorBase(sp.SetID), Client: client})
		now := time.Now()
		d.runner.mu.Lock()
		pl.filesLeft = int64(res.Listed - res.Deleted)
		if err != nil {
			pl.lastErr = err.Error()
			pl.backoff = max(d.timing.MirrorRetry, min(2*pl.backoff, d.timing.MirrorRetryMax))
			pl.nextAt = now.Add(jitter(pl.backoff))
		} else {
			pl.lastErr, pl.backoff = "", 0
			pl.nextAt = now // continue at once until the listing is empty
			if res.Deleted == 0 {
				pl.nextAt = now.Add(d.timing.MirrorInterval)
			}
		}
		d.runner.mu.Unlock()
		name := m.partnerName()
		if res.Deleted > 0 {
			d.event(evHold, m.id, name, "Deleted %d objects (%s) of backup set %s from %s's server; they are held there for the agreed time.",
				res.Deleted, localapi.FormatQuota(uint64(res.DeletedBytes)), shortID(sp.SetID), name)
		}
		if err == nil && res.Gone {
			setID := sp.SetID
			_ = d.store.Update(func(s *state.State) error {
				if p, ok := s.SetPurge(setID, m.id); ok && p.ObjectsGoneAt.IsZero() {
					p.ObjectsGoneAt = d.now().UTC()
					return nil
				}
				return errNoChange
			})
			d.event(evHold, m.id, name, "Backup set %s is gone from %s's server; it stays in %s's hold until that ends, then the slot is free.", shortID(setID), name, name)
		}
		if err == nil && res.Deleted > 0 {
			wait = 0
		}
	}
	if len(drop) > 0 {
		_ = d.store.Update(func(s *state.State) error {
			n := len(s.SetPurges)
			s.SetPurges = slices.DeleteFunc(s.SetPurges, func(sp state.SetPurge) bool { return sp.PairingID == m.id && slices.Contains(drop, sp.SetID) })
			if n == len(s.SetPurges) {
				return errNoChange
			}
			return nil
		})
		for _, id := range drop {
			d.runner.mu.Lock()
			delete(d.runner.purges, purgeKey(id, m.id))
			d.runner.mu.Unlock()
			if sp, ok := st.SetPurge(id, m.id); ok && !sp.ObjectsGoneAt.IsZero() {
				d.event(evHold, m.id, m.partnerName(), "Backup set %s has left %s's server; its slot there is free.", shortID(id), m.partnerName())
			}
		}
	}
	return wait
}
