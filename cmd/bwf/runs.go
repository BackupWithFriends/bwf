package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/backupwithfriends/bwf/internal/household"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Commands of M5b slice 2 (contracts §19.9 to §19.12): running a set,
// snapshots, restore and household recovery.

// setRun is `bwf set run REF`: a backup of the set now.
func (c *cli) setRun(g globals, args []string) error {
	fs := c.newFlagSet("set run", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	wait := fs.Bool("wait", false, "wait until the backup has ended; exit 1 if it failed")
	tmo := timeoutFlag(fs)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf set run REF [--wait [--timeout DURATION]] [--json]")
	}
	limit, err := parseTimeout(*tmo, *wait)
	if err != nil {
		return err
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	var base localapi.Set
	if *wait {
		// The run the daemon records is told from an earlier one by its
		// start time.
		if base, err = c.api.Set(cx, pos[0]); err != nil {
			return err
		}
	}
	s, err := c.api.RunSet(cx, pos[0])
	if err != nil {
		return err
	}
	if !*wait {
		if *asJSON {
			return printJSON(c.out, s)
		}
		fmt.Fprintf(c.out, "Backup of %q started. Follow it with: bwf set show %s\n", s.Label, shortRef(s))
		return nil
	}
	for s.Run.State == localapi.RunWaiting || s.Run.State == localapi.RunRunning {
		if limit.expired() {
			return limit.err("the backup of " + strconv.Quote(s.Label) + " to end (it keeps running; see bwf set show " + shortRef(s) + ")")
		}
		time.Sleep(pollInterval / 4)
		wx, wcancel := context.WithTimeout(context.Background(), 30*time.Second)
		s, err = c.api.Set(wx, pos[0])
		wcancel()
		if err != nil {
			return err
		}
	}
	if *asJSON {
		if err := printJSON(c.out, s); err != nil {
			return err
		}
	}
	switch {
	case s.Run.LastError != "":
		return errors.New("the backup of " + strconv.Quote(s.Label) + " failed: " + s.Run.LastError)
	case !s.Run.LastRunAt.After(base.Run.LastRunAt):
		return errors.New("the backup of " + strconv.Quote(s.Label) + " did not run (state: " + s.Run.State + ")")
	}
	if !*asJSON {
		fmt.Fprintf(c.out, "Backup of %q done.\n", s.Label)
		if s.Run.Warning != "" {
			fmt.Fprintf(c.out, "warning: %s\n", s.Run.Warning)
		}
	}
	return nil
}

// snapshots is `bwf snapshots SET [--from local|FRIEND] [--json]`.
func (c *cli) snapshots(g globals, args []string) error {
	fs := c.newFlagSet("snapshots", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	from := fs.String("from", "local", `"local" or a friend`)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		// A device has one set: its snapshots on the box (§24.12).
		if err := c.connect(g); err != nil {
			return err
		}
		return c.deviceSnapshots(*asJSON)
	}
	if len(pos) != 1 {
		return usagef("usage: bwf snapshots SET [--from local|FRIEND] [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	l, err := c.api.Snapshots(cx, pos[0], *from)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, l)
	}
	defer func() {
		for _, w := range l.Warnings {
			fmt.Fprintf(c.out, "warning: %s\n", w)
		}
	}()
	if len(l.Snapshots) == 0 {
		fmt.Fprintf(c.out, "No snapshots (%s).\n", fromWords(l.From))
		return nil
	}
	fmt.Fprintf(c.out, "Snapshots (%s):\n", fromWords(l.From))
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  ID\tTIME\tLABEL\tPATHS")
	for _, s := range l.Snapshots {
		id := s.ID
		if len(id) > 8 {
			id = id[:8]
		}
		line := fmt.Sprintf("  %s\t%s\t%s\t%s", id, formatTime(s.Time), s.TagsLabel, strings.Join(s.Paths, ", "))
		if !s.ArrivedAt.IsZero() {
			// A device set: when it reached the box (contracts §24.10).
			line += "\tarrived " + formatTime(s.ArrivedAt)
			if s.Consistent != nil && !*s.Consistent {
				line += " (time does not match: excluded from retention)"
			}
		}
		fmt.Fprintln(tw, line)
	}
	return tw.Flush()
}

// restore is `bwf restore SET [--from local|FRIEND] [--snapshot ID]
// --target DIR [--to FOLDER=DEST]... [--include PATH]... [--plan] [--wait]
// [--json]`, and `bwf restore --cancel JOB` to stop a running restore.
// Each backed-up folder goes to DIR\<its name>, or to its --to
// destination (contracts §19.12.1).
func (c *cli) restore(g globals, args []string) error {
	fs := c.newFlagSet("restore", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	cancelJob := fs.String("cancel", "", "stop the running restore with this job ID")
	from := fs.String("from", "local", `"local" or a friend`)
	snapshot := fs.String("snapshot", "latest", `"latest" or a snapshot ID`)
	target := fs.String("target", "", "the folder each backed-up folder is restored into, as DIR/<its name>")
	plan := fs.Bool("plan", false, "only show where each folder would go")
	var dests listFlag
	fs.Var(&dests, "to", "FOLDER=DEST: restore this backed-up folder into DEST instead; FOLDER= leaves it out (repeatable)")
	force := fs.Bool("force", false, "restore into a folder that is not mounted into the container, although the files are lost when it is recreated")
	wait := fs.Bool("wait", false, "wait until the restore has ended")
	tmo := timeoutFlag(fs)
	var includes listFlag
	fs.Var(&includes, "include", "restore only this path (repeatable)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	destMap, err := parseDests(dests)
	if err != nil {
		return err
	}
	given := *target != "" || len(destMap) > 0
	if len(pos) >= 1 && pos[0] == "status" && !given && *cancelJob == "" {
		// bwf restore status [JOB]; a set that is called "status" is
		// restored with --target, as every restore is.
		if len(pos) > 2 {
			return usagef("usage: bwf restore status [JOB] [--json]")
		}
		return c.restoreStatus(g, pos[1:], *asJSON)
	}
	limit, err := parseTimeout(*tmo, *wait)
	if err != nil {
		return err
	}
	if *cancelJob != "" {
		if len(pos) != 0 {
			return usagef("usage: bwf restore --cancel JOB")
		}
		if err := c.connect(g); err != nil {
			return err
		}
		cx, cancel := ctx()
		defer cancel()
		job, err := c.api.CancelRestore(cx, *cancelJob)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, job)
		}
		if job.State == localapi.RestoreRunning {
			fmt.Fprintf(c.out, "Restore %s is being stopped; the files restored so far stay in %s.\n", job.ID, jobPlaces(job))
		} else {
			fmt.Fprintf(c.out, "Restore %s had already ended (%s).\n", job.ID, job.State)
		}
		return nil
	}
	if len(pos) == 0 && given {
		// A device restores from its one set on the box (§24.12).
		if err := c.connect(g); err != nil {
			return err
		}
		fromGiven := false
		fs.Visit(func(f *flag.Flag) { fromGiven = fromGiven || (f.Name == "from" && f.Value.String() != "local") })
		if fromGiven {
			return fmt.Errorf("this client restores only from its server, not from %s; --from is for a server. A friend's copy of this client's backups is restored on the server: bwf restore SET --from FRIEND --target DIR", *from)
		}
		cx, cancel := ctx()
		job, err := c.api.DeviceRestore(cx, localapi.DeviceRestoreRequest{Snapshot: *snapshot, Target: *target, Include: includes,
			Force: *force, Destinations: destMap, Plan: *plan})
		cancel()
		if err != nil {
			return err
		}
		return c.followRestore(job, *wait, *asJSON, limit)
	}
	if len(pos) != 1 || !given {
		return usagef("usage: bwf restore SET [--from local|FRIEND] [--snapshot ID] --target DIR [--to FOLDER=DEST]... [--include PATH]... [--plan] [--force] [--wait [--timeout DURATION]] [--json]\n       bwf restore --cancel JOB\n       bwf restore status [JOB] [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	job, err := c.api.Restore(cx, pos[0], localapi.RestoreRequest{From: *from, Snapshot: *snapshot, Target: *target, Include: includes,
		Force: *force, Destinations: destMap, Plan: *plan})
	cancel()
	if err != nil {
		return err
	}
	return c.followRestore(job, *wait, *asJSON, limit)
}

// restoreStatus is `bwf restore status [JOB] [--json]`: the restore jobs
// bwfd keeps (the last 20, lost when it restarts), newest first, or one.
func (c *cli) restoreStatus(g globals, pos []string, asJSON bool) error {
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	if len(pos) == 1 {
		job, err := c.api.RestoreStatus(cx, pos[0])
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(c.out, job)
		}
		c.printRestoreJob(job)
		return nil
	}
	l, err := c.api.Restores(cx)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, l)
	}
	if len(l.Restores) == 0 {
		fmt.Fprintln(c.out, "No restores since bwfd started.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "JOB\tSTATE\tFROM\tSTARTED\tTARGET")
	for _, j := range l.Restores {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", j.ID, j.State, fromWords(j.From), formatTime(j.StartedAt), jobPlaces(j))
	}
	return tw.Flush()
}

// printRestoreJob prints one restore job in words.
func (c *cli) printRestoreJob(j localapi.RestoreJob) {
	fmt.Fprintf(c.out, "Restore %s: %s\n", j.ID, j.State)
	fmt.Fprintf(c.out, "  from     %s\n", fromWords(j.From))
	for _, f := range j.Folders {
		fmt.Fprintf(c.out, "  folder   %s -> %s\n", f.From, f.To)
	}
	if len(j.Folders) == 0 {
		fmt.Fprintf(c.out, "  target   %s\n", j.Target)
	}
	fmt.Fprintf(c.out, "  started  %s\n", formatTime(j.StartedAt))
	if !j.EndedAt.IsZero() {
		fmt.Fprintf(c.out, "  ended    %s\n", formatTime(j.EndedAt))
	}
	if j.State != localapi.RestoreRunning {
		fmt.Fprintf(c.out, "  files    %d (%s)\n", j.Files, localapi.FormatQuota(uint64(max(j.Bytes, 0))))
	}
	if j.Error != "" {
		fmt.Fprintf(c.out, "  error    %s\n", j.Error)
	}
	for _, w := range j.Warnings {
		fmt.Fprintf(c.out, "  warning  %s\n", w)
	}
}

// followRestore prints a started restore, or with wait follows it to its
// end.
func (c *cli) followRestore(job localapi.RestoreJob, wait, asJSON bool, limit waitLimit) error {
	var err error
	if job.State == localapi.RestorePlanned {
		if asJSON {
			return printJSON(c.out, job)
		}
		fmt.Fprintf(c.out, "Restoring snapshot %s from %s would put:\n", shortID(job.Snapshot), fromWords(job.From))
		c.printFolders(job)
		return nil
	}
	if !wait {
		if asJSON {
			return printJSON(c.out, job)
		}
		fmt.Fprintf(c.out, "Restore %s started from %s (stop it with: bwf restore --cancel %s):\n", job.ID, fromWords(job.From), job.ID)
		c.printFolders(job)
		return nil
	}
	if !asJSON {
		fmt.Fprintf(c.out, "Restoring from %s:\n", fromWords(job.From))
		c.printFolders(job)
	}
	for job.State == localapi.RestoreRunning {
		if limit.expired() {
			return limit.err("the restore " + job.ID + " to end (it keeps running; see bwf restore status " + job.ID + ", stop it with bwf restore --cancel " + job.ID + ")")
		}
		time.Sleep(pollInterval / 4)
		cx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		job, err = c.api.RestoreStatus(cx, job.ID)
		cancel()
		if err != nil {
			return err
		}
	}
	if asJSON {
		if err := printJSON(c.out, job); err != nil {
			return err
		}
	}
	if job.State == localapi.RestoreFailed {
		return errors.New("the restore failed: " + job.Error)
	}
	if !asJSON {
		fmt.Fprintf(c.out, "Restored %d files (%s) from %s.\n", job.Files, localapi.FormatQuota(uint64(max(job.Bytes, 0))), fromWords(job.From))
		for _, w := range job.Warnings {
			fmt.Fprintf(c.out, "warning: %s\n", w)
		}
	}
	return nil
}

// fromWords is where snapshots or a restore come from, in words: the
// API's "from" is "local" (this server's own copy), "box" (a client's
// server) or a friend's name (contracts §30.2 keeps the values).
func fromWords(from string) string {
	switch from {
	case "local", "":
		return "this server"
	case "box":
		return "the server"
	}
	return from
}

// readWords reads whitespace-separated words from r (the recovery
// sheet). A row number such as "1." or "3:" at the start of a line is
// skipped, so a sheet typed as printed works too.
func readWords(r io.Reader) ([]string, error) {
	var words []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		for _, w := range strings.Fields(sc.Text()) {
			if strings.Trim(w, "0123456789.:)") == "" {
				continue
			}
			words = append(words, w)
		}
	}
	return words, sc.Err()
}

