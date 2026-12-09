package main

// The lifecycle commands (contracts §22.12): unpair, replace, block and
// unblock, set fetch; and the lifecycle line of a partner.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bwf/bwf/internal/localapi"
)

// askYes asks a yes/no question on stderr and reads the answer.
func (c *cli) askYes(r *bufio.Reader, question string) bool {
	fmt.Fprintf(c.errw, "%s [y/N] ", question)
	line, _ := r.ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

// lifecycleLine is a partner's lifecycle state in one line ("" when
// active and nothing is going on).
func lifecycleLine(p localapi.Partner) string {
	var parts []string
	if u := p.Unpair; u != nil {
		who := "you"
		if u.By != "me" {
			who = p.Name
		}
		l := fmt.Sprintf("ended by %s on %s", who, formatTime(u.At))
		if u.Reason == "replaced" {
			l = fmt.Sprintf("%s replaced this server on %s", p.Name, formatTime(u.At))
		}
		switch {
		case u.TheirDataDeleted:
			l += fmt.Sprintf("; %s's data here deleted", p.Name)
		case u.TheirDataDeleteAt != nil:
			l += fmt.Sprintf("; %s's data here deleted on %s", p.Name, formatTime(*u.TheirDataDeleteAt))
		case u.TheirDataFrozen != "":
			l += fmt.Sprintf("; %s's data here kept while frozen", p.Name)
		default:
			l += fmt.Sprintf("; %s's data here kept until you delete it", p.Name)
		}
		switch {
		case u.MyDataDeleted:
			l += "; your data there is gone"
		case u.MyDataDeleteAt != nil:
			l += fmt.Sprintf("; your data there kept until %s", formatTime(*u.MyDataDeleteAt))
		}
		parts = append(parts, l)
	}
	if r := p.Replace; r != nil {
		switch {
		case r.Candidate != nil:
			parts = append(parts, fmt.Sprintf("replacement waiting for your confirmation (bwf replace %s --confirm)", p.Name))
		case r.InviteID != "":
			parts = append(parts, "replace invite pending")
		case r.WaitingConfirmation:
			parts = append(parts, fmt.Sprintf("waiting for %s to confirm the replacement", p.Name))
		}
	}
	if !p.BlockedAt.IsZero() {
		parts = append(parts, "blocked since "+formatTime(p.BlockedAt))
	}
	return strings.Join(parts, "; ")
}

// ---- unpair

// unpair is "bwf unpair FRIEND [--undo|--delete-now|--forget] [--yes]".
// --delete-now on an active pairing ends it and deletes at once
// (contracts §23.2.4); it always needs the friend's typed name.
func (c *cli) unpair(g globals, args []string) error {
	fs := c.newFlagSet("unpair", &g)
	undo := fs.Bool("undo", false, "resume a pairing you ended")
	deleteNow := fs.Bool("delete-now", false, "delete the friend's data on this server now (an active pairing ends first)")
	overrideFreeze := fs.Bool("override-freeze", false, "with --delete-now: delete although the data is frozen")
	var confirmName *string
	fs.Func("confirm-name", "with --delete-now: the friend's name, instead of typing it", func(v string) error { confirmName = &v; return nil })
	forget := fs.Bool("forget", false, "remove an ended pairing after its data was deleted")
	yes := fs.Bool("yes", false, "do not ask")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf unpair FRIEND [--undo|--delete-now [--override-freeze] [--confirm-name NAME]|--forget] [--yes] [--json]")
	}
	n := 0
	for _, b := range []bool{*undo, *deleteNow, *forget} {
		if b {
			n++
		}
	}
	if n > 1 {
		return usagef("give one of --undo, --delete-now and --forget")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	ref := pos[0]
	p, err := c.api.Partner(cx, ref)
	if err != nil {
		return err
	}
	in := bufio.NewReader(c.stdin)
	var out localapi.Partner
	switch {
	case *undo:
		if out, err = c.api.UndoUnpair(cx, p.ID); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, out)
		}
		fmt.Fprintf(c.out, "Asked %s's server to resume the pairing; bwf tells you when it answers (bwf friend %s).\n", p.Name, p.Name)
		return nil
	case *forget:
		if pendingRemoval(p) && !*yes {
			fmt.Fprintf(c.errw, "%s has not been told yet that you removed their data; after this, bwf stops trying.\n", p.Name)
			if !c.askYes(in, fmt.Sprintf("Remove the pairing with %s anyway?", p.Name)) {
				return errors.New("not removed")
			}
		}
		if err := c.api.Forget(cx, p.ID); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The pairing with %s is removed.\n", p.Name)
		return nil
	case *deleteNow:
		if p.Hold.Here.Frozen() && !*overrideFreeze {
			return needOverride(p, "bwf unpair "+p.Name+" --delete-now")
		}
		var sets []localapi.Set
		if p.Unpair == nil {
			list, err := c.api.Sets(cx)
			if err != nil {
				return err
			}
			sets = list.Sets
		}
		if p.Unpair == nil {
			fmt.Fprintf(c.errw, "Ending the pairing with %s and deleting %s's data on this server:\n", p.Name, p.Name)
		}
		for _, l := range areaWarnings(p, sets) {
			fmt.Fprintln(c.errw, l)
		}
		if err := burstNeedsPrompt(p, confirmName, "bwf unpair "+p.Name+" --delete-now"); err != nil {
			return err
		}
		if err := c.confirmName(in, p, confirmName); err != nil {
			return err
		}
		req := localapi.DeleteNowRequest{Through: &p.Hold.AsOf, OverrideFreeze: *overrideFreeze, ConfirmBurst: p.Hold.BurstHere}
		res, err := c.api.DeleteNow(cx, p.ID, req)
		if err != nil {
			return err
		}
		if res.Partner.ID == "" { // 204: a pairing that never connected is removed at once
			fmt.Fprintf(c.out, "The pairing with %s never connected and stored nothing; it is removed.\n", p.Name)
			return nil
		}
		if *asJSON {
			return printJSON(c.out, res)
		}
		fmt.Fprintf(c.out, "Deleted %s of %s's data on this server; %s's server is being told. Remove the pairing with: bwf unpair %s --forget\n",
			localapi.FormatQuota(uint64(res.DeletedBytes)), p.Name, p.Name, p.Name)
		return nil
	}
	// The unpair itself: say what happens, then ask.
	if !*yes {
		fmt.Fprintf(c.errw, "Ending the pairing with %s:\n", p.Name)
		fmt.Fprintf(c.errw, "  - your backup sets stop copying to %s's server; sets left without a friend are named in bwf status;\n", p.Name)
		fmt.Fprintf(c.errw, "  - %s's data on this server becomes read-only and is kept for the grace period (or longer, by the delete hold);\n", p.Name)
		fmt.Fprintf(c.errw, "  - your data on %s's server is kept as %s's server decides; restore what you need in time;\n", p.Name, p.Name)
		fmt.Fprintf(c.errw, "  - you can undo it until the data is deleted: bwf unpair %s --undo\n", p.Name)
		if !c.askYes(in, fmt.Sprintf("End the pairing with %s?", p.Name)) {
			return errors.New("not unpaired")
		}
	}
	out, err = c.api.Unpair(cx, p.ID)
	if err != nil {
		return err
	}
	if out.ID == "" { // 204: a pairing that never connected is removed at once
		fmt.Fprintf(c.out, "The pairing with %s never connected; it is removed.\n", p.Name)
		return nil
	}
	if *asJSON {
		return printJSON(c.out, out)
	}
	fmt.Fprintf(c.out, "The pairing with %s has ended.\n", p.Name)
	if l := lifecycleLine(out); l != "" {
		fmt.Fprintln(c.out, "  "+l)
	}
	for _, w := range out.Warnings {
		fmt.Fprintln(c.out, "  "+w.Message)
	}
	return nil
}

