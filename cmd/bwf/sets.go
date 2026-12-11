package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/restoreplan"
)

// Backup sets and the recovery sheet on the command line (contracts
// §19.4.2).

// listFlag is a repeatable string flag (--source P --source Q).
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// setFlags are the flags of "set create" and "set edit".
type setFlags struct {
	fs                                  *flag.FlagSet
	label                               *string
	sources, excludes, to               listFlag
	allFriends                          *bool
	every, at, jitter                   *string
	keepDaily, keepWeekly               *int
	keepMonthly, keepYearly             *int
	paused                              *bool
	asJSON                              *bool
	noExcludes, homeOnly, pause, resume *bool // edit only

	preset, keep *string // contracts §32.4 (easy.go)
}

func (c *cli) newSetFlags(name string, g *globals, edit bool) *setFlags {
	f := &setFlags{fs: c.newFlagSet(name, g)}
	fs := f.fs
	f.label = fs.String("label", "", "the set's name (local; never sent to friends)")
	fs.Var(&f.sources, "source", "a directory or file to back up (repeat for more)")
	fs.Var(&f.excludes, "exclude", "a restic exclude pattern (repeat for more)")
	fs.Var(&f.to, "to", "a friend the set goes to (repeat for more)")
	f.allFriends = fs.Bool("all-friends", false, "the set goes to every friend, present and future")
	f.every = fs.String("every", "", "how often: 1h..12h or 1d..7d")
	f.at = fs.String("at", "", "the daily slot, HH:MM local time")
	f.jitter = fs.String("jitter", "", "random delay, 0 to 1h")
	f.keepDaily = fs.Int("keep-daily", 0, "")
	f.keepWeekly = fs.Int("keep-weekly", 0, "")
	f.keepMonthly = fs.Int("keep-monthly", 0, "")
	f.keepYearly = fs.Int("keep-yearly", 0, "")
	f.paused = fs.Bool("paused", false, "create the set paused")
	f.asJSON = fs.Bool("json", false, "print JSON")
	// --home-only on create too (contracts §26.2.4): say it without the
	// question at a terminal.
	f.homeOnly = fs.Bool("home-only", false, "the set goes to no friend")
	f.addEasyFlags()
	if edit {
		f.noExcludes = fs.Bool("no-excludes", false, "remove every exclude pattern")
		f.pause = fs.Bool("pause", false, "pause the set")
		f.resume = fs.Bool("resume", false, "resume the set")
	}
	return f
}

