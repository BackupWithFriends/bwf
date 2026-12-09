package daemon

import "net/http"

// handleRetryCopy is POST /v1/sets/{ref}/copy/retry (contracts §28.12): ask
// for a round of the set's copy to each of its friends now, without
// waiting for the back-off of a failed round. It starts no backup and
// deletes nothing; a round that fails again is recorded and retried as
// before.
func (d *Daemon) handleRetryCopy(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := emptyBody(r); err != nil {
		return nil, err
	}
	st := d.store.Get()
	b, err := findSet(st, r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	if b.FetchNeeded {
		return nil, conflict("bring the copy home first: bwf set fetch " + b.Label + " --from FRIEND")
	}
	d.wakeMirrors(b.ID)
	return d.setView(st, *b), nil
}