// recoveryImport is `bwf recovery import` (42 words on standard input).
func (c *cli) recoveryImport(cx context.Context, asJSON bool) error {
	words, err := readWords(c.stdin)
	if err != nil {
		return err
	}
	rs, err := c.api.RecoveryImport(cx, words)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, rs)
	}
	fmt.Fprintln(c.out, "The household key was imported; the recovery sheet counts as confirmed.")
	if rs.Notice != "" {
		fmt.Fprintln(c.out, "note: "+rs.Notice)
	}
	fmt.Fprintln(c.out, "Next: bwf recovery remote-sets, then bwf recovery adopt FRIEND SET_ID.")
	return nil
}

// recoveryRemoteSets is `bwf recovery remote-sets`.
func (c *cli) recoveryRemoteSets(cx context.Context, asJSON bool) error {
	rs, err := c.api.RecoveryRemoteSets(cx)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, rs)
	}
	if len(rs.Partners) == 0 {
		fmt.Fprintln(c.out, "No friends.")
		return nil
	}
	for _, p := range rs.Partners {
		fmt.Fprintf(c.out, "%s:\n", p.Partner)
		if p.Error != "" {
			fmt.Fprintf(c.out, "  %s\n", p.Error)
		}
		if len(p.Sets) == 0 && p.Error == "" {
			fmt.Fprintln(c.out, "  no backup sets of this server that it does not know")
			continue
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		for _, s := range p.Sets {
			if s.Error != "" {
				fmt.Fprintf(tw, "  %s\t%s\n", s.ID, s.Error)
				continue
			}
			fmt.Fprintf(tw, "  %s\t%s\tnewest snapshot %s\t%d snapshots\n", s.ID, s.Label, formatTime(s.NewestSnapshotAt), s.Snapshots)
		}
		tw.Flush()
	}
	return nil
}

