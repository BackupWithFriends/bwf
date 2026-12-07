// Package retention plans which snapshots of a device set to keep
// (contracts §24.10). The box calls it with times it trusts (the arrival
// times of the snapshot files on its own disk), never with the times a
// device wrote into its snapshots, so that a device (or a thief with a
// laptop) cannot steer the box's own prune into deleting genuine history.
//
// Plan reproduces restic 0.18's "forget --keep-daily/weekly/monthly/yearly
// --group-by ”" exactly (the tests compare the two). The package imports
// no bwf package.
package retention

import (
	"cmp"
	"slices"
	"time"
)

// Snapshot is one snapshot to plan over: its id and the time to bucket it
// by.
type Snapshot struct {
	ID   string
	Time time.Time
}

// Policy mirrors state.Retention (contracts §19.3.2): KeepDaily,
// KeepWeekly, KeepMonthly and KeepYearly, each 0..1000, at least one > 0;
// there is no keep-last, hourly or within. The daemon copies the four
// fields; internal/retention does not import internal/state.
type Policy struct{ Daily, Weekly, Monthly, Yearly int }

// rule is one --keep-* option: how many buckets are left and the bucket of
// the last snapshot it kept.
type rule struct {
	left   int
	bucket func(time.Time) int
	last   int
}

// Plan returns which snapshots to keep and which to forget. It follows
// restic 0.18's forget (internal/restic/snapshot_policy.go, ApplyPolicy)
// for --keep-daily/weekly/monthly/yearly with --group-by ” on the same
// times:
//
//   - snapshots are taken newest first (ties by id, ascending);
//   - for each rule with N > 0, a snapshot is kept when its bucket (day,
//     ISO week, month or year, in loc) differs from the bucket of the last
//     snapshot that rule kept, while the rule has buckets left; each such
//     keep uses one of the N;
//   - the oldest snapshot is also kept by every rule that still has
//     buckets left when it is reached, even if its bucket was already
//     used (restic: "also keep the oldest snapshot if the bucket has some
//     counts left").
//
// Every snapshot is in exactly one of keep and forget, each list in the
// order above (newest first). An empty input gives two empty lists. With
// at least one rule > 0 the newest snapshot is always kept, so Plan never
// forgets every snapshot; with every rule 0 it keeps everything (a policy
// that state validation refuses anyway).
func Plan(snaps []Snapshot, p Policy, loc *time.Location) (keep, forget []string) {
	keep, forget = []string{}, []string{}
	if len(snaps) == 0 {
		return keep, forget
	}
	if loc == nil {
		loc = time.Local
	}
	if p.Daily <= 0 && p.Weekly <= 0 && p.Monthly <= 0 && p.Yearly <= 0 {
		for _, s := range sortNewestFirst(snaps) {
			keep = append(keep, s.ID)
		}
		return keep, forget
	}
	rules := []*rule{
		{left: p.Daily, bucket: func(t time.Time) int { return t.Year()*10000 + int(t.Month())*100 + t.Day() }},
		{left: p.Weekly, bucket: func(t time.Time) int { y, w := t.ISOWeek(); return y*100 + w }},
		{left: p.Monthly, bucket: func(t time.Time) int { return t.Year()*100 + int(t.Month()) }},
		{left: p.Yearly, bucket: func(t time.Time) int { return t.Year() }},
	}
	for _, r := range rules {
		r.last = -1
	}
	list := sortNewestFirst(snaps)
	for i, s := range list {
		t := s.Time.In(loc)
		kept := false
		for _, r := range rules {
			if r.left <= 0 {
				continue
			}
			b := r.bucket(t)
			if b != r.last || i == len(list)-1 {
				kept = true
				r.last = b
				r.left--
			}
		}
		if kept {
			keep = append(keep, s.ID)
		} else {
			forget = append(forget, s.ID)
		}
	}
	return keep, forget
}

// sortNewestFirst returns a sorted copy: newest first, ties by id.
func sortNewestFirst(snaps []Snapshot) []Snapshot {
	list := slices.Clone(snaps)
	slices.SortStableFunc(list, func(a, b Snapshot) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return list
}
