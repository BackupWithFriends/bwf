package main

// Removals of a friend's data by this box's owner (contracts §23.2,
// §23.10): the typed-name confirmation, the warnings, and the lines that
// show removal records and a partner's removal.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bwf/bwf/internal/localapi"
)

// errNotConfirmed: the typed name did not match (exit 1).
var errNotConfirmed = errors.New("not confirmed")

// nameMatches reports whether typed is the friend's name as this box
// shows it (the alias, or else the display name), trimmed and ignoring
// case (contracts §23.2.8).
func nameMatches(p localapi.Partner, typed string) bool {
	typed = strings.TrimSpace(typed)
	return typed != "" && (strings.EqualFold(typed, strings.TrimSpace(p.Name)) || strings.EqualFold(typed, strings.TrimSpace(p.DisplayName)))
}

// confirmName asks for the friend's name on stderr, or takes it from
// --confirm-name (given, when set). --yes never replaces it.
func (c *cli) confirmName(in *bufio.Reader, p localapi.Partner, given *string) error {
	typed := ""
	if given != nil {
		typed = *given
	} else {
		fmt.Fprintf(c.errw, "Type %s's name to confirm: ", p.Name)
		line, _ := in.ReadString('\n')
		typed = line
	}
	if !nameMatches(p, typed) {
		return errNotConfirmed
	}
	return nil
}

// burstNeedsPrompt refuses a removal confirmed by --confirm-name while the
// burst alert is on (contracts §23.10): as M7 refused --yes, a script must
// not pass the burst warning unseen. Typing the name at the prompt, after
// the warning, confirms both. cmd is the command to run instead.
func burstNeedsPrompt(p localapi.Partner, given *string, cmd string) error {
	if given == nil || !p.Hold.BurstHere {
		return nil
	}
	return fmt.Errorf("%s's server deleted much of its data on this server recently (the burst alert is on); run %s without --confirm-name to see the warning and type the name", p.Name, cmd)
}

// freezeWarnings are §23.2.8's lines about the freezes the removal goes
// past.
func freezeWarnings(p localapi.Partner) []string {
	var out []string
	h := p.Hold.Here
	if h.FrozenByOwner {
		out = append(out, fmt.Sprintf("%s froze their data on this server on %s. People do this when they think their own server was attacked. Make sure %s agrees, or that %s is gone for good.",
			p.Name, formatTime(h.FrozenByOwnerAt), p.Name, p.Name))
	}
	if h.FrozenByStorer {
		out = append(out, fmt.Sprintf("You froze %s's data on this server on %s.", p.Name, formatTime(h.FrozenByStorerAt)))
	}
	return out
}

// burstWarning is the M7 burst text (unchanged), or "" when it is off.
func burstWarning(p localapi.Partner) string {
	if !p.Hold.BurstHere {
		return ""
	}
	return fmt.Sprintf("Warning: %s's server deleted much of its data on this server recently (the burst alert is on).\n"+
		"If %s did not mean this, do not delete: freeze it instead with bwf freeze %s --here.", p.Name, p.Name, p.Name)
}

// heldWarnings are the warnings of a held purge, (a).
func heldWarnings(p localapi.Partner) []string {
	out := []string{fmt.Sprintf("This deletes %d held files (%s) of %s's data on this server now. %s's server deleted them earlier, perhaps deliberately, perhaps not. Once deleted they cannot be put back. %s's server will be told.",
		p.Hold.Here.HeldFiles, localapi.FormatQuota(uint64(p.Hold.Here.HeldBytes)), p.Name, p.Name, p.Name)}
	out = append(out, freezeWarnings(p)...)
	if b := burstWarning(p); b != "" {
		out = append(out, b)
	}
	return out
}

