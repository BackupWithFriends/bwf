package daemon

// Renaming a friend (contracts §33).

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/pairing"
	"github.com/backupwithfriends/bwf/internal/state"
)

// evFriend is the event kind of a friend's rename.
const evFriend = "friend"

// handleRenamePartner is PUT /v1/partners/{ref}/name. The name is local:
// it is the pairing's alias, which every message and reference uses in
// place of the friend's own display name. The pairing's id is unchanged.
func (d *Daemon) handleRenamePartner(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := findPartner(d.store.Get(), r.PathValue("ref"))
	if err != nil {
		return nil, err
	}
	var req localapi.RenameRequest
	if err := decodeStrict(r, &req); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if !pairing.ValidDisplayName(name) {
		return nil, badRequest("the name must be 1 to 64 characters, with no control characters")
	}
	if looksLikeID(name) {
		return nil, badRequest("the name cannot be four or more of the letters a to f and digits only; it would read as a friend's id")
	}
	var old string
	err = d.store.Update(func(s *state.State) error {
		q, ok := s.Pairing(p.ID)
		if !ok {
			return notFound("the friend was removed")
		}
		if !q.Active() {
			return conflict("the pairing with " + q.Name() + " has ended; only a friend you are paired with can be renamed")
		}
		for i := range s.Pairings {
			o := &s.Pairings[i]
			if o.ID == q.ID {
				continue
			}
			if o.Alias != "" && strings.EqualFold(o.Alias, name) {
				return conflict("another friend is already called " + name)
			}
			if o.Active() && strings.EqualFold(o.PartnerDisplayName, name) {
				return conflict("another friend is already called " + name)
			}
		}
		old = q.Name()
		if name == old {
			return nil
		}
		// A name equal to the friend's own display name needs no alias.
		if name == q.PartnerDisplayName {
			q.Alias = ""
		} else {
			q.Alias = name
		}
		renameInAlerts(s, q.ID, old, name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if old != name {
		d.log.Info("friend renamed", "partner_id", p.ID)
		d.event(evFriend, p.ID, name, "%s is now called %s.", old, name)
	}
	return d.partnerAfter(p.ID)
}

// looksLikeID reports whether findPartner would take name for an id or an
// id prefix.
func looksLikeID(name string) bool {
	if len(name) < 4 {
		return false
	}
	for _, r := range name {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// renameInAlerts rewrites the old name in the text of the friend's running
// alerts and of its alert notices still waiting for delivery, so that a
// rename shows at once. Past events and the alert history keep the name
// they were written with.
func renameInAlerts(s *state.State, id, old, name string) {
	if q, ok := s.Pairing(id); ok {
		for i := range q.Health.ActiveAlerts {
			a := &q.Health.ActiveAlerts[i]
			a.Message = replaceName(a.Message, old, name)
		}
	}
	for i := range s.AlertOutbox {
		n := &s.AlertOutbox[i]
		if n.PartnerID == id {
			n.Partner = name
			n.Message = replaceName(n.Message, old, name)
		}
	}
}

// replaceName replaces whole-word occurrences of old in msg: an occurrence
// inside a longer word is left alone, so a friend called "B" does not
// change "Backup".
func replaceName(msg, old, name string) string {
	if old == "" {
		return msg
	}
	var b strings.Builder
	rest := msg
	for {
		i := strings.Index(rest, old)
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		after := rest[i+len(old):]
		prev := b.String() + rest[:i]
		okBefore := prev == "" || !isWordRune(lastRune(prev))
		okAfter := after == "" || !isWordRune(firstRune(after))
		b.WriteString(rest[:i])
		if okBefore && okAfter {
			b.WriteString(name)
		} else {
			b.WriteString(old)
		}
		rest = after
	}
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	r := []rune(s)
	return r[len(r)-1]
}