// recoveryAdopt is `bwf recovery adopt FRIEND SET_ID`.
func (c *cli) recoveryAdopt(cx context.Context, friend, setID string, to []string, asJSON bool) error {
	s, err := c.api.RecoveryAdoptWith(cx, localapi.AdoptRequest{Partner: friend, SetID: setID, Partners: to})
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, s)
	}
	fmt.Fprintf(c.out, "Backup set %q is back (paused). Restore it with: bwf restore %s --from %s --target DIR\n", s.Label, shortRef(s), friend)
	if s.FetchNeeded {
		fmt.Fprintf(c.out, "Bring its copy home before you resume it: bwf set fetch %s --from %s --wait\n", shortRef(s), friend)
	}
	fmt.Fprintf(c.out, "Its sources were taken from the newest snapshot: %s\n", strings.Join(s.Sources, ", "))
	return nil
}

// recoveryPassword is the offline `bwf recovery password SET_ID`: it reads
// the sheet from standard input and prints that set's restic password,
// for restoring with plain restic from a copy of a friend's directory.
// It needs no bwfd.
func (c *cli) recoveryPassword(setID string) error {
	if !household.ValidSetID(setID) {
		return usagef("SET_ID must be the set's 32 hex characters")
	}
	words, err := readWords(c.stdin)
	if err != nil {
		return err
	}
	key, miscopied, err := household.ParseSheet(words)
	if err != nil {
		var se *household.SheetError
		if !errors.As(err, &se) || !se.FinalMismatch || key.IsZero() {
			return err
		}
		fmt.Fprintf(c.errw, "warning: %v. The password below may be wrong; restic will refuse it if so.\n", err)
	}
	if len(miscopied) > 0 {
		fmt.Fprintf(c.errw, "note: the check words at positions %v of your sheet were copied wrong; the key is right.\n", miscopied)
	}
	pw, err := household.SetPassword(key, setID)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.errw, "The restic password of backup set %s (keep it secret; give it to restic on standard input):\n", setID)
	fmt.Fprintln(c.out, pw.Reveal())
	return nil
}

