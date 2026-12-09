package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
)

// Every file an approval releases is reported (review of the owner follow-ups, contracts §23.2.2).

// TestApprovalOutlivesRequest: an approval whose request ends at once
// (the web page's timeout, a CLI interrupted, a client gone) still
// removes what it released and records it, so the friend is told
// (contracts §23.2.2).
func TestApprovalOutlivesRequest(t *testing.T) {
	t.Parallel()
	a, b, fwd := followPair(t, nil, nil)
	ctx := context.Background()
	alice := b.onlyPartner().ID
	holdOne(t, a, b, fwd, "gone", 3)
	pv, err := b.api.Partner(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(localapi.HoldApprove{Through: pv.Hold.AsOf})
	cctx, cancel := context.WithCancel(ctx)
	cancel() // the client went away
	req := httptest.NewRequestWithContext(cctx, "POST", "/v1/partners/"+alice+"/hold/approve", bytes.NewReader(body))
	req.SetPathValue("ref", alice)
	res, err := b.d.handleApproveHold(httptest.NewRecorder(), req)
	if err != nil {
		t.Fatal(err)
	}
	// The daemon's own hold loop may take part of the files (and record
	// them): count every record.
	q, _ := b.d.store.Get().Pairing(alice)
	var files int64
	for _, r := range q.Removals {
		files += r.Files
	}
	if r := res.(localapi.HoldActionResult); r.Released == 0 || files != 3 {
		t.Fatalf("released %d, records %+v", r.Released, q.Removals)
	}
}

// TestHoldPassReportsApprovedFiles: files that an approval released but
// that its own purge did not remove (here: the approval was written, and
// the purge never ran, as after a crash) are removed by the next hold
// pass, which records them as a removal by the storer's owner: "until
// approved" goes past nothing, a 30-day hold goes past the hold. A later
// pass that removes nothing records nothing (contracts §23.2.2).
func TestHoldPassReportsApprovedFiles(t *testing.T) {
	t.Parallel()
	for _, untilApproved := range []bool{true, false} {
		t.Run(map[bool]string{true: "until_approved", false: "days"}[untilApproved], func(t *testing.T) {
			a, b, fwd := followPair(t, nil, nil)
			ctx := context.Background()
			alice := b.onlyPartner().ID
			if untilApproved {
				holdOne(t, a, b, fwd, "pass", 2)
			} else {
				// Both settings are the default 30 days.
				for _, seed := range []string{"days-a", "days-b"} {
					data, name := blob(seed, 3000)
					call(t, fwd, "POST", "/data/"+name, data)
					call(t, fwd, "DELETE", "/data/"+name, nil)
				}
			}
			pv, _ := b.api.Partner(ctx, alice)
			if pv.Hold.Here.HeldFiles != 2 || pv.Hold.Here.Effective.UntilApproved != untilApproved {
				t.Fatalf("setup: %+v", pv.Hold.Here)
			}
			through := b.d.now()
			if err := b.d.store.Update(func(s *state.State) error {
				q, _ := s.Pairing(alice)
				q.Hold.ApprovedThrough = through
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			b.d.holdPass(ctx)
			q, _ := b.d.store.Get().Pairing(alice)
			pv, _ = b.api.Partner(ctx, alice)
			// The daemon's own hold loop may take part of the files: count
			// them all.
			var files int64
			for _, r := range q.Removals {
				want := []string{}
				if !untilApproved {
					want = []string{state.OverrodeHold}
				}
				if r.Kind != state.RemovalHeld || !slices.Equal(r.Overrode, want) {
					t.Errorf("record %+v, overrode want %v", r, want)
				}
				files += r.Files
			}
			if pv.Hold.Here.HeldFiles != 0 || files != 2 {
				t.Fatalf("held %d, records %+v", pv.Hold.Here.HeldFiles, q.Removals)
			}
			n := len(q.Removals)
			b.d.holdPass(ctx)
			if q, _ := b.d.store.Get().Pairing(alice); len(q.Removals) != n {
				t.Fatalf("a second pass recorded again: %+v", q.Removals)
			}
		})
	}
}
