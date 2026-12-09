package main

// The delete hold (contracts §21.10.3): bwf hold, freeze, unfreeze, and
// the set purge commands.

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/localapi"
)

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// parseHoldValue parses "N", "Nd" (7..365) or "until-approved".
func parseHoldValue(s string) (localapi.HoldValue, error) {
	if s == "until-approved" || s == "until_approved" {
		return localapi.HoldValue{UntilApproved: true}, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if err != nil || n < 7 || n > 365 {
		return localapi.HoldValue{}, usagef("a hold is a number of days from 7 to 365 (e.g. 30 or 30d), or until-approved")
	}
	return localapi.HoldValue{Days: n}, nil
}

func holdText(v localapi.HoldValue) string {
	if v.UntilApproved {
		return "until approved"
	}
	return fmt.Sprintf("%d days", v.Days)
}

// settingText describes a setting with its pending change.
func settingText(s localapi.HoldSetting) string {
	out := holdText(s.Value)
	if !s.Known {
		out += " (not sent yet; the default is assumed)"
	}
	if p := s.Pending; p != nil {
		if p.EffectiveAt != nil {
			out += fmt.Sprintf(", changing to %s on %s", holdText(p.Value), formatTime(*p.EffectiveAt))
		} else {
			out += fmt.Sprintf(", changing to %s at the next approval", holdText(p.Value))
		}
	}
	return out
}

// approvalPromotes lists the pending shortenings that an approval on this
// box lets take effect (those waiting for "the next approval").
func approvalPromotes(h localapi.HoldView, name string) []string {
	var out []string
	if p := h.Theirs.Pending; p != nil && p.EffectiveAt == nil {
		out = append(out, fmt.Sprintf("This also lets %s's shorter delete hold (%s) take effect here.", name, holdText(p.Value)))
	}
	if p := h.Mine.Pending; p != nil && p.EffectiveAt == nil {
		out = append(out, fmt.Sprintf("This also lets your shorter delete hold for %s (%s) take effect here.", name, holdText(p.Value)))
	}
	return out
}

// frozenText describes the freeze flags of one area.
func frozenText(a localapi.HoldArea, owner, storer string) string {
	var by []string
	if a.FrozenByOwner {
		by = append(by, fmt.Sprintf("by %s since %s", owner, formatTime(a.FrozenByOwnerAt)))
	}
	if a.FrozenByStorer {
		by = append(by, fmt.Sprintf("by %s since %s", storer, formatTime(a.FrozenByStorerAt)))
	}
	if len(by) == 0 {
		return "no"
	}
	return "yes, " + strings.Join(by, " and ")
}

// heldText describes what an area holds.
func heldText(a localapi.HoldArea) string {
	if a.HeldFiles == 0 {
		return "nothing"
	}
	s := fmt.Sprintf("%s in %d files", localapi.FormatQuota(uint64(a.HeldBytes)), a.HeldFiles)
	switch {
	case a.Frozen():
	case !a.NextPurgeAt.IsZero():
		s += ", next deletion " + formatTimeOr(a.NextPurgeAt, "not planned")
	case a.WaitingApproval:
		s += ", waiting for approval"
	}
	return s
}

// windowText shows a window in seconds: "7 days", "24 hours".
func windowText(s int64) string {
	d := time.Duration(s) * time.Second
	switch {
	case d%(24*time.Hour) == 0:
		n := int64(d / (24 * time.Hour))
		if n == 1 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", n)
	case d%time.Hour == 0:
		return fmt.Sprintf("%d hours", int64(d/time.Hour))
	}
	return d.String()
}

// firstDataText is the first-data window of an area (contracts §25.6):
// "none yet: changes apply at once" while the storing box holds no data
// for it, the date once it did, "" from an older box.
func firstDataText(a localapi.HoldArea) string {
	switch {
	case a.ChangesAtOnce:
		return "none yet: a change of either setting applies at once"
	case !a.FirstDataAt.IsZero():
		return formatLayout(a.FirstDataAt, "2006-01-02 15:04") + "; a shorter setting waits for the old period"
	}
	return ""
}

// printHold prints one friend's "Delete protection" block.
func (c *cli) printHold(name string, h localapi.HoldView, indent string) {
	w := func(label, format string, args ...any) {
		fmt.Fprintf(c.out, "%s%-22s %s\n", indent, label, fmt.Sprintf(format, args...))
	}
	w("your setting", "%s", settingText(h.Mine))
	w(name+"'s setting", "%s", settingText(h.Theirs))
	w("their data here", "held %s (applies %s)", heldText(h.Here), holdText(h.Here.Effective))
	w("  frozen", "%s", frozenText(h.Here, name, "you"))
	if h.Here.WeekWindowS > 0 {
		w("  week", "%s deleted within %s", localapi.FormatQuota(uint64(h.Here.WeekMovedBytes)), windowText(h.Here.WeekWindowS))
	}
	if h.Here.WaitingApproval {
		w("  waiting", "for your approval: bwf hold %s approve", name)
	}
	if t := firstDataText(h.Here); t != "" {
		w("  first data", "%s", t)
	}
	if !h.There.Supported {
		w("your data there", "%s's bwf cannot delete yet; your copies there only grow", name)
	} else {
		w("your data there", "held %s (applies %s)", heldText(h.There), holdText(h.There.Effective))
		w("  frozen", "%s", frozenText(h.There, "you", name))
		if h.There.WeekWindowS > 0 {
			w("  week", "%s deleted within %s", localapi.FormatQuota(uint64(h.There.WeekMovedBytes)), windowText(h.There.WeekWindowS))
		}
		if p := h.There.OwnerSetting.Pending; p != nil {
			w("  pending there", "%s", settingText(h.There.OwnerSetting))
		}
		if t := firstDataText(h.There); t != "" {
			w("  first data", "%s", t)
		}
	}
	if h.FreezeRequested && !h.There.FrozenByOwner {
		w("  freeze there", "asked; sent when %s's server answers", name)
	}
	if h.PushError != "" {
		w("  problem", "could not send your settings: %s", h.PushError)
	}
}

// hold is "bwf hold [FRIEND [set V|approve|put-back]]".
func (c *cli) hold(g globals, args []string) error {
	fs := c.newFlagSet("hold", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	// --yes is still accepted; it replaces no confirmation any more: the
	// typed name is always needed (contracts §23.2.8).
	_ = fs.Bool("yes", false, "accepted for scripts; the friend's name is still needed (--confirm-name)")
	overrideFreeze := fs.Bool("override-freeze", false, "approve: delete the held files although the data is frozen")
	var confirmName *string
	fs.Func("confirm-name", "approve: the friend's name, instead of typing it", func(v string) error { confirmName = &v; return nil })
	there := fs.Bool("there", false, "put back on the friend's server")
	var sets stringList
	fs.Var(&sets, "set", "a backup set id to put back (repeatable)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	switch {
	case len(pos) == 0:
		list, err := c.api.Hold(cx)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, list)
		}
		if len(list.Partners) == 0 {
			fmt.Fprintln(c.out, "No friends yet.")
		}
		for i, p := range list.Partners {
			if i > 0 {
				fmt.Fprintln(c.out)
			}
			fmt.Fprintln(c.out, p.Partner)
			c.printHold(p.Partner, p.Hold, "  ")
		}
		return nil
	case len(pos) == 1:
		p, err := c.api.Partner(cx, pos[0])
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, p.Hold)
		}
		fmt.Fprintf(c.out, "Delete protection with %s\n", p.Name)
		c.printHold(p.Name, p.Hold, "  ")
		return nil
	}
	ref, sub := pos[0], pos[1]
	switch sub {
	case "set":
		if len(pos) != 3 {
			return usagef("usage: bwf hold FRIEND set DAYS|until-approved")
		}
		v, err := parseHoldValue(pos[2])
		if err != nil {
			return err
		}
		h, err := c.api.SetHold(cx, ref, v)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, h)
		}
		if p := h.Mine.Pending; p != nil {
			when := "at your next approval"
			if p.EffectiveAt != nil {
				when = "on " + formatTime(*p.EffectiveAt)
			}
			fmt.Fprintf(c.out, "Your delete hold becomes %s %s here (a shorter hold waits for the old one).\n", holdText(p.Value), when)
		} else {
			fmt.Fprintf(c.out, "Your delete hold is %s now here.\n", holdText(h.Mine.Value))
		}
		fmt.Fprintln(c.out, "Your friend's server applies its own delay to a shorter setting.")
		return nil
	case "approve":
		if len(pos) != 2 {
			return usagef("usage: bwf hold FRIEND approve [--override-freeze] [--confirm-name NAME]")
		}
		p, err := c.api.Partner(cx, ref)
		if err != nil {
			return err
		}
		if p.Hold.Here.Frozen() && !*overrideFreeze {
			return needOverride(p, "bwf hold "+p.Name+" approve")
		}
		// The approval covers what this prompt shows: the files held at
		// AsOf (later deletes stay held), and the pending shortenings
		// recorded by then (contracts §21.5.2).
		req := localapi.HoldApprove{Through: p.Hold.AsOf, OverrideFreeze: *overrideFreeze}
		for _, l := range heldWarnings(p) {
			fmt.Fprintln(c.errw, l)
		}
		for _, l := range approvalPromotes(p.Hold, p.Name) {
			fmt.Fprintln(c.errw, l)
		}
		if err := burstNeedsPrompt(p, confirmName, "bwf hold "+p.Name+" approve"); err != nil {
			return err
		}
		if err := c.confirmName(bufio.NewReader(c.stdin), p, confirmName); err != nil {
			return err
		}
		req.ConfirmBurst = p.Hold.BurstHere // shown above, and the name typed after it
		res, err := c.api.ApproveHold(cx, ref, req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, res)
		}
		fmt.Fprintln(c.out, res.Message)
		return nil
	case "put-back":
		if len(pos) != 2 {
			return usagef("usage: bwf hold FRIEND put-back [--there] [--set SET_ID]...")
		}
		where := localapi.WhereHere
		if *there {
			where = localapi.WhereThere
		}
		var last localapi.PutBackResult
		var total int64
		for {
			// A fresh deadline per call: each call is bounded (about 20 s
			// here, §21.5.4), and a large hold takes many of them.
			pcx, pcancel := ctx()
			res, err := c.api.PutBack(pcx, ref, where, sets)
			pcancel()
			if err != nil {
				return err
			}
			total += res.PutBack
			last = res
			if res.Remaining == 0 || where == localapi.WhereThere {
				break
			}
			fmt.Fprintf(c.errw, "%d files put back, %d left...\n", total, res.Remaining)
		}
		if *asJSON {
			return printJSON(c.out, last)
		}
		fmt.Fprintln(c.out, last.Message)
		if where == localapi.WhereThere && last.Remaining > 0 {
			fmt.Fprintln(c.out, "bwfd continues in the background; see bwf diagnose for the event at the end.")
		}
		return nil
	}
	return usagef("unknown hold command %q; use set, approve or put-back", sub)
}

