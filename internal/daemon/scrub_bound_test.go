package daemon

import (
	"fmt"
	"testing"

	"github.com/backupwithfriends/bwf/internal/scrub"
	"github.com/backupwithfriends/bwf/internal/state"
)

// The per-pairing bound of scrub names (review of the owner follow-ups, contracts §23.5.5).

// TestScrubNamesBoundPerPairing: a pass that finds more damaged objects
// than MaxScrubCorruptObjectsPerPairing in all keeps the names of the
// first repositories, counts only beyond the bound, and is stored (the
// state would refuse more names); the same pass again is not a change
// (contracts §23.5.5).
func TestScrubNamesBoundPerPairing(t *testing.T) {
	t.Parallel()
	d := bareFriend(t, nil)
	d.scrub.recs = map[string]map[string]state.ScrubRecord{}
	p, _ := d.store.Get().Pairing(aliceID)
	nRepos := state.MaxScrubCorruptObjectsPerPairing/state.MaxScrubCorruptObjects + 2
	var repos []scrub.Repo
	var res []scrub.Result
	for i := range nRepos {
		id := fmt.Sprintf("%032x", i+1)
		repos = append(repos, scrub.Repo{ID: id})
		r := scrub.Result{ID: id, Checked: 100, Corrupt: 70}
		for j := range 70 {
			r.CorruptFiles = append(r.CorruptFiles, fmt.Sprintf("data/%02x/%062x%02x", j, i, j))
		}
		res = append(res, r)
	}
	d.recordScrub(*p, repos, res)
	q, _ := d.store.Get().Pairing(aliceID)
	recs := q.Health.Scrub
	if len(recs) != nRepos {
		t.Fatalf("stored %d records, want %d", len(recs), nRepos)
	}
	names := 0
	for i, r := range recs {
		names += len(r.CorruptObjects)
		want := state.MaxScrubCorruptObjects
		if i >= state.MaxScrubCorruptObjectsPerPairing/state.MaxScrubCorruptObjects {
			want = 0
		}
		if r.Corrupt != 70 || len(r.CorruptObjects) != want {
			t.Errorf("record %d: corrupt %d, %d names, want %d", i, r.Corrupt, len(r.CorruptObjects), want)
		}
	}
	if names != state.MaxScrubCorruptObjectsPerPairing {
		t.Errorf("%d names kept", names)
	}
	before := q.Health.Scrub[0].LastPassAt
	d.recordScrub(*q, repos, res)
	if q, _ := d.store.Get().Pairing(aliceID); !q.Health.Scrub[0].LastPassAt.Equal(before) {
		t.Errorf("the same pass was written again")
	}
}
