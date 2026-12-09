package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwf/bwf/internal/control"
	"github.com/bwf/bwf/internal/scrub"
	"github.com/bwf/bwf/internal/state"
	"github.com/bwf/bwf/internal/storage"
)

// Scrub on the storing box (contracts §19.11): every repository of every
// partner's area here is re-read now and then, each object compared with
// its name, at a box-wide rate limit. It reports only: nothing is moved,
// changed or deleted.
//
// The last result per repository is kept in memory (for the control
// status, which tells the owner) and in the pairing's health record
// (for the alerts and across restarts), written when a count changes or
// at least hourly.

// scrubPersistEvery bounds how stale the stored last_pass_at may be.
const scrubPersistEvery = time.Hour

// scrubState is the daemon's scrub results.
type scrubState struct {
	mu   sync.Mutex
	recs map[string]map[string]state.ScrubRecord // pairing id -> repository -> record
}

// scrubRecord returns the last result for one repository of a pairing's
// area here.
func (d *Daemon) scrubRecord(pid, repo string) (state.ScrubRecord, bool) {
	d.scrub.mu.Lock()
	defer d.scrub.mu.Unlock()
	if d.scrub.recs == nil {
		return state.ScrubRecord{}, false
	}
	r, ok := d.scrub.recs[pid][repo]
	return r, ok
}

// scrubStatus is the control status form of a record (nil: no pass yet).
func (d *Daemon) scrubStatus(pid, repo string) *control.ScrubStatus {
	r, ok := d.scrubRecord(pid, repo)
	if !ok || r.LastPassAt.IsZero() {
		return nil
	}
	cs := &control.ScrubStatus{LastPassAt: r.LastPassAt.UTC(), CheckedFiles: r.Checked, CorruptFiles: r.Corrupt}
	if n := len(r.CorruptObjects); n > 0 {
		cs.CorruptObjects = slices.Clone(r.CorruptObjects[:min(n, control.MaxCorruptObjects)])
	}
	return cs
}