// runLine is one line about a set's backup state.
func runLine(s localapi.Set) string {
	r := s.Run
	var parts []string
	switch r.State {
	case localapi.RunRunning:
		op := r.Operation
		if op == "" {
			op = "backup"
		}
		parts = append(parts, "running ("+op+")")
	default:
		parts = append(parts, r.State)
	}
	if r.LastSuccessAt.IsZero() {
		parts = append(parts, "no successful backup yet")
	} else {
		parts = append(parts, "last success "+formatTime(r.LastSuccessAt))
	}
	parts = append(parts, fmt.Sprintf("%d snapshots", r.Snapshots))
	return strings.Join(parts, ", ")
}

// copyWords is a copy's state at a friend in words; the plain ones
// (idle, copying, waiting, error, unsupported, damaged) stay as they are.
func copyWords(st string) string {
	switch st {
	case localapi.MirrorQuotaFull:
		return "full (does not fit in the space the friend offers)"
	case localapi.MirrorSetLimit:
		return "refused (the friend's server stores no more sets from this one)"
	}
	return st
}

// connWords is a client's connection in words (the API's never_connected).
func connWords(st string) string {
	if st == localapi.DeviceNeverConnected {
		return "never connected"
	}
	return st
}

// mirrorLine is one line about a set's copy on a friend.
func mirrorLine(m localapi.MirrorState) string {
	parts := []string{copyWords(m.State)}
	if !m.LastCompleteAt.IsZero() {
		parts = append(parts, "complete "+formatTime(m.LastCompleteAt))
	}
	if m.FilesBehind > 0 {
		parts = append(parts, fmt.Sprintf("%d files (%s) behind", m.FilesBehind, localapi.FormatQuota(uint64(max(m.BytesBehind, 0)))))
	}
	if m.RemoteDamaged > 0 && m.LastError == "" {
		parts = append(parts, fmt.Sprintf("%d files damaged there", m.RemoteDamaged))
	}
	if m.LastError != "" {
		parts = append(parts, m.LastError)
	}
	return strings.Join(parts, ", ")
}