// request builds the SetRequest from the flags given (only those).
func (f *setFlags) request() (localapi.SetRequest, error) {
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	var req localapi.SetRequest
	if given["label"] {
		req.Label = f.label
	}
	if given["source"] {
		srcs := make([]string, len(f.sources))
		for i, s := range f.sources {
			// The daemon wants absolute paths; the CLI resolves relative
			// ones against the current directory, as the user means.
			abs, err := filepath.Abs(s)
			if err != nil {
				return req, usagef("--source %s: %v", s, err)
			}
			srcs[i] = abs
		}
		req.Sources = &srcs
	}
	if given["exclude"] {
		ex := slices.Clone([]string(f.excludes))
		req.Excludes = &ex
	}
	if given["no-excludes"] && *f.noExcludes {
		if given["exclude"] {
			return req, usagef("--no-excludes cannot be combined with --exclude")
		}
		req.Excludes = &[]string{}
	}
	if given["to"] {
		to := slices.Clone([]string(f.to))
		req.Destinations = &to
	}
	if given["home-only"] && *f.homeOnly {
		if given["to"] || (given["all-friends"] && *f.allFriends) {
			return req, usagef("--home-only cannot be combined with --to or --all-friends")
		}
		req.Destinations = &[]string{}
		req.AllFriends = ptrTo(false)
	}
	if given["all-friends"] {
		if *f.allFriends && given["to"] {
			return req, usagef("give either --to or --all-friends, not both")
		}
		req.AllFriends = ptrTo(*f.allFriends)
	}
	if given["every"] || given["at"] || given["jitter"] {
		req.Schedule = &localapi.SetScheduleRequest{}
		if given["every"] {
			d, err := parseDays(*f.every)
			if err != nil || d <= 0 {
				return req, usagef("--every: use for example 6h, 24h, 1d or 7d")
			}
			req.Schedule.IntervalS = ptrTo(int64(d / time.Second))
		}
		if given["at"] {
			req.Schedule.At = f.at
		}
		if given["jitter"] {
			d, err := parseDays(*f.jitter)
			if err != nil {
				return req, usagef("--jitter: use for example 30m, 1h or 0")
			}
			req.Schedule.JitterS = ptrTo(int64(d / time.Second))
		}
	}
	keeps := []struct {
		name string
		v    *int
		out  func(r *localapi.SetRetentionRequest) **int
	}{
		{"keep-daily", f.keepDaily, func(r *localapi.SetRetentionRequest) **int { return &r.KeepDaily }},
		{"keep-weekly", f.keepWeekly, func(r *localapi.SetRetentionRequest) **int { return &r.KeepWeekly }},
		{"keep-monthly", f.keepMonthly, func(r *localapi.SetRetentionRequest) **int { return &r.KeepMonthly }},
		{"keep-yearly", f.keepYearly, func(r *localapi.SetRetentionRequest) **int { return &r.KeepYearly }},
	}
	for _, k := range keeps {
		if !given[k.name] {
			continue
		}
		if req.Retention == nil {
			req.Retention = &localapi.SetRetentionRequest{}
		}
		*k.out(req.Retention) = ptrTo(*k.v)
	}
	if given["paused"] {
		req.Paused = f.paused
	}
	if given["pause"] && *f.pause {
		if given["resume"] && *f.resume {
			return req, usagef("give either --pause or --resume, not both")
		}
		req.Paused = ptrTo(true)
	}
	if given["resume"] && *f.resume {
		req.Paused = ptrTo(false)
	}
	return req, f.applyKeep(&req)
}

func ptrTo[T any](v T) *T { return &v }

// set runs "bwf set ...".
func (c *cli) set(g globals, args []string) error {
	if len(args) == 0 {
		return usagef("usage: bwf set create|list|show|edit|delete|run ...")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "create":
		return c.setCreate(g, rest)
	case "list", "ls":
		return c.setList(g, rest)
	case "show":
		return c.setShow(g, rest)
	case "edit":
		return c.setEdit(g, rest)
	case "delete", "rm":
		return c.setDelete(g, rest)
	case "run":
		return c.setRun(g, rest)
	case "purge":
		return c.setPurge(g, rest)
	case "purges":
		return c.setPurges(g, rest)
	case "fetch":
		return c.setFetch(g, rest)
	}
	return usagef("unknown set command %q; use create, list, show, edit, delete, run, purge, purges or fetch", sub)
}