// freeze is "bwf freeze|unfreeze FRIEND [--here|--there]".
func (c *cli) freeze(g globals, args []string, on bool) error {
	name := "freeze"
	if !on {
		name = "unfreeze"
	}
	fs := c.newFlagSet(name, &g)
	here := fs.Bool("here", false, "the friend's data on this server")
	there := fs.Bool("there", false, "your data on the friend's server")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*here && *there) {
		return usagef("usage: bwf %s FRIEND [--here|--there] [--json]", name)
	}
	where := localapi.WhereBoth
	switch {
	case *here:
		where = localapi.WhereHere
	case *there:
		where = localapi.WhereThere
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	var h localapi.HoldView
	if on {
		h, err = c.api.FreezeHold(cx, pos[0], where)
	} else {
		h, err = c.api.UnfreezeHold(cx, pos[0], where)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, h)
	}
	// Name the friend as the other commands do (alias, else display
	// name), not as typed; the reference typed is the fallback.
	friend := pos[0]
	if p, err := c.api.Partner(cx, pos[0]); err == nil && p.Name != "" {
		friend = p.Name
	}
	if where != localapi.WhereThere {
		fmt.Fprintf(c.out, "%s's data on this server: frozen %s\n", friend, frozenText(h.Here, friend, "you"))
		if !on && h.Here.FrozenByOwner {
			fmt.Fprintf(c.out, "%s froze its data here; only %s can unfreeze it.\n", friend, friend)
		}
	}
	if where != localapi.WhereHere {
		state := "not asked"
		if h.FreezeRequested {
			state = "asked"
		}
		fmt.Fprintf(c.out, "Your data on %s's server: freeze %s; there it is frozen %s\n", friend, state, frozenText(h.There, "you", friend))
		if !on && h.There.FrozenByStorer {
			fmt.Fprintf(c.out, "%s froze your data there; only %s can unfreeze it.\n", friend, friend)
		}
	}
	return nil
}