// printRun prints the run part of `bwf set show`.
func (c *cli) printRun(s localapi.Set) {
	r := s.Run
	fmt.Fprintf(c.out, "  backup             %s\n", r.State)
	if r.Operation != "" {
		fmt.Fprintf(c.out, "  running            %s\n", r.Operation)
	}
	if r.Progress != nil && r.State == localapi.RunRunning {
		fmt.Fprintf(c.out, "  progress           %s\n", localapi.ProgressText(*r.Progress))
	}
	fmt.Fprintf(c.out, "  last run           %s\n", formatTime(r.LastRunAt))
	fmt.Fprintf(c.out, "  last success       %s\n", formatTime(r.LastSuccessAt))
	fmt.Fprintf(c.out, "  next run           %s\n", formatTimeOr(r.NextRunAt, "not planned"))
	fmt.Fprintf(c.out, "  snapshots          %d (%s on disk)\n", r.Snapshots, localapi.FormatQuota(r.SizeBytes))
	if r.LastError != "" {
		fmt.Fprintf(c.out, "  last error         %s\n", r.LastError)
	}
	if !r.LastPruneAt.IsZero() {
		fmt.Fprintf(c.out, "  last retention     %s\n", formatTime(r.LastPruneAt))
	}
	if !r.LastCheckAt.IsZero() || r.CheckError != "" {
		fmt.Fprintf(c.out, "  last clean check   %s\n", formatTime(r.LastCheckAt))
	}
	if !r.LastReadCheckAt.IsZero() || r.ReadCheckError != "" {
		fmt.Fprintf(c.out, "  last read check    %s\n", formatTime(r.LastReadCheckAt))
	}
	// The run's warning, check errors and postponed retention come as
	// Set.Warnings (backup_partial, source_missing, check_failed,
	// retention_postponed).
	for _, w := range s.Warnings {
		if w.Code == localapi.WarnResticUnavailable {
			continue // shown as the last error
		}
		prefix := "warning"
		if w.Code == localapi.WarnMirrorsGrow {
			prefix = "note"
		}
		fmt.Fprintf(c.out, "  %s: %s\n", prefix, w.Message)
	}
}

// printFolders prints where each backed-up folder of a restore goes.
func (c *cli) printFolders(j localapi.RestoreJob) {
	w := 0
	for _, f := range j.Folders {
		w = max(w, len(f.From))
	}
	for _, f := range j.Folders {
		to := f.To
		if to == "" {
			to = "(left out)"
		}
		fmt.Fprintf(c.out, "  %-*s  ->  %s\n", w, f.From, to)
	}
}

// jobPlaces is where a restore job puts its files.
func jobPlaces(j localapi.RestoreJob) string {
	if len(j.Folders) == 0 {
		return j.Target
	}
	s := make([]string, len(j.Folders))
	for i, f := range j.Folders {
		s[i] = f.To
	}
	return strings.Join(s, ", ")
}

// parseDests reads --to FOLDER=DEST flags.
func parseDests(l []string) (map[string]string, error) {
	if len(l) == 0 {
		return nil, nil
	}
	m := map[string]string{}
	for _, v := range l {
		k, d, ok := strings.Cut(v, "=")
		if !ok || k == "" {
			return nil, usagef("--to %s: give FOLDER=DEST (the folder as the snapshot lists it), or FOLDER= to leave it out", v)
		}
		m[k] = d
	}
	return m, nil
}