// corruptObjects converts scrub's damaged file paths ("data/ab/<id>")
// to object names ("data/<id>"), sorted, at most
// state.MaxScrubCorruptObjects (contracts §21.8.4).
func corruptObjects(files []string) []string {
	var out []string
	for _, f := range files {
		parts := strings.Split(f, "/")
		n := parts[0] + "/" + parts[len(parts)-1]
		if state.ValidObjectName(n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out[:min(len(out), state.MaxScrubCorruptObjects)]
}

// loadScrub seeds the in-memory results from the state file.
func (d *Daemon) loadScrub(st *state.State) {
	d.scrub.mu.Lock()
	defer d.scrub.mu.Unlock()
	d.scrub.recs = map[string]map[string]state.ScrubRecord{}
	for _, p := range st.Pairings {
		m := map[string]state.ScrubRecord{}
		for _, r := range p.Health.Scrub {
			m[r.Repository] = r
		}
		d.scrub.recs[p.ID] = m
	}
}

// scrubLoop runs the passes: for each served area, the repositories whose
// last pass is older than Timing.ScrubInterval.
func (d *Daemon) scrubLoop(ctx context.Context) {
	d.loadScrub(d.store.Get())
	lim := scrub.NewLimiter(d.timing.ScrubRate)
	for {
		now := time.Now()
		wait := d.timing.ScrubInterval
		st := d.store.Get()
		for _, p := range d.scrubOrder(st.Pairings) {
			if ctx.Err() != nil {
				return
			}
			area := d.storage.Repo(p.ID)
			if area == nil || p.Unpair != nil {
				continue // an ended pairing's area is only read or deleted (§22.3.4)
			}
			repos := []scrub.Repo{{ID: defaultRepo, Dir: area.Dir()}}
			for _, sid := range area.SetIDs() {
				repos = append(repos, scrub.Repo{ID: sid, Dir: filepath.Join(area.Dir(), storage.SetsDir, sid)})
			}
			var due []scrub.Repo
			for _, r := range repos {
				rec, ok := d.scrubRecord(p.ID, r.ID)
				if next := rec.LastPassAt.Add(d.timing.ScrubInterval); !ok || !now.Before(next) {
					due = append(due, r)
				} else {
					wait = min(wait, next.Sub(now))
				}
			}
			if len(due) == 0 {
				continue
			}
			res, err := scrub.Pass(ctx, due, lim)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				d.log.Warn("scrub pass failed", "partner", p.PartnerDisplayName, "err", err)
			}
			d.recordScrub(p, repos, res)
		}
		t := time.NewTimer(max(wait, 100*time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// recordScrub stores a pass's results for a pairing's area (repos are the
// area's repositories now; records of others are dropped).
func (d *Daemon) recordScrub(p state.Pairing, repos []scrub.Repo, res []scrub.Result) {
	now := time.Now().UTC()
	d.scrub.mu.Lock()
	m := d.scrub.recs[p.ID]
	if m == nil {
		m = map[string]state.ScrubRecord{}
		d.scrub.recs[p.ID] = m
	}
	var newlyCorrupt []scrub.Result
	for _, r := range res {
		prev := m[r.ID]
		m[r.ID] = state.ScrubRecord{Repository: r.ID, LastPassAt: now, Checked: r.Checked, Corrupt: r.Corrupt,
			CorruptObjects: corruptObjects(r.CorruptFiles)}
		if r.Corrupt > prev.Corrupt {
			newlyCorrupt = append(newlyCorrupt, r)
		}
	}
	for id := range m {
		if !slices.ContainsFunc(repos, func(r scrub.Repo) bool { return r.ID == id }) {
			delete(m, id)
		}
	}
	recs := make([]state.ScrubRecord, 0, len(m))
	for _, r := range repos {
		if rec, ok := m[r.ID]; ok {
			recs = append(recs, rec)
		}
	}
	// At most MaxScrubCorruptObjectsPerPairing names in all (contracts
	// §23.5.5), kept in repository order; beyond it a record keeps its
	// counts only. The same cut each time, so an unchanged pass is not
	// written again, and memory holds what the state file holds.
	budget := state.MaxScrubCorruptObjectsPerPairing
	for i := range recs {
		n := min(len(recs[i].CorruptObjects), budget)
		if n < len(recs[i].CorruptObjects) {
			recs[i].CorruptObjects = slices.Clone(recs[i].CorruptObjects[:n])
			m[recs[i].Repository] = recs[i]
		}
		budget -= n
	}
	d.scrub.mu.Unlock()

	countsChanged := false
	err := d.store.Update(func(s *state.State) error {
		sp, ok := s.Pairing(p.ID)
		if !ok {
			return errNoChange
		}
		old := sp.Health.Scrub
		write := len(old) != len(recs)
		for i := 0; !write && i < len(recs); i++ {
			o := old[i]
			if o.Repository != recs[i].Repository || o.Checked != recs[i].Checked || o.Corrupt != recs[i].Corrupt ||
				!slices.Equal(o.CorruptObjects, recs[i].CorruptObjects) {
				countsChanged = countsChanged || o.Corrupt != recs[i].Corrupt
				write = true
			} else if recs[i].LastPassAt.Sub(o.LastPassAt) >= scrubPersistEvery {
				write = true
			}
		}
		if len(old) != len(recs) {
			countsChanged = true
		}
		if !write {
			return errNoChange
		}
		sp.Health.Scrub = slices.Clone(recs)
		return nil
	})
	if err != nil && err != errNoChange {
		d.log.Warn("could not store the scrub results", "partner", p.PartnerDisplayName, "err", err)
	}
	for _, r := range newlyCorrupt {
		d.log.Warn("scrub found damaged files", "partner", p.PartnerDisplayName, "repository", r.ID, "files", r.Corrupt, "first", r.CorruptFiles[0])
		d.event(evScrub, p.ID, p.PartnerDisplayName, "Scrub found %d damaged files in %s's repository %s on this server (first: %s). They are left as they are; %s should run restic check.",
			r.Corrupt, p.PartnerDisplayName, shortID(r.ID), r.CorruptFiles[0], p.PartnerDisplayName)
	}
	if countsChanged || len(newlyCorrupt) > 0 {
		d.wakeAlertCheck()
	}
}

// scrubOrder returns the pairings with the longest-unscrubbed area first
// (an area never scrubbed before all others), so that one partner's long
// pass delays the others at most once in turn.
func (d *Daemon) scrubOrder(ps []state.Pairing) []state.Pairing {
	oldest := func(pid string) time.Time {
		d.scrub.mu.Lock()
		defer d.scrub.mu.Unlock()
		var t time.Time
		first := true
		for _, r := range d.scrub.recs[pid] {
			if first || r.LastPassAt.Before(t) {
				t, first = r.LastPassAt, false
			}
		}
		return t // zero: never scrubbed
	}
	out := slices.Clone(ps)
	at := make(map[string]time.Time, len(out))
	for _, p := range out {
		at[p.ID] = oldest(p.ID)
	}
	slices.SortStableFunc(out, func(a, b state.Pairing) int { return at[a.ID].Compare(at[b.ID]) })
	return out
}