// ---- replace

// replace is "bwf replace FRIEND [--without-proof|--confirm|--decline|--cancel]".
func (c *cli) replace(g globals, args []string) error {
	fs := c.newFlagSet("replace", &g)
	withoutProof := fs.Bool("without-proof", false, "the friend's old server registered no recovery identity: go without the sheet check")
	confirmIt := fs.Bool("confirm", false, "confirm the waiting replacement (asks for the six words)")
	decline := fs.Bool("decline", false, "decline the waiting replacement")
	cancelIt := fs.Bool("cancel", false, "cancel the pending replace invite")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf replace FRIEND [--without-proof|--confirm|--decline|--cancel] [--json]")
	}
	n := 0
	for _, b := range []bool{*withoutProof, *confirmIt, *decline, *cancelIt} {
		if b {
			n++
		}
	}
	if n > 1 {
		return usagef("give one of --without-proof, --confirm, --decline and --cancel")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	p, err := c.api.Partner(cx, pos[0])
	if err != nil {
		return err
	}
	switch {
	case *confirmIt:
		if p.Replace == nil || p.Replace.Candidate == nil {
			return fmt.Errorf("no replacement is waiting for %s", p.Name)
		}
		cand := p.Replace.Candidate
		proof := "proof checked: it holds " + p.Name + "'s recovery sheet"
		if cand.Proof != "verified" {
			proof = "NOT checked: " + p.Name + "'s old server registered no recovery identity"
		}
		fmt.Fprintf(c.errw, "The new server for %s:\n  name      %s\n  software  %s\n  key       %s\n  %s\n\n",
			p.Name, cand.DisplayName, cand.Software, cand.PublicKey, proof)
		fmt.Fprintf(c.errw, "The six words:  %s\n\n", cand.VerificationPhrase)
		if !c.askYes(bufio.NewReader(c.stdin), fmt.Sprintf("Did %s read you these six words, and do they match?", p.Name)) {
			return errors.New("not confirmed; decline it with: bwf replace " + p.Name + " --decline")
		}
		out, err := c.api.ConfirmReplace(cx, p.ID, localapi.ReplaceConfirmRequest{PublicKey: cand.PublicKey, WordsMatch: true})
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, out)
		}
		fmt.Fprintf(c.out, "%s's server is replaced by %q. The old server can no longer connect.\n", p.Name, cand.DisplayName)
		return nil
	case *decline:
		out, err := c.api.DeclineReplace(cx, p.ID)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, out)
		}
		fmt.Fprintln(c.out, "Declined.")
		return nil
	case *cancelIt:
		if p.Replace == nil || p.Replace.InviteID == "" {
			return fmt.Errorf("no replace invite is pending for %s", p.Name)
		}
		if err := c.api.CancelInvite(cx, p.Replace.InviteID); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "The replace invite is cancelled.")
		return nil
	}
	inv, err := c.api.Replace(cx, p.ID, localapi.ReplaceRequest{WithoutProof: *withoutProof})
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, inv)
	}
	fmt.Fprintf(c.out, "Replace invite for %s's new server (valid until %s):\n\n%s\n\n", p.Name, formatTime(inv.ExpiresAt), inv.Invite)
	fmt.Fprintf(c.out, "Send it to %s privately. On the new server, %s imports the recovery sheet (bwf recovery import), then runs:\n"+
		"  bwf accept INVITE --quota SIZE\nThen confirm here with: bwf replace %s --confirm\n", p.Name, p.Name, p.Name)
	return nil
}

