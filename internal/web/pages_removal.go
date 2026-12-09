package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bwf/bwf/internal/localapi"
)

// Removals of a friend's data by this box's owner (contracts §23.2,
// §23.11): the typed name and the override box that the approve and
// delete-now forms need, their warnings, and dismissing the notice of a
// partner's removal. A wrong or missing name, or a missing override box
// while frozen, shows the page again and calls no changing endpoint.

// nameMatches reports whether typed is the friend's name as this box
// shows it (the alias, or else the display name), trimmed and ignoring
// case (contracts §23.2.8).
func nameMatches(p localapi.Partner, typed string) bool {
	typed = strings.TrimSpace(typed)
	return typed != "" && (strings.EqualFold(typed, strings.TrimSpace(p.Name)) || strings.EqualFold(typed, strings.TrimSpace(p.DisplayName)))
}

// removalGuard checks the typed name and, while the friend's data here is
// frozen, the override box. It returns the error to show, or "".
func removalGuard(p localapi.Partner, r *http.Request) string {
	if !nameMatches(p, r.PostFormValue("confirm_name")) {
		return fmt.Sprintf("Type %s's name to confirm.", p.Name)
	}
	if p.Hold.Here.Frozen() && r.PostFormValue("override_freeze") != "yes" {
		return "The data is frozen: tick \"Delete anyway, although the data is frozen\" to go on."
	}
	return ""
}

// freezeWarnings are §23.2.8's lines about the freezes a removal goes
// past.
func freezeWarnings(p localapi.Partner) []string {
	var out []string
	h := p.Hold.Here
	if h.FrozenByOwner {
		out = append(out, fmt.Sprintf("%s froze their data on this server on %s. People do this when they think their own server was attacked. Make sure %s agrees, or that %s is gone for good.",
			p.Name, h.FrozenByOwnerAt.Local().Format("2006-01-02 15:04"), p.Name, p.Name))
	}
	if h.FrozenByStorer {
		out = append(out, fmt.Sprintf("You froze %s's data on this server on %s.", p.Name, h.FrozenByStorerAt.Local().Format("2006-01-02 15:04")))
	}
	return out
}

// heldWarnings are the warnings of a held purge, (a).
func heldWarnings(p localapi.Partner) []string {
	out := []string{fmt.Sprintf("This deletes %d held files (%s) of %s's data on this server now. %s's server deleted them earlier, perhaps deliberately, perhaps not. Once deleted they cannot be put back. %s's server will be told.",
		p.Hold.Here.HeldFiles, localapi.FormatQuota(uint64(max(p.Hold.Here.HeldBytes, 0))), p.Name, p.Name, p.Name)}
	return append(out, freezeWarnings(p)...)
}

// areaWarnings are the warnings of a delete now, (b), or, for an active
// pairing, of an end and delete, (c); sets and alone are the labels of
// the sets that lose the friend and of those left with no friend.
func areaWarnings(p localapi.Partner, sets, alone []string) []string {
	out := []string{fmt.Sprintf("This deletes all of %s's data on this server now (%s). %s loses this off-site copy of their backups. If their own server fails before they make another copy, their data may be lost. %s's server will be told.",
		p.Name, localapi.FormatQuota(p.StorageUsedBytes), p.Name, p.Name)}
	if p.Unpair == nil {
		l := "This also ends the pairing. Your backup sets stop going to " + p.Name
		if len(sets) > 0 {
			l += " (" + strings.Join(sets, ", ") + ")"
		}
		l += "."
		if len(alone) > 0 {
			l += " Left with no friend: " + strings.Join(alone, ", ") + "."
		}
		l += fmt.Sprintf(" Your data on %s's server is kept or deleted by %s's server under its own grace period. This cannot be undone.", p.Name, p.Name)
		out = append(out, l)
	} else {
		out = append(out, "This cannot be undone, and the pairing cannot be resumed afterwards.")
	}
	return append(out, freezeWarnings(p)...)
}

// pendingRemoval reports whether a removal record still waits to be
// delivered (the forget warning, contracts §23.2.5).
func pendingRemoval(p localapi.Partner) bool {
	return slices.ContainsFunc(p.Removals, func(r localapi.RemovalView) bool { return r.Notified == localapi.RemovalNotifiedPending })
}

// removalDismissPost hides the notice that the friend removed this box's
// data there (POST /friends/{id}/removal/dismiss).
func (s *Server) removalDismissPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	if _, err := s.api.DismissRemoval(ctx, id); err != nil {
		s.apiError(w, r, c, err, "/friends/"+id)
		return
	}
	s.flash(c, "The notice is dismissed.")
	s.redirect(w, r, "/friends/"+id)
}