func (c *cli) setCreate(g globals, args []string) error {
	f := c.newSetFlags("set create", &g, false)
	pos, err := parseArgs(f.fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("set create takes no arguments (give the name with --label)")
	}
	req, err := f.request()
	if err != nil {
		return err
	}
	if req.Label == nil {
		return usagef("set create needs --label")
	}
	if req.Sources == nil && !f.hasPreset() {
		return usagef("set create needs at least one --source (or --preset)")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	if err := c.applyPreset(f, &req); err != nil {
		return err
	}
	c.printSourceSizes(*req.Sources, *f.asJSON)
	// Where the set goes (contracts §26.2.4): asked when nothing says
	// and a person can answer, as bwf device add does; else home only.
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if !given["to"] && !given["all-friends"] && !given["home-only"] {
		all, ids := c.askFriends(bufio.NewReader(c.stdin), "this set's backups", *f.asJSON, true)
		switch {
		case all:
			req.AllFriends = ptrTo(true)
		case len(ids) > 0:
			req.Destinations, req.AllFriends = &ids, ptrTo(false)
		default:
			c.homeOnlyNote(true, *f.asJSON, "set's backups", "bwf set edit "+strconv.Quote(*req.Label)+" --to FRIEND")
		}
	}
	cx, cancel := ctx()
	defer cancel()
	before, err := c.api.Recovery(cx)
	if err != nil {
		return err
	}
	s, err := c.api.CreateSet(cx, req)
	if err != nil {
		return err
	}
	if *f.asJSON {
		return printJSON(c.out, s)
	}
	fmt.Fprintf(c.out, "Backup set %q created (ID %s).\n", s.Label, s.ID)
	c.noteClashes(s.Sources)
	c.printSet(s)
	if !s.AllFriends && len(s.Destinations) == 0 {
		fmt.Fprintln(c.out, "\nThis set is home only: it goes to no friend. Add friends with: bwf set edit "+shortRef(s)+" --to NAME")
	}
	if !before.Initialized {
		fmt.Fprintln(c.out, "\nA household key was created for your backup sets. Save the recovery sheet now:")
		fmt.Fprintln(c.out, "  bwf recovery show      print it")
		fmt.Fprintln(c.out, "  bwf recovery confirm   check that you saved it")
		fmt.Fprintln(c.out, "Without it, nobody can read your backups if this server is lost.")
	}
	return nil
}

func (c *cli) setList(g globals, args []string) error {
	fs := c.newFlagSet("set list", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("set list takes no arguments")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	l, err := c.api.Sets(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, l)
	}
	if len(l.Sets) == 0 {
		fmt.Fprintln(c.out, "No backup sets yet. Make one with: bwf set create --label Photos --source /srv/photos --to FRIEND")
	} else {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tLABEL\tSOURCES\tGOES TO\tSCHEDULE\tPAUSED")
		for _, s := range l.Sets {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID[:8], s.Label, strings.Join(s.Sources, ", "),
				goesToText(s), scheduleText(s.Schedule), yesNo(s.Paused))
		}
		tw.Flush()
	}
	if l.Recovery.Warning != "" {
		fmt.Fprintln(c.out, "\nwarning: "+l.Recovery.Warning)
	}
	return nil
}

