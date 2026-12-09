package web

import (
	"context"
	"net/http"

	"github.com/bwf/bwf/internal/localapi"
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
	return defaultQuota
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