// printPurges prints set purges.
func (c *cli) printPurges(ps []localapi.SetPurge) {
	if len(ps) == 0 {
		fmt.Fprintln(c.out, "No backup set is being deleted from friends' servers.")
		return
	}
	for _, p := range ps {
		line := fmt.Sprintf("%s on %s: %s", p.SetID, p.Partner, p.State)
		switch p.State {
		case localapi.PurgeDeleting:
			line += fmt.Sprintf(" (%d files left)", p.FilesLeft)
		case localapi.PurgeHeld:
			line += fmt.Sprintf(" (gone there; %s held", localapi.FormatQuota(uint64(p.HeldBytes)))
			if !p.NextPurgeAt.IsZero() {
				line += " until " + formatTimeOr(p.NextPurgeAt, "not planned")
			}
			line += ")"
		case localapi.PurgeUnsupported:
			line += fmt.Sprintf(" (%s's bwf cannot delete yet: older version)", p.Partner)
		case localapi.PurgeFrozen:
			line += " (frozen: nothing is deleted)"
		}
		if p.LastError != "" {
			line += "; last error: " + p.LastError
		}
		fmt.Fprintln(c.out, line)
	}
}

// setPurge is "bwf set purge SET_ID [--from FRIEND]... [--cancel]".
func (c *cli) setPurge(g globals, args []string) error {
	fs := c.newFlagSet("set purge", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	cancelIt := fs.Bool("cancel", false, "stop deleting")
	var from stringList
	fs.Var(&from, "from", "a friend (repeatable; default every friend that holds it)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf set purge SET_ID [--from FRIEND]... [--cancel] [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	var list localapi.SetPurgeList
	if *cancelIt {
		if len(from) > 1 {
			return usagef("--cancel takes at most one --from")
		}
		friend := ""
		if len(from) == 1 {
			friend = from[0]
		}
		list, err = c.api.CancelSetPurge(cx, pos[0], friend)
	} else {
		list, err = c.api.PurgeSet(cx, pos[0], from)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, list)
	}
	c.printPurges(list.Purges)
	return nil
}

// setPurges is "bwf set purges".
func (c *cli) setPurges(g globals, args []string) error {
	fs := c.newFlagSet("set purges", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("usage: bwf set purges [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	list, err := c.api.SetPurges(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, list)
	}
	c.printPurges(list.Purges)
	return nil
}

// holdLine is bwf status's line for a partner when anything is held or
// frozen ("1.2 GB held here until 2027-01-04; frozen by Bob"), else "".
func holdLine(name string, h localapi.HoldView) string {
	var parts []string
	area := func(a localapi.HoldArea, where string) {
		if a.HeldFiles > 0 {
			s := localapi.FormatQuota(uint64(a.HeldBytes)) + " held " + where
			switch {
			case a.Frozen():
			case !a.NextPurgeAt.IsZero():
				s += " until " + formatLayout(a.NextPurgeAt, "2006-01-02")
			case a.WaitingApproval:
				s += " until approved"
			}
			parts = append(parts, s)
		}
	}
	area(h.Here, "here")
	area(h.There, "there")
	// Who froze it: each side's own flag.
	var by []string
	if h.Here.FrozenByOwner || h.There.FrozenByStorer {
		by = append(by, name)
	}
	if h.Here.FrozenByStorer || h.There.FrozenByOwner {
		by = append(by, "you")
	}
	if len(by) > 0 {
		parts = append(parts, "frozen by "+strings.Join(by, " and "))
	}
	return strings.Join(parts, "; ")
}