// areaWarnings are the warnings of a delete now, (b), or of an end and
// delete, (c), when the pairing is active; sets are this box's sets.
func areaWarnings(p localapi.Partner, sets []localapi.Set) []string {
	out := []string{fmt.Sprintf("This deletes all of %s's data on this server now (%s). %s loses this off-site copy of their backups. If their own server fails before they make another copy, their data may be lost. %s's server will be told.",
		p.Name, localapi.FormatQuota(p.StorageUsedBytes), p.Name, p.Name)}
	if p.Unpair == nil {
		var lose, alone []string
		for _, s := range sets {
			if s.AllFriends || !slices.ContainsFunc(s.Destinations, func(d localapi.SetDestination) bool { return d.PartnerID == p.ID }) {
				continue
			}
			lose = append(lose, s.Label)
			if len(s.Destinations) == 1 {
				alone = append(alone, s.Label)
			}
		}
		l := fmt.Sprintf("This also ends the pairing. Your backup sets stop going to %s", p.Name)
		if len(lose) > 0 {
			l += " (" + strings.Join(lose, ", ") + ")"
		}
		l += "."
		if len(alone) > 0 {
			l += " Left with no friend: " + strings.Join(alone, ", ") + "."
		}
		l += fmt.Sprintf(" Your data on %s's server is kept or deleted by %s's server under its own grace period. This cannot be undone.", p.Name, p.Name)
		out = append(out, l)
	} else {
		out = append(out, "This cannot be undone.")
	}
	out = append(out, freezeWarnings(p)...)
	if b := burstWarning(p); b != "" {
		out = append(out, b)
	}
	return out
}

// needOverride is the error when the data is frozen and --override-freeze
// is missing (the daemon would answer 409 too; this says it first).
func needOverride(p localapi.Partner, cmd string) error {
	h := p.Hold.Here
	switch {
	case h.FrozenByOwner:
		return fmt.Errorf("%s froze their data on this server (since %s). You can still delete it: %s --override-freeze. %s's server will be told",
			p.Name, formatTime(h.FrozenByOwnerAt), cmd, p.Name)
	default:
		return fmt.Errorf("you froze %s's data on this server (since %s); unfreeze it, or delete anyway with --override-freeze",
			p.Name, formatTime(h.FrozenByStorerAt))
	}
}

// removalLines are the lines for a partner's removal records (storer
// side) and for the partner's removal of this box's data (owner side).
func removalLines(p localapi.Partner) []string {
	var out []string
	if r := p.RemovedByPartner; r != nil && r.DismissedAt.IsZero() {
		out = append(out, r.Message)
	}
	for _, r := range p.Removals {
		what := fmt.Sprintf("%d held files (%s)", r.Files, localapi.FormatQuota(uint64(r.Bytes)))
		if r.Kind == "area" {
			what = fmt.Sprintf("all of %s's data (%s)", p.Name, localapi.FormatQuota(uint64(r.Bytes)))
		}
		told := p.Name + " was told"
		switch r.Notified {
		case localapi.RemovalNotifiedPending:
			told = p.Name + " has not been told yet"
		case localapi.RemovalNotifiedUnsupported:
			told = p.Name + "'s bwf cannot be told (older version); tell " + p.Name + " yourself"
		}
		out = append(out, fmt.Sprintf("You removed %s on %s; %s.", what, formatTime(r.At), told))
	}
	return out
}

// pendingRemoval reports whether a removal record still waits to be
// delivered (the forget warning, contracts §23.2.5).
func pendingRemoval(p localapi.Partner) bool {
	return slices.ContainsFunc(p.Removals, func(r localapi.RemovalView) bool { return r.Notified == localapi.RemovalNotifiedPending })
}

// dismissRemoval is "bwf friend FRIEND dismiss-removal".
func (c *cli) dismissRemoval(cx context.Context, ref string, asJSON bool) error {
	p, err := c.api.DismissRemoval(cx, ref)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, p)
	}
	fmt.Fprintf(c.out, "Dismissed the notice about %s's removal.\n", p.Name)
	return nil
}