// ---- block

// block is "bwf block|unblock FRIEND [--yes]".
func (c *cli) block(g globals, args []string, on bool) error {
	name := "block"
	if !on {
		name = "unblock"
	}
	fs := c.newFlagSet(name, &g)
	yes := fs.Bool("yes", false, "do not ask")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf %s FRIEND [--json]", name)
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	p, err := c.api.Partner(cx, pos[0])
	if err != nil {
		return err
	}
	var out localapi.Partner
	if on {
		if !*yes && !c.askYes(bufio.NewReader(c.stdin), fmt.Sprintf("Block %s's server? It can no longer connect; its data here is kept.", p.Name)) {
			return errors.New("not blocked")
		}
		out, err = c.api.Block(cx, p.ID)
	} else {
		out, err = c.api.Unblock(cx, p.ID)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, out)
	}
	if on {
		fmt.Fprintf(c.out, "%s's server is blocked. Replace it (bwf replace %s), or unblock it (bwf unblock %s).\n", p.Name, p.Name, p.Name)
	} else {
		fmt.Fprintf(c.out, "%s's server is unblocked.\n", p.Name)
	}
	return nil
}

// ---- set fetch

// setFetch is "bwf set fetch SET --from FRIEND [--wait]".
func (c *cli) setFetch(g globals, args []string) error {
	fs := c.newFlagSet("set fetch", &g)
	from := fs.String("from", "", "the friend whose copy is brought home")
	wait := fs.Bool("wait", false, "wait for the job and print its progress")
	tmo := timeoutFlag(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *from == "" {
		return usagef("usage: bwf set fetch SET --from FRIEND [--wait [--timeout DURATION]] [--json]")
	}
	limit, err := parseTimeout(*tmo, *wait)
	if err != nil {
		return err
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	job, err := c.api.FetchSet(cx, pos[0], *from)
	cancel()
	if err != nil {
		return err
	}
	if !*wait {
		if *asJSON {
			return printJSON(c.out, job)
		}
		fmt.Fprintf(c.out, "Started %s job %s. Follow it with: bwf set fetch %s --from %s --wait (or bwf set show %s)\n", job.Kind, job.ID, pos[0], *from, pos[0])
		return nil
	}
	for job.State == localapi.FetchRunning {
		if limit.expired() {
			return limit.err("the " + job.Kind + " to end (it keeps running; see bwf set show " + pos[0] + ")")
		}
		time.Sleep(pollInterval)
		cx, cancel := ctx()
		job, err = c.api.FetchJob(cx, job.ID)
		cancel()
		if err != nil {
			return err
		}
		if !*asJSON && job.State == localapi.FetchRunning {
			fmt.Fprintf(c.errw, "%d objects, %s so far...\n", job.Files, localapi.FormatQuota(uint64(job.Bytes)))
		}
	}
	if *asJSON {
		return printJSON(c.out, job)
	}
	if job.State != localapi.FetchDone {
		return fmt.Errorf("the %s failed: %s", job.Kind, job.Error)
	}
	fmt.Fprintf(c.out, "Done: %d objects (%s). Resume the set with: bwf set edit %s --resume\n", job.Files, localapi.FormatQuota(uint64(job.Bytes)), pos[0])
	return nil
}

// bestHolder returns the friend whose copy of set id has the newest
// snapshot, from the remote-sets listing ("" if none).
func (c *cli) bestHolder(cx context.Context, id string) (string, error) {
	rs, err := c.api.RecoveryRemoteSets(cx)
	if err != nil {
		return "", err
	}
	best, at := "", time.Time{}
	for _, p := range rs.Partners {
		for _, s := range p.Sets {
			if s.ID == id && s.Error == "" && (best == "" || s.NewestSnapshotAt.After(at)) {
				best, at = p.Partner, s.NewestSnapshotAt
			}
		}
	}
	return best, nil
}