func (c *cli) setShow(g globals, args []string) error {
	fs := c.newFlagSet("set show", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf set show REF [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	s, err := c.api.Set(cx, pos[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, s)
	}
	fmt.Fprintln(c.out, s.Label)
	c.printSet(s)
	return nil
}

func (c *cli) setEdit(g globals, args []string) error {
	f := c.newSetFlags("set edit", &g, true)
	pos, err := parseArgs(f.fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf set edit REF [flags]")
	}
	req, err := f.request()
	if err != nil {
		return err
	}
	if req == (localapi.SetRequest{}) && !f.hasPreset() {
		return usagef("set edit: nothing to change")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	if err := c.applyPreset(f, &req); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	// Only to print what changed.
	before, err := c.api.Set(cx, pos[0])
	if err != nil {
		return err
	}
	after, err := c.api.UpdateSet(cx, before.ID, req)
	if err != nil {
		return err
	}
	if *f.asJSON {
		return printJSON(c.out, after)
	}
	changes := setChanges(before, after)
	if len(changes) == 0 {
		fmt.Fprintf(c.out, "Backup set %q: nothing changed.\n", after.Label)
		return nil
	}
	fmt.Fprintf(c.out, "Backup set %q changed:\n", after.Label)
	for _, ch := range changes {
		fmt.Fprintln(c.out, "  "+ch)
	}
	c.noteClashes(after.Sources)
	return nil
}

// noteClashes says, on standard error, which folders a restore would
// rename because an earlier folder has their name (contracts §19.12.1).
func (c *cli) noteClashes(sources []string) {
	for _, cl := range restoreplan.Clashes(sources) {
		fmt.Fprintf(c.errw, "note: %s and %s have the same name: a restore calls the second one %q.\n", cl.First, cl.Second, cl.Name)
	}
}

func (c *cli) setDelete(g globals, args []string) error {
	fs := c.newFlagSet("set delete", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	purge := fs.Bool("purge-friends", false, "also delete the copies on friends' servers, through their delete hold")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf set delete REF [--purge-friends] [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	if *purge {
		res, err := c.api.DeleteSetPurgingFriends(cx, pos[0])
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, res)
		}
		fmt.Fprintf(c.out, "Backup set %q (ID %s) deleted: it is no longer backed up.\n", res.Set.Label, res.Set.ID)
		fmt.Fprintf(c.out, "The local repository stays at %s.\n", res.Set.LocalRepo)
		for _, p := range res.Purges {
			switch p.State {
			case localapi.PurgeUnsupported:
				fmt.Fprintf(c.out, "  %s: waits (%s's bwf cannot delete yet: older version)\n", p.Partner, p.Partner)
			case localapi.PurgeFrozen:
				fmt.Fprintf(c.out, "  %s: waits (frozen there)\n", p.Partner)
			default:
				fmt.Fprintf(c.out, "  %s: its copy is deleted there and held for the delete protection period, then removed\n", p.Partner)
			}
		}
		if len(res.Purges) == 0 {
			fmt.Fprintln(c.out, "No friend holds a copy.")
		}
		return nil
	}
	s, err := c.api.DeleteSet(cx, pos[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, s)
	}
	fmt.Fprintf(c.out, "Backup set %q (ID %s) deleted: it is no longer backed up.\n", s.Label, s.ID)
	fmt.Fprintln(c.out, "Nothing was deleted from disk:")
	fmt.Fprintf(c.out, "  the local repository stays at %s\n", s.LocalRepo)
	if len(s.Destinations) > 0 {
		names := make([]string, len(s.Destinations))
		for i, d := range s.Destinations {
			names[i] = d.Partner
		}
		fmt.Fprintf(c.out, "  the copies on %s stay, and still count against those friends' quotas\n", strings.Join(names, ", "))
	}
	return nil
}

// printSet prints a set's fields.
func (c *cli) printSet(s localapi.Set) {
	fmt.Fprintf(c.out, "  id                 %s\n", s.ID)
	fmt.Fprintf(c.out, "  label              %s\n", s.Label)
	if s.Source == "device" {
		// A device set (contracts §24.12): no sources or schedule here.
		if s.Device != "" {
			fmt.Fprintf(c.out, "  %-18s %s\n", "backed up by", "the client "+s.Device)
		} else if !s.DeviceRevokedAt.IsZero() {
			fmt.Fprintf(c.out, "  %-18s %s\n", "client", "its client was removed on "+formatTime(s.DeviceRevokedAt))
		}
		if !s.LastSnapshotArrivedAt.IsZero() {
			fmt.Fprintf(c.out, "  %-18s %s\n", "last arrival", formatTime(s.LastSnapshotArrivedAt))
		}
		if s.TimeMismatch > 0 {
			fmt.Fprintf(c.out, "  %-18s %d snapshots with a time that does not match their arrival (kept)\n", "excluded", s.TimeMismatch)
		}
	}
	for i, src := range s.Sources {
		fmt.Fprintf(c.out, "  %-18s %s\n", map[bool]string{true: "sources", false: ""}[i == 0], src)
	}
	for i, x := range s.Excludes {
		fmt.Fprintf(c.out, "  %-18s %s\n", map[bool]string{true: "excludes", false: ""}[i == 0], x)
	}
	fmt.Fprintf(c.out, "  goes to            %s\n", goesToText(s))
	for _, d := range s.Destinations {
		fmt.Fprintf(c.out, "    %-16s since %s; copy: %s\n", d.Partner, formatTime(d.AddedAt), mirrorLine(d.Mirror))
	}
	if s.Source != "device" {
		fmt.Fprintf(c.out, "  schedule           %s\n", scheduleText(s.Schedule))
	}
	r := s.Retention
	fmt.Fprintf(c.out, "  keeps              %d daily, %d weekly, %d monthly, %d yearly\n", r.KeepDaily, r.KeepWeekly, r.KeepMonthly, r.KeepYearly)
	fmt.Fprintf(c.out, "  paused             %s\n", yesNo(s.Paused))
	fmt.Fprintf(c.out, "  created            %s\n", formatTime(s.CreatedAt))
	fmt.Fprintf(c.out, "  local repository   %s\n", s.LocalRepo)
	c.printRun(s)
}

// shortRef is how messages name a set for a later command.
func shortRef(s localapi.Set) string {
	if strings.ContainsAny(s.Label, " \t'\"\\$`") {
		return s.ID[:8]
	}
	return s.Label
}

// goesToText is the GOES TO cell.
func goesToText(s localapi.Set) string {
	switch {
	case s.AllFriends:
		return "all friends"
	case len(s.Destinations) == 0:
		return "home only"
	}
	names := make([]string, len(s.Destinations))
	for i, d := range s.Destinations {
		names[i] = d.Partner
	}
	return strings.Join(names, ", ")
}

// scheduleText is the SCHEDULE cell: "daily at 03:17 (±30m)".
func scheduleText(sc localapi.SetSchedule) string {
	every := "every " + formatSeconds(sc.IntervalS)
	if sc.IntervalS == 86400 {
		every = "daily"
	}
	s := every + " at " + sc.At
	if sc.JitterS > 0 {
		s += " (+" + formatSeconds(sc.JitterS) + ")"
	}
	return s
}

// setChanges lists what differs between two versions of a set.
func setChanges(a, b localapi.Set) []string {
	var out []string
	add := func(name, from, to string) {
		if from != to {
			out = append(out, fmt.Sprintf("%-12s %s -> %s", name, from, to))
		}
	}
	add("label", a.Label, b.Label)
	add("sources", strings.Join(a.Sources, ", "), strings.Join(b.Sources, ", "))
	add("excludes", strings.Join(a.Excludes, ", "), strings.Join(b.Excludes, ", "))
	add("goes to", goesToText(a), goesToText(b))
	add("schedule", scheduleText(a.Schedule), scheduleText(b.Schedule))
	ra, rb := a.Retention, b.Retention
	add("keeps", fmt.Sprintf("%d/%d/%d/%d", ra.KeepDaily, ra.KeepWeekly, ra.KeepMonthly, ra.KeepYearly),
		fmt.Sprintf("%d/%d/%d/%d", rb.KeepDaily, rb.KeepWeekly, rb.KeepMonthly, rb.KeepYearly))
	add("paused", yesNo(a.Paused), yesNo(b.Paused))
	return out
}

// ---- recovery

func (c *cli) recovery(g globals, args []string) error {
	sub := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := c.newFlagSet("recovery "+sub, &g)
	asJSON := fs.Bool("json", false, "print JSON")
	adoptFrom := fs.String("from", "", "adopt: the friend whose copy gives the label and sources")
	adoptTo := fs.String("to", "", "adopt: the friends the set goes to, comma-separated (default: every friend holding it)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	want := map[string]int{"status": 0, "init": 0, "show": 0, "confirm": 0, "import": 0, "remote-sets": 0, "adopt": 1, "password": 1}
	n, ok := want[sub]
	switch {
	case !ok:
		return usagef("unknown recovery command %q; use status, init, show, confirm, import, remote-sets, adopt or password", sub)
	case sub == "adopt" && len(pos) == 2:
		// The older form: FRIEND SET_ID.
		*adoptFrom, pos = pos[0], pos[1:]
	case sub == "adopt" && len(pos) != 1:
		return usagef("usage: bwf recovery adopt SET_ID [--from FRIEND] [--to FRIEND,...]")
	case sub == "password" && len(pos) != 1:
		return usagef("usage: bwf recovery password SET_ID (the sheet's 42 words on standard input)")
	case len(pos) != n:
		return usagef("recovery %s takes no arguments", sub)
	}
	if sub == "password" {
		return c.recoveryPassword(pos[0]) // offline: no bwfd
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	switch sub {
	case "import":
		return c.recoveryImport(cx, *asJSON)
	case "remote-sets":
		return c.recoveryRemoteSets(cx, *asJSON)
	case "adopt":
		var to []string
		for _, f := range strings.Split(*adoptTo, ",") {
			if f = strings.TrimSpace(f); f != "" {
				to = append(to, f)
			}
		}
		from := *adoptFrom
		if from == "" {
			if from, err = c.bestHolder(cx, pos[0]); err != nil {
				return err
			}
			if from == "" {
				return fmt.Errorf("no friend reports a copy of %s; see bwf recovery remote-sets", pos[0])
			}
		}
		return c.recoveryAdopt(cx, from, pos[0], to, *asJSON)
	case "status":
		rs, err := c.api.Recovery(cx)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, rs)
		}
		c.printRecovery(rs)
		return nil
	case "init":
		if _, err := c.api.RecoveryInit(cx); err != nil {
			return err
		}
		if !*asJSON {
			fmt.Fprintln(c.out, "A household key was created. This is its recovery sheet:")
			fmt.Fprintln(c.out)
		}
		return c.showSheet(cx, *asJSON)
	case "show":
		return c.showSheet(cx, *asJSON)
	}
	return c.confirmSheet(cx, *asJSON)
}

func (c *cli) printRecovery(rs localapi.RecoveryStatus) {
	if !rs.Initialized {
		fmt.Fprintln(c.out, "No household key yet: the first backup set creates one (or: bwf recovery init).")
		return
	}
	fmt.Fprintf(c.out, "Household key created %s.\n", formatTime(rs.CreatedAt))
	if rs.SheetShownAt.IsZero() {
		fmt.Fprintln(c.out, "The recovery sheet has never been shown: bwf recovery show")
	} else {
		fmt.Fprintf(c.out, "Recovery sheet last shown %s.\n", formatTime(rs.SheetShownAt))
	}
	if rs.Confirmed {
		fmt.Fprintf(c.out, "Confirmed %s.\n", formatTime(rs.ConfirmedAt))
	} else {
		fmt.Fprintln(c.out, "Not confirmed: bwf recovery confirm")
	}
	if rs.Warning != "" {
		fmt.Fprintln(c.out, "\nwarning: "+rs.Warning)
	}
}

func (c *cli) showSheet(cx context.Context, asJSON bool) error {
	sh, err := c.api.RecoverySheet(cx)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, sh)
	}
	fmt.Fprint(c.out, sh.Text)
	fmt.Fprintln(c.out, "\nThen check that you saved it: bwf recovery confirm")
	return nil
}

// sheetPlace returns the row (1..8) and the place in the row (1..4) of
// key word n (1..32), for prompts such as "Word 7 (row 2, word 3)": the
// sheet prints the key words 4 to a row (contracts §19.2.3). It is
// household.KeyWordRow, which the CLI does not import: the CLI never
// handles the key, only the words the daemon shows and the words typed
// back (contracts §19, import rules; a test checks that they agree).
func sheetPlace(n int) (row, col int) {
	return (n-1)/4 + 1, (n-1)%4 + 1
}

// confirmSheet asks for a challenge and reads the four words, one per
// line, from standard input (never from the command line, so that they
// stay out of the shell history and the process list). Prompts go to
// standard error.
func (c *cli) confirmSheet(cx context.Context, asJSON bool) error {
	ch, err := c.api.RecoveryChallenge(cx)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.errw, "Type these words from your recovery sheet, one per line (the first 4 letters are enough):")
	in := bufio.NewReader(c.stdin)
	words := make([]string, 0, len(ch.Positions))
	for _, p := range ch.Positions {
		row, col := sheetPlace(p)
		fmt.Fprintf(c.errw, "Word %d (row %d, word %d): ", p, row, col)
		line, err := in.ReadString('\n')
		if err != nil && (strings.TrimSpace(line) == "" || !errors.Is(err, io.EOF)) {
			fmt.Fprintln(c.errw)
			return errors.New("not enough words on standard input")
		}
		words = append(words, strings.TrimSpace(line))
	}
	res, err := c.api.RecoveryConfirm(cx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: words})
	if err != nil {
		return err
	}
	if asJSON {
		if err := printJSON(c.out, res); err != nil {
			return err
		}
	} else if res.Confirmed {
		fmt.Fprintln(c.out, "Confirmed.")
	}
	if !res.Confirmed {
		pos := make([]string, len(res.Wrong))
		for i, p := range res.Wrong {
			row, col := sheetPlace(p)
			pos[i] = fmt.Sprintf("word %d (row %d, word %d)", p, row, col)
		}
		return errors.New("not confirmed: wrong " + strings.Join(pos, ", ") + "; check the sheet and run bwf recovery confirm again")
	}
	return nil
}

// setsLine is the "Backup sets: N (M with friends)" line of bwf status.
func setsLine(sets []localapi.Set) string {
	with := 0
	for _, s := range sets {
		if s.AllFriends || len(s.Destinations) > 0 {
			with++
		}
	}
	return "Backup sets: " + strconv.Itoa(len(sets)) + " (" + strconv.Itoa(with) + " with friends)"
}
