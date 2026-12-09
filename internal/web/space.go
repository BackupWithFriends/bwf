package web

import (
	"context"
	"net/http"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Sizes before choosing a quota (contracts §32.3): the invite forms
// suggest the space to ask a friend for, and the invite and accept forms
// show the free space on this server and ask once before offering more.

// defaultQuota is the quota field's text when there is no suggestion.
const defaultQuota = "500G"

// spaceInfo is what the quota forms say about space.
type spaceInfo struct {
	Free      string // "1.2 TB"; "" when unknown
	FreeBytes uint64
	Backups   string // "84 GB"; "" when there are no backups yet
	Counting  bool
	Suggest   string // the suggested quota as a field value ("150 GB"); ""
	// Over: the offer is more than the free space; the form asks to tick
	// over_free and send again.
	Over bool
}

func (s *Server) spaceOf(ctx context.Context) spaceInfo {
	sp, err := s.api.Space(ctx)
	if err != nil {
		return spaceInfo{}
	}
	var out spaceInfo
	if sp.FreeError == "" && sp.TotalBytes > 0 {
		out.Free, out.FreeBytes = localapi.FormatQuota(sp.FreeBytes), sp.FreeBytes
	}
	if sp.BackupsBytes > 0 {
		out.Backups, out.Counting = localapi.FormatQuota(sp.BackupsBytes), sp.Counting
	}
	if sp.SuggestBytes > 0 {
		out.Suggest = localapi.QuotaField(sp.SuggestBytes)
	}
	return out
}

// quotaDefault is the suggestion, else defaultQuota.
func (sp spaceInfo) quotaDefault() string {
	if sp.Suggest != "" {
		return sp.Suggest
	}
	if sp.Free != "" {
		return localapi.QuotaField(defaultOffer(sp.FreeBytes))
	}
	return defaultQuota
}

// defaultOffer is the offer prefilled when there is no suggestion and the
// free space is known: half of the free space, rounded down to 1, 2 or 5
// times a power of ten bytes, at most 500 GB and at least 1 GB.
func defaultOffer(free uint64) uint64 {
	const max, min = 500e9, 1e9
	half := float64(free / 2)
	if half >= max {
		return max
	}
	best := float64(min)
	for p := float64(1e9); p <= max; p *= 10 {
		for _, m := range []float64{1, 2, 5} {
			if v := m * p; v <= half && v > best {
				best = v
			}
		}
	}
	return uint64(best)
}

// overFree reports whether quota is more than the free space on this
// server and the form did not confirm it (over_free).
func overFree(r *http.Request, sp spaceInfo, quota uint64) bool {
	return sp.Free != "" && quota > sp.FreeBytes && r.PostFormValue("over_free") == ""
}

// overFreeMessage is the problem shown when overFree.
func overFreeMessage(sp spaceInfo) string {
	return "This offer is more than the free space on this server (" + sp.Free + " free now). Offer less, or tick \"Offer it anyway\" if you will add space before your friend needs it."
}
