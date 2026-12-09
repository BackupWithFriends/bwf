package main

// Devices (contracts §24.12): the box's `bwf client ...` and the device's
// `bwf connect`, `bwf backup`, `bwf ls`, and `bwf snapshots` / `bwf restore`
// without a set. The CLI decides nothing by role: the daemon answers
// wrong_role for the other role's routes.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// enrolPoll is how often device add and enrol poll the daemon.
var enrolPoll = 2 * time.Second

// stdinIsTerminal reports whether r is a terminal (a person can answer a
// question); a test replaces it.
var stdinIsTerminal = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// stdoutIsTerminal reports whether w is a terminal (progress lines are
// for a person watching); a test replaces it.
var stdoutIsTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// progressPrintEvery is the least time between two progress lines of
// bwf backup now --wait (contracts §28.5.5).
var progressPrintEvery = 10 * time.Second

// ---- Box role

func (c *cli) device(g globals, args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "add":
		return c.deviceAdd(g, args)
	case "confirm":
		return c.deviceConfirm(g, args)
	case "cancel":
		return c.deviceCancel(g, args)
	case "list", "ls":
		return c.deviceList(g, args)
	case "show":
		return c.deviceShow(g, args)
	case "rename":
		return c.deviceRename(g, args)
	case "edit":
		return c.deviceEdit(g, args)
	case "revoke":
		return c.deviceRevoke(g, args)
	case "dismiss":
		return c.deviceDismiss(g, args)
	default:
		return usagef("unknown client command %q (add, cancel, dismiss, list, show, rename, edit, revoke)", sub)
	}
}

func (c *cli) deviceAdd(g globals, args []string) error {
	fs := c.newFlagSet("client add", &g)
	var to listFlag
	fs.Var(&to, "to", "a friend the client's backups are copied to (repeatable)")
	all := fs.Bool("all-friends", false, "copy to every friend, present and future")
	home := fs.Bool("home-only", false, "keep the client's backups on this server only (without --to and --all-friends: asked, or home only)")
	set := fs.String("set", "", "reattach: the client set (of a removed client) to continue; it keeps its friends")
	quota := fs.String("quota", "", "the most the client's set may hold here: SIZE or none (default: the server's setting for new clients)")
	expires := fs.String("expires", "", "how long the code lasts, from 10m to 24h (default 24h)")
	wait := fs.Bool("wait", false, "wait here for the client's answer and ask for the six words")
	noWait := fs.Bool("no-wait", false, "print the code and return (the default)")
	tmo := timeoutFlag(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf client add NAME [--to FRIEND]... [--all-friends] [--home-only] [--set REF] [--quota SIZE|none] [--expires DURATION] [--wait [--timeout DURATION]] [--json]")
	}
	if *wait && *noWait {
		return usagef("give --wait or --no-wait, not both")
	}
	wl, err := parseTimeout(*tmo, *wait)
	if err != nil {
		return err
	}
	req := localapi.DeviceAddRequest{Name: pos[0], Set: *set, HomeOnly: *home}
	if v := strings.TrimSpace(*expires); v != "" {
		life, err := time.ParseDuration(v)
		if err == nil {
			err = localapi.CheckCodeLife(life)
		}
		if err != nil {
			return usagef("--expires: give a time from 10m to 24h, like 30m, 1h or 24h")
		}
		req.ExpiresSeconds = int64(life / time.Second)
	}
	switch v := strings.TrimSpace(*quota); v {
	case "":
	case "none", "0":
		req.QuotaBytes = ptrTo(uint64(0))
	default:
		n, err := localapi.ParseQuota(v)
		if err != nil {
			return usagef("--quota: %v", err)
		}
		req.QuotaBytes = &n
	}
	if len(to) > 0 {
		if *all || *home {
			return usagef("give --to, --all-friends or --home-only, not several")
		}
		// Only the list: the box takes exactly one of destinations,
		// all_friends and home_only.
		d := slices.Clone([]string(to))
		req.Destinations = &d
	} else if *all {
		if *home {
			return usagef("give --all-friends or --home-only, not both")
		}
		req.AllFriends = ptrTo(true)
	}
	if err := c.connect(g); err != nil {
		return err
	}
	in := bufio.NewReader(c.stdin)
	// Where a new set goes (contracts §25.3): asked when nothing says and
	// a person can answer; else home only.
	if *set == "" && len(to) == 0 && !*all && !*home {
		if err := c.askDestinations(in, &req, *asJSON); err != nil {
			return err
		}
		c.homeOnlyNote(req.HomeOnly, *asJSON, "client's backups", "bwf set edit "+strconv.Quote(req.Name)+" --to FRIEND")
	}
	cx, cancel := ctx()
	en, err := c.api.AddDevice(cx, req)
	cancel()
	if err != nil {
		return err
	}
	if *asJSON && !*wait {
		return printJSON(c.out, en)
	}
	fmt.Fprintf(c.out, "Connection code for %s: %s\n", en.Name, en.Code)
	fmt.Fprintf(c.out, "It expires at %s (in %s).\n", formatTime(en.ExpiresAt), lifeText(en.ExpiresAt.Sub(en.CreatedAt)))
	if en.SetID == "" {
		fmt.Fprintf(c.out, "Copies: %s.\n", localapi.Copies(en.AllFriends, en.HomeOnly, en.Destinations))
		if en.HomeOnly {
			fmt.Fprintf(c.out, "Its backups stay on this server only. To copy them to friends: bwf set edit %q --to FRIEND\n", en.Name)
		}
	}
	limit := "none"
	if en.QuotaBytes > 0 {
		limit = localapi.FormatQuota(en.QuotaBytes)
	}
	fmt.Fprintf(c.out, "Storage limit: %s.\n", limit)
	if *set != "" {
		// A reattached set's backups count against the limit at once.
		cx, cancel := ctx()
		if b, err := c.api.Set(cx, *set); err == nil {
			fmt.Fprintf(c.out, "The set %s already takes %s here.\n", b.Label, localapi.FormatQuota(b.Run.SizeBytes))
		}
		cancel()
	}
	// The next steps (contracts §29): the command with the code itself is
	// ready to copy.
	fmt.Fprintf(c.out, "On the client, choose \"Connect to a server…\" in the bwf tray menu and paste the code, or run: bwf connect %s\n", en.Code)
	fmt.Fprintf(c.out, "The client joins as soon as it uses the code; bwf status then shows it here. Until then anyone with the code can use it: keep it private, or cancel it with: bwf client cancel %q\n", en.Name)
	if en.SetID != "" {
		fmt.Fprintf(c.out, "Because it continues an earlier set, the client gets nothing from that set until you confirm it here: bwf client confirm %q\n", en.Name)
	}
	if !*wait {
		return nil
	}
	flushOut(c.out)
	return c.waitJoined(en, *asJSON, wl)
}

// homeOnlyNote is the one line on standard error when nothing chose the
// friends and nobody could be asked (no terminal, or --json): the backups
// stay on this server only. The behaviour is unchanged; the line is there
// so that a script's log says it.
func (c *cli) homeOnlyNote(homeOnly, asJSON bool, what, how string) {
	if !homeOnly || (!asJSON && stdinIsTerminal(c.stdin)) {
		return
	}
	fmt.Fprintf(c.errw, "note: no friend was chosen, so this %s stay on this server only. To copy them to friends later: %s; or give --to FRIEND or --all-friends next time.\n", what, how)
}

// joinWait is how long bwf device add --wait waits for a device that
// joined to connect.
var joinWait = 10 * time.Minute

// waitJoined is bwf device add --wait (contracts §29): it waits until the
// laptop uses the code, prints the six words, then waits until it
// connects. It ends with an error when the code expires or the enrolment
// fails.
func (c *cli) waitJoined(en localapi.Enrolment, asJSON bool, limit waitLimit) error {
	fmt.Fprintln(c.out, "Waiting for the client to use the code... (Ctrl-C stops waiting; the code stays valid)")
	devID := ""
	for devID == "" {
		if limit.expired() {
			return limit.err("the client to use the connection code for " + en.Name + " (the code stays valid; cancel it with: bwf client cancel " + strconv.Quote(en.Name) + ")")
		}
		time.Sleep(enrolPoll)
		cx, cancel := ctx()
		cur, err := c.api.Enrolment(cx, en.ID)
		if ae := (*localapi.APIError)(nil); errors.As(err, &ae) && ae.Status == 404 {
			// bwfd restarted and forgot the outcome: look for the device.
			if l, lerr := c.api.Devices(cx); lerr == nil {
				for _, dv := range l.Devices {
					if strings.EqualFold(dv.Name, en.Name) {
						devID = dv.ID
					}
				}
			}
			cancel()
			if devID == "" {
				return fmt.Errorf("the connection code for %s is no longer waiting; see bwf client list", en.Name)
			}
			break
		}
		cancel()
		if err != nil {
			return err
		}
		switch cur.State {
		case localapi.EnrolWaiting:
		case localapi.EnrolDone:
			devID = cur.DeviceID
			if !asJSON {
				fmt.Fprintf(c.out, "%s joined: %s/%s, %s.\n", en.Name, cur.OS, cur.Arch, cur.Software)
				if cur.Words != "" {
					fmt.Fprintf(c.out, "Its words: %s (the client shows the same).\n", cur.Words)
				}
			}
		case localapi.EnrolExpired:
			return fmt.Errorf("the connection code for %s expired before a client used it; make a new one", en.Name)
		default:
			msg := "the connection of " + en.Name + " ended: " + enrolWords(cur.State)
			if cur.Error != "" {
				msg += ": " + cur.Error
			}
			return errors.New(msg)
		}
	}
	deadline := time.Now().Add(joinWait)
	for {
		cx, cancel := ctx()
		dv, err := c.api.Device(cx, devID)
		cancel()
		if err != nil {
			return err
		}
		if dv.Connection == localapi.DeviceConnected {
			if asJSON {
				return printJSON(c.out, dv)
			}
			if dv.ConfirmNeeded {
				fmt.Fprintf(c.out, "%s is connected. It continues the set %s once you confirm it: bwf client confirm %q\n", dv.Name, dv.ContinuesSet, dv.Name)
				return nil
			}
			fmt.Fprintf(c.out, "%s is connected. Its backups go to the set %s.\n", dv.Name, dv.Name)
			return nil
		}
		if limit.expired() {
			return limit.err(en.Name + " to connect (it joined; see bwf client show " + strconv.Quote(en.Name) + ")")
		}
		if time.Now().After(deadline) {
			if asJSON {
				return printJSON(c.out, dv)
			}
			fmt.Fprintf(c.out, "%s joined but has not connected yet. See it with: bwf client show %q\n", dv.Name, dv.Name)
			return nil
		}
		time.Sleep(enrolPoll)
	}
}

// lifeText is a code's life in words: "24 hours", "1 hour", "1 hour 30
// minutes", "10 minutes".
func lifeText(d time.Duration) string {
	d = d.Round(time.Minute)
	unit := func(n int, w string) string {
		if n == 1 {
			return "1 " + w
		}
		return strconv.Itoa(n) + " " + w + "s"
	}
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h == 0:
		return unit(m, "minute")
	case m == 0:
		return unit(h, "hour")
	}
	return unit(h, "hour") + " " + unit(m, "minute")
}

// askDestinations asks which friends a new device's set is copied to
// (contracts §25.3), when stdin is a terminal and the box has friends.
// Enter keeps it home only, "all" is every friend; an unknown name asks
// again. Otherwise the request stays home only.
func (c *cli) askDestinations(in *bufio.Reader, req *localapi.DeviceAddRequest, asJSON bool) error {
	req.HomeOnly = true
	all, ids := c.askFriends(in, "this client's backups", asJSON, false)
	switch {
	case all:
		req.HomeOnly, req.AllFriends = false, ptrTo(true)
	case len(ids) > 0:
		req.HomeOnly, req.Destinations = false, &ids
	}
	return nil
}

// askFriends is the destination question of bwf device add and bwf set
// create (contracts §25.3, §26.2.4): when stdin is a terminal, --json is
// not given and the box has friends (only active ones with activeOnly),
// it lists them and asks where noun ("this set's backups") is copied.
// "all" is every friend, names separated by commas are those friends,
// Enter or the end of input is none (home only); an unknown name asks
// again.
func (c *cli) askFriends(in *bufio.Reader, noun string, asJSON, activeOnly bool) (all bool, ids []string) {
	if asJSON || !stdinIsTerminal(c.stdin) {
		return false, nil
	}
	cx, cancel := ctx()
	st, err := c.api.Status(cx)
	cancel()
	if err != nil {
		return false, nil
	}
	var partners []localapi.Partner
	for _, p := range st.Partners {
		if !activeOnly || p.Status == localapi.StatusActive {
			partners = append(partners, p)
		}
	}
	if len(partners) == 0 {
		return false, nil
	}
	names := make([]string, len(partners))
	for i, p := range partners {
		names[i] = p.Name
	}
	fmt.Fprintf(c.out, "Your friends: %s.\n", strings.Join(names, ", "))
	// With exactly one friend that friend is the default answer: Enter
	// accepts it, "none" keeps the backups on this server only (owner
	// decision of 2026-12-09). Nothing is chosen without a person: the end
	// of input is still none.
	sole, hasSole := localapi.SoleFriend(partners)
	for {
		if hasSole {
			fmt.Fprintf(c.out, "Copy %s to which friends? Enter for %s, \"none\" for this server only, \"all\" for every friend, or names separated by commas [%s]: ", noun, sole.Name, sole.Name)
		} else {
			fmt.Fprintf(c.out, "Copy %s to which friends? Names separated by commas, \"all\" for every friend, or Enter for this server only: ", noun)
		}
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return false, nil // end of input: home only
		}
		line = strings.TrimSpace(line)
		if hasSole {
			if line == "" {
				return false, []string{sole.ID}
			}
			if strings.EqualFold(line, "none") {
				return false, nil
			}
		}
		if strings.EqualFold(line, "all") {
			return true, nil
		}
		picked, unknown := pickFriends(line, partners)
		if unknown != "" {
			fmt.Fprintf(c.out, "No friend is called %q.\n", unknown)
			continue
		}
		return false, picked
	}
}

// pickFriends resolves an answer of askDestinations, friends' names
// separated by commas (any case), to their ids, in order and without
// repeats; unknown is the first name that is no friend's. An empty
// answer picks none.
func pickFriends(line string, partners []localapi.Partner) (ids []string, unknown string) {
	for _, n := range strings.Split(line, ",") {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		i := slices.IndexFunc(partners, func(p localapi.Partner) bool { return strings.EqualFold(p.Name, n) })
		if i < 0 {
			return nil, n
		}
		if id := partners[i].ID; !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, ""
}

// findEnrolment resolves a pending enrolment by id or name.
func (c *cli) findEnrolment(cx context.Context, ref string) (localapi.Enrolment, error) {
	l, err := c.api.Devices(cx)
	if err != nil {
		return localapi.Enrolment{}, err
	}
	for _, e := range l.PendingEnrolments {
		if e.ID == ref || strings.EqualFold(e.Name, ref) {
			return e, nil
		}
	}
	return localapi.Enrolment{}, fmt.Errorf("no pending connection %q (bwf client list)", ref)
}

// deviceConfirm is a command of earlier builds (contracts §29): a device
// now joins when it uses its code.
// deviceConfirm confirms a device that continues an earlier set
// (contracts §29.12). Any other device needs no confirmation.
func (c *cli) deviceConfirm(g globals, args []string) error {
	fs := c.newFlagSet("client confirm", &g)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		fmt.Fprintln(c.out, "Confirmation is no longer needed: a client joins this server as soon as it uses its code. See it with: bwf client list")
		return nil
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.Device(cx, pos[0])
	if err != nil {
		return err
	}
	if !d.ConfirmNeeded {
		fmt.Fprintf(c.out, "%s needs no confirmation: a client joins this server as soon as it uses its code.\n", d.Name)
		return nil
	}
	fmt.Fprintf(c.out, "%s (%s/%s, %s) joined on %s to continue the set %s.\n", d.Name, d.OS, d.Arch, d.Software, formatTime(d.EnrolledAt), d.ContinuesSet)
	fmt.Fprintf(c.out, "Its words: %s\n", d.Words)
	fmt.Fprintf(c.out, "Once confirmed it can read every backup in that set. Unconfirmed, it is removed on %s.\n", formatTime(d.ConfirmBy))
	if !c.askYes(bufio.NewReader(c.stdin), "Is this your client, and does it show exactly these six words?") {
		fmt.Fprintf(c.out, "Not confirmed. If it is not yours, remove it: bwf client revoke %q\n", d.Name)
		return errNotConfirmed
	}
	cx2, cancel2 := ctx()
	defer cancel2()
	if _, err := c.api.ConfirmDevice(cx2, d.ID); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%s is confirmed. It continues the set %s.\n", d.Name, d.ContinuesSet)
	return nil
}

func (c *cli) deviceCancel(g globals, args []string) error {
	fs := c.newFlagSet("client cancel", &g)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf client cancel REF")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	e, err := c.findEnrolment(cx, pos[0])
	if err != nil {
		return err
	}
	if _, err := c.api.CancelEnrolment(cx, e.ID); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "The connection of %s was cancelled.\n", e.Name)
	return nil
}

// deviceDismiss hides a device's join notice (contracts §29).
func (c *cli) deviceDismiss(g globals, args []string) error {
	fs := c.newFlagSet("client dismiss", &g)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf client dismiss REF")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.UpdateDevice(cx, pos[0], localapi.DeviceUpdate{DismissJoinNotice: true})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "The notice that %s joined is hidden. bwf client list still shows it.\n", d.Name)
	return nil
}

func (c *cli) deviceList(g globals, args []string) error {
	fs := c.newFlagSet("client list", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("usage: bwf client list [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	l, err := c.api.Devices(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, l)
	}
	if len(l.Devices) == 0 && len(l.PendingEnrolments) == 0 {
		fmt.Fprintln(c.out, "No clients. Add a client with: bwf client add NAME")
		return nil
	}
	if len(l.Devices) > 0 {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tCONNECTION\tLAST BACKUP\tLAST SEEN\tSIZE\tLIMIT\tCOPIES\tSET")
		for _, d := range l.Devices {
			limit := "none"
			if d.QuotaBytes > 0 {
				limit = localapi.FormatQuota(d.QuotaBytes)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.Name, connWords(d.Connection), formatTime(d.LastBackupAt),
				formatTime(d.LastSeenAt), localapi.FormatQuota(d.SizeBytes), limit,
				localapi.Copies(d.AllFriends, d.HomeOnly, d.Destinations), shortID(d.SetID))
		}
		tw.Flush()
	}
	if len(l.PendingEnrolments) > 0 {
		fmt.Fprintln(c.out, "Pending connections:")
		for _, e := range l.PendingEnrolments {
			line := fmt.Sprintf("  %s  %s  expires %s", e.Name, enrolWords(e.State), formatTime(e.ExpiresAt))
			if e.SetID == "" {
				line += "  copies: " + localapi.Copies(e.AllFriends, e.HomeOnly, e.Destinations)
			}
			if e.QuotaBytes > 0 {
				line += "  limit: " + localapi.FormatQuota(e.QuotaBytes)
			}
			fmt.Fprintln(c.out, line)
		}
	}
	return nil
}

func (c *cli) deviceShow(g globals, args []string) error {
	fs := c.newFlagSet("client show", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf client show REF [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.Device(cx, pos[0])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, d)
	}
	w := func(k, f string, a ...any) { fmt.Fprintf(c.out, "  %-18s %s\n", k, fmt.Sprintf(f, a...)) }
	fmt.Fprintf(c.out, "%s\n", d.Name)
	w("connection", "%s %s", connWords(d.Connection), d.Endpoint)
	w("system", "%s/%s, %s", d.OS, d.Arch, d.Software)
	w("public key", "%s", d.PublicKey)
	if d.Words != "" {
		w("words", "%s (the client shows the same)", d.Words)
	}
	if d.JoinNotice != "" {
		w("notice", "%s", d.JoinNotice)
	}
	if d.ConfirmNeeded {
		w("waiting", "for your confirmation to continue the set %s, until %s: bwf client confirm %q", d.ContinuesSet, formatTime(d.ConfirmBy), d.Name)
	}
	w("tunnel address", "%s", d.TunnelAddress)
	w("connected", "%s", formatTime(d.EnrolledAt))
	w("last seen", "%s", formatTime(d.LastSeenAt))
	w("last backup", "%s", formatTime(d.LastBackupAt))
	w("set", "%s (%s)", d.SetID, localapi.FormatQuota(d.SizeBytes))
	w("copies", "%s", localapi.Copies(d.AllFriends, d.HomeOnly, d.Destinations))
	if d.QuotaBytes > 0 {
		w("storage limit", "%s (%s used)", localapi.FormatQuota(d.QuotaBytes), localapi.FormatQuota(d.SizeBytes))
	} else {
		w("storage limit", "no limit (%s used)", localapi.FormatQuota(d.SizeBytes))
	}
	w("backup-old alert", "%s", daysText(d.BackupOldDaysInForce))
	if d.LastError != "" {
		w("last error", "%s", d.LastError)
	}
	if len(d.Runs) > 0 {
		fmt.Fprintln(c.out, "  runs:")
		for _, r := range d.Runs {
			line := fmt.Sprintf("    %s  %-6s %-9s", formatTime(r.StartedAt), r.Kind, r.Result)
			if r.Snapshot != "" {
				line += " " + shortID(r.Snapshot)
			}
			if r.Error != "" {
				line += " " + r.Error
			}
			fmt.Fprintln(c.out, line)
		}
	}
	for _, x := range d.Warnings {
		fmt.Fprintf(c.out, "warning: %s\n", x.Message)
	}
	return nil
}

func (c *cli) deviceRename(g globals, args []string) error {
	fs := c.newFlagSet("client rename", &g)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("usage: bwf client rename REF NEW_NAME")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.UpdateDevice(cx, pos[0], localapi.DeviceUpdate{Name: &pos[1]})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Renamed to %s (its backup set too).\n", d.Name)
	return nil
}

func (c *cli) deviceEdit(g globals, args []string) error {
	fs := c.newFlagSet("client edit", &g)
	days := fs.String("backup-old-days", "", "alert when this client has not backed up for N days (1 to 365), off, or default (the server setting)")
	quota := fs.String("quota", "", "the most this client's set may hold here: SIZE or none")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*days == "" && *quota == "") {
		return usagef("usage: bwf client edit REF [--backup-old-days N|off|default] [--quota SIZE|none] [--json]")
	}
	var req localapi.DeviceUpdate
	switch v := strings.TrimSpace(*days); v {
	case "":
	case "off":
		req.BackupOldDays = ptrTo(-1)
	case "default":
		req.BackupOldDays = ptrTo(0)
	default:
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			return usagef("--backup-old-days: 1 to 365, off or default")
		}
		req.BackupOldDays = &n
	}
	switch v := strings.TrimSpace(*quota); v {
	case "":
	case "none", "0":
		req.QuotaBytes = ptrTo(uint64(0))
	default:
		n, err := localapi.ParseQuota(v)
		if err != nil {
			return usagef("--quota: %v", err)
		}
		req.QuotaBytes = &n
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.UpdateDevice(cx, pos[0], req)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, d)
	}
	fmt.Fprintf(c.out, "%s changed.\n", d.Name)
	return nil
}

func (c *cli) deviceRevoke(g globals, args []string) error {
	fs := c.newFlagSet("client revoke", &g)
	confirm := fs.String("confirm-name", "", "the client's name, for scripts")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: bwf client revoke REF [--confirm-name NAME] [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	d, err := c.api.Device(cx, pos[0])
	if err != nil {
		return err
	}
	name := *confirm
	set := false
	fs.Visit(func(f *flagT) {
		if f.Name == "confirm-name" {
			set = true
		}
	})
	if !set {
		fmt.Fprintf(c.out, "Removing %s: its key is removed from this server now and it can no longer connect or back up.\n", d.Name)
		fmt.Fprintf(c.out, "Its backups stay on this server as the set %s; delete that set later if you no longer need them.\n", d.Name)
		fmt.Fprintf(c.errw, "Type the client's name, %s, to confirm: ", d.Name)
		line, _ := bufio.NewReader(c.stdin).ReadString('\n')
		name = line
	}
	if !strings.EqualFold(strings.TrimSpace(name), d.Name) {
		return errNotConfirmed
	}
	res, err := c.api.RevokeDevice(cx, d.ID, d.Name)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, res)
	}
	fmt.Fprintf(c.out, "%s was removed. Its backups stay on this server as the set %s.\n", d.Name, res.Set.Label)
	return nil
}

// ---- Device role

func (c *cli) enrol(g globals, args []string) error {
	fs := c.newFlagSet("connect", &g)
	cancelIt := fs.Bool("cancel", false, "cancel a connection in progress")
	forget := fs.Bool("forget", false, "forget the server (after a revoke, or to connect with another server)")
	asJSON := fs.Bool("json", false, "print JSON")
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
	case *cancelIt:
		if len(pos) != 0 {
			return usagef("usage: bwf connect --cancel")
		}
		if err := c.api.EnrolCancel(cx); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "The connection was cancelled.")
		return nil
	case *forget:
		if len(pos) != 0 {
			return usagef("usage: bwf connect --forget")
		}
		if cur, ok := c.pendingLink(cx); ok {
			if !c.askYes(bufio.NewReader(c.stdin), "This computer is still connecting to "+boxWord(cur)+" (since "+formatTime(cur.CreatedAt)+"). Cancel it?") {
				return errNotConfirmed
			}
			if err := c.api.EnrolForget(cx); err != nil {
				return err
			}
			fmt.Fprintln(c.out, "The connection was cancelled. To connect again, ask your server for a new code: bwf connect CODE")
			return nil
		}
		if !c.askYes(bufio.NewReader(c.stdin), "Forget the server? This computer stops backing up until it is connected again.") {
			return errNotConfirmed
		}
		if err := c.api.EnrolForget(cx); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "The server was forgotten. Your folders and schedule are kept for a new connection.")
		return nil
	case len(pos) == 1 && pos[0] == "status":
		s, err := c.api.EnrolStatus(cx)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, s)
		}
		fmt.Fprintf(c.out, "Connection: %s\n", linkWords(s.State))
		if s.BoxName != "" {
			fmt.Fprintf(c.out, "  server  %s\n  client  %s\n", s.BoxName, s.DeviceName)
		}
		if s.Words != "" {
			fmt.Fprintf(c.out, "  words   %s\n", s.Words)
		}
		if !s.ExpiresAt.IsZero() {
			fmt.Fprintf(c.out, "  expires %s\n", formatTime(s.ExpiresAt))
		}
		if s.AwaitingConfirm {
			fmt.Fprintf(c.out, "Waiting for %s to confirm this computer. Its owner confirms it on the server: bwf client confirm %q, or Clients in the server's web page.\n", boxWord(s), s.DeviceName)
		}
		if s.State == "confirm_needed" || s.State == "waiting_box" {
			fmt.Fprintf(c.out, "Connecting to %s: it connects as soon as %s is online. If it does not, ask the server for a new code and start again: bwf connect --cancel\n", boxWord(s), boxWord(s))
		}
		return nil
	case len(pos) > 1 || (len(pos) == 0 && stdinIsTerminal(c.stdin)):
		return usagef("usage: bwf connect CODE|- | bwf connect status | bwf connect --cancel | bwf connect --forget")
	}
	code := ""
	if len(pos) == 1 {
		code = pos[0]
	}
	if code == "" || code == "-" {
		// Reading from stdin keeps the code out of the process list.
		b, err := io.ReadAll(io.LimitReader(c.stdin, 64<<10))
		if err != nil {
			return fmt.Errorf("reading the connection code from standard input: %w", err)
		}
		if code = strings.TrimSpace(string(b)); code == "" {
			return usagef("no connection code given on the command line or standard input")
		}
	}
	req := localapi.EnrolRequest{Code: code}
	if cur, ok := c.pendingLink(cx); ok && len(pos) == 1 && pos[0] != "-" && stdinIsTerminal(c.stdin) {
		// A new code while an enrolment is in progress (contracts §28.1.3).
		if !c.askYes(bufio.NewReader(c.stdin), "This computer is still connecting to "+boxWord(cur)+" (since "+formatTime(cur.CreatedAt)+"). Cancel that and use the new code?") {
			return errNotConfirmed
		}
		req.ReplacePending = true
	}
	// Without a terminal the daemon's 409 says what to do.
	s, err := c.api.EnrolWith(cx, req)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Server: %s\nThis computer is called: %s\n", s.BoxName, s.DeviceName)
	if s.Words != "" {
		fmt.Fprintf(c.out, "Words: %s (the server shows the same on this computer's page)\n", s.Words)
	}
	fmt.Fprintf(c.out, "This computer joined %s and connects by itself within a minute or two. Check with: bwf connect status\n", s.BoxName)
	fmt.Fprintln(c.out, "Then choose the folders to back up: run bwf backup to see the suggested folders.")
	return nil
}

// pendingLink is the device's link when an enrolment is in progress.
func (c *cli) pendingLink(cx context.Context) (localapi.DeviceEnrolment, bool) {
	cur, err := c.api.EnrolStatus(cx)
	if err != nil {
		return cur, false
	}
	return cur, cur.State == "confirm_needed" || cur.State == "waiting_box"
}

// boxWord is the box's name, or "its server".
// linkWords is a client's link to its server in words (`bwf connect
// status`, `bwf status`); the API keeps its values (contracts §30.2).
func linkWords(st string) string {
	switch st {
	case localapi.LinkNone, "":
		return "not connected to a server"
	case localapi.LinkConfirmNeeded:
		return "connecting (sending this computer's answer to the code)"
	case localapi.LinkWaitingBox:
		return "connecting (waiting for the server)"
	case localapi.LinkActive:
		return "connected"
	case localapi.LinkRevoked:
		return "removed by the server"
	}
	return "unknown (" + st + ")"
}

// enrolWords is a connection code's state on the server, in words.
func enrolWords(st string) string {
	switch st {
	case localapi.EnrolWaiting:
		return "waiting for the client"
	case localapi.EnrolConfirmNeeded:
		return "waiting for the six words to be confirmed"
	case localapi.EnrolDone:
		return "joined"
	case localapi.EnrolExpired:
		return "expired"
	case localapi.EnrolCancelled:
		return "cancelled"
	case localapi.EnrolDeclined:
		return "declined"
	case localapi.EnrolFailed:
		return "failed"
	}
	return "unknown (" + st + ")"
}

func boxWord(e localapi.DeviceEnrolment) string {
	if e.BoxName != "" {
		return e.BoxName
	}
	return "its server"
}

func (c *cli) backup(g globals, args []string) error {
	sub := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "show":
		return c.backupShow(g, args)
	case "now":
		return c.backupNow(g, args)
	case "edit":
		return c.backupEdit(g, args)
	case "history":
		return c.backupHistory(g, args)
	default:
		return usagef("unknown backup command %q (show, now, edit, history)", sub)
	}
}

func (c *cli) backupShow(g globals, args []string) error {
	fs := c.newFlagSet("backup", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	s, err := c.api.DeviceSelf(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, s)
	}
	c.printDeviceSelf(s)
	c.printSuggestions(cx, s)
	return nil
}

// printSuggestions, for a device with no folders yet, shows the suggested
// folders and the one command to accept them (contracts §28.3.4). The
// suggestions are not part of DeviceSelf, nor of --json.
func (c *cli) printSuggestions(cx context.Context, s localapi.DeviceSelf) {
	if len(s.Sources) > 0 {
		return
	}
	switch s.Link.State {
	case localapi.LinkActive:
	case localapi.LinkConfirmNeeded, localapi.LinkWaitingBox:
		return // the warning says what to do
	default:
		fmt.Fprintln(c.out, "Connect this computer to a server first: bwf connect CODE (ask your server for a connection code)")
		return
	}
	// An older bwfd has no suggestions: the same as nothing to suggest.
	sg, err := c.api.DeviceSuggestions(cx)
	if err != nil || len(sg.Sources) == 0 {
		fmt.Fprintln(c.out, "No folders are backed up yet. Choose them with: bwf backup edit --source FOLDER")
		return
	}
	fmt.Fprintln(c.out, "No folders are backed up yet. Suggested for this computer:")
	for _, f := range sg.Sources {
		fmt.Fprintf(c.out, "  %s\n", f)
	}
	if len(sg.Excludes) > 0 {
		fmt.Fprintf(c.out, "leaving out caches and the trash (%s).\n", strings.Join(sg.Excludes, ", "))
	}
	fmt.Fprintln(c.out, "To back these up, run: bwf backup edit --suggested")
	fmt.Fprintln(c.out, "To choose others: bwf backup edit --source FOLDER [--source FOLDER]...")
}

// printDeviceSelf is the device's status for backup show and status.
func (c *cli) printDeviceSelf(s localapi.DeviceSelf) {
	w := func(k, f string, a ...any) { fmt.Fprintf(c.out, "  %-16s %s\n", k, fmt.Sprintf(f, a...)) }
	if s.Box.Name != "" {
		fmt.Fprintf(c.out, "Server: %s (%s", s.Box.Name, s.Box.Connection)
		if s.Box.Endpoint != "" {
			fmt.Fprintf(c.out, " at %s", s.Box.Endpoint)
		}
		fmt.Fprintln(c.out, ")")
		if s.Box.LastError != "" {
			w("problem", "%s", s.Box.LastError)
		}
	}
	w("link", "%s", linkWords(s.Link.State))
	w("folders", "%s", strings.Join(s.Sources, ", "))
	if len(s.Excludes) > 0 {
		w("excludes", "%s", strings.Join(s.Excludes, ", "))
	}
	w("schedule", "%s", deviceScheduleText(s.Schedule))
	w("state", "%s", s.Run.State)
	if p := s.Run.Progress; p != nil && s.Run.State == localapi.DeviceRunRunning {
		w("progress", "%s", localapi.ProgressText(*p))
	}
	if s.Run.State == localapi.DeviceRunWaiting {
		w("waiting", "%s", waitingText(s))
	}
	w("next run", "%s", formatTimeOr(s.Run.NextRunAt, "not planned"))
	w("last success", "%s", formatTime(s.Run.LastSuccessAt))
	if s.Run.LastError != "" {
		w("last error", "%s", s.Run.LastError)
	}
	if v := s.BoxView; v != nil {
		w("on the server", "%d snapshots, %s (as of %s)", v.Snapshots, localapi.FormatQuota(v.SizeBytes), formatTime(v.FetchedAt))
		for _, cp := range v.Copies {
			w("copy", "%s: %s", cp.Friend, copyWords(cp.State))
		}
	}
	for _, x := range s.Warnings {
		fmt.Fprintf(c.out, "warning: %s\n", x.Message)
	}
}

// waitingText is the "waiting" line of a device that waits for its box:
// "for SERVER since WHEN (SERVER not reachable since WHEN)".
func waitingText(s localapi.DeviceSelf) string {
	box := s.Box.Name
	if box == "" {
		box = s.Link.BoxName
	}
	if box == "" {
		box = "the server"
	}
	out := "for " + box
	if !s.Run.WaitingSince.IsZero() {
		out += " since " + formatTime(s.Run.WaitingSince)
	}
	if s.Box.LastSeenAt.IsZero() {
		return out + " (" + box + " has not been reachable yet)"
	}
	return out + " (" + box + " not reachable since " + formatTime(s.Box.LastSeenAt) + ")"
}

func (c *cli) backupNow(g globals, args []string) error {
	fs := c.newFlagSet("backup now", &g)
	wait := fs.Bool("wait", false, "follow the run; exit 1 if it fails")
	tmo := timeoutFlag(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args); err != nil {
		return err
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
	if *wait {
		// A client that is not (yet) a client of its server never gets a
		// run to follow: say so now instead of waiting for ever.
		if s, serr := c.api.DeviceSelf(cx); serr == nil {
			switch {
			case s.Link.AwaitingConfirm:
				return fmt.Errorf("waiting for %s to confirm this computer; no backup can run until its owner confirms it on the server: bwf client confirm %q, or Clients in the server's web page", boxWord(s.Link), s.Link.DeviceName)
			case s.Link.State == localapi.LinkConfirmNeeded || s.Link.State == localapi.LinkWaitingBox:
				return fmt.Errorf("not connected to %s yet (%s); check with: bwf connect status", boxWord(s.Link), linkWords(s.Link.State))
			case s.Link.State == localapi.LinkNone:
				return errors.New("not connected to a server yet; connect this computer first: bwf connect -  (the code on standard input)")
			}
		}
	}
	before, err := c.api.DeviceHistory(cx)
	if err != nil {
		return err
	}
	info, err := c.api.DeviceRunNow(cx)
	if err != nil {
		return err
	}
	if !*wait {
		if *asJSON {
			return printJSON(c.out, info)
		}
		fmt.Fprintln(c.out, runStartedText(info))
		return nil
	}
	// A person watching gets a progress line now and then.
	showProgress := !*asJSON && stdoutIsTerminal(c.out)
	var printedAt time.Time
	lastLine := ""
	for {
		if limit.expired() {
			return limit.err("the backup to end (it keeps running; see bwf backup history)")
		}
		time.Sleep(enrolPoll)
		wx, wcancel := context.WithTimeout(context.Background(), 30*time.Second)
		h, err := c.api.DeviceHistory(wx)
		if err == nil && showProgress && time.Since(printedAt) >= progressPrintEvery {
			if s, serr := c.api.DeviceSelf(wx); serr == nil && s.Run.State == localapi.DeviceRunRunning && s.Run.Progress != nil {
				if line := localapi.ProgressText(*s.Run.Progress); line != lastLine {
					fmt.Fprintln(c.out, "Backing up: "+line)
					printedAt, lastLine = time.Now(), line
				}
			}
		}
		wcancel()
		if err != nil {
			return err
		}
		if len(h.Runs) > len(before.Runs) || (len(h.Runs) > 0 && len(before.Runs) > 0 && h.Runs[0].ID != before.Runs[0].ID) {
			r := h.Runs[0]
			if *asJSON {
				if err := printJSON(c.out, r); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(c.out, "Backup %s: snapshot %s, %d new files, %s added.\n", r.Result, shortID(r.Snapshot), r.FilesNew,
					localapi.FormatQuota(uint64(max(r.BytesAdded, 0))))
				if r.Warning != "" {
					fmt.Fprintf(c.out, "warning: %s\n", r.Warning)
				}
			}
			if r.Result == "failed" || r.Result == "cancelled" {
				return errors.New("the backup " + r.Result + ": " + r.Error)
			}
			return nil
		}
	}
}

// runStartedText is the answer of "back up now".
func runStartedText(info localapi.DeviceRunInfo) string {
	if info.State == localapi.DeviceRunWaiting {
		return "The backup waits for the server; it starts as soon as the server is connected."
	}
	return "Backup started."
}

// deviceScheduleText is a device's schedule in words (contracts §25.5):
// "every day, starting between 10:23 and 11:23", or "at 10:23" with no
// window.
func deviceScheduleText(sc localapi.SetSchedule) string {
	every := "every " + formatSeconds(sc.IntervalS)
	if sc.IntervalS == 86400 {
		every = "every day"
	}
	if sc.JitterS <= 0 {
		return every + ", at " + sc.At
	}
	return fmt.Sprintf("%s, starting between %s and %s", every, sc.At, localapi.WindowEnd(sc.At, sc.JitterS))
}

func (c *cli) backupEdit(g globals, args []string) error {
	fs := c.newFlagSet("backup edit", &g)
	var sources, excludes listFlag
	fs.Var(&sources, "source", "a folder to back up (repeatable; replaces the list)")
	fs.Var(&excludes, "exclude", "a restic exclude pattern (repeatable; replaces the list)")
	noEx := fs.Bool("no-excludes", false, "remove every exclude pattern")
	suggested := fs.Bool("suggested", false, "back up the folders suggested for this computer (see: bwf backup)")
	every := fs.String("every", "", "how often: 1h..12h or 1d..7d")
	at := fs.String("at", "", "the first slot of the day, HH:MM (the window's start)")
	jitter := fs.String("jitter", "", "the window's length: each run starts up to this much after its slot, 0 to 12h")
	window := fs.String("window", "", "start each backup between these times, HH:MM-HH:MM (this computer's time, at most 12 hours)")
	pause := fs.Bool("pause", false, "stop the scheduled backups")
	resume := fs.Bool("resume", false, "resume the scheduled backups")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flagT) { given[f.Name] = true })
	var req localapi.DeviceSettingsRequest
	if *suggested {
		switch {
		case given["source"]:
			return usagef("use either --suggested or --source")
		case *noEx:
			return usagef("use either --suggested or --no-excludes")
		case given["exclude"]:
			return usagef("use either --suggested or --exclude")
		}
	}
	if given["source"] {
		srcs := make([]string, len(sources))
		for i, s := range sources {
			abs, err := filepath.Abs(s)
			if err != nil {
				return err
			}
			srcs[i] = abs
		}
		req.Sources = &srcs
	}
	if given["exclude"] {
		if *noEx {
			return usagef("--no-excludes cannot be combined with --exclude")
		}
		ex := slices.Clone([]string(excludes))
		req.Excludes = &ex
	} else if *noEx {
		req.Excludes = &[]string{}
	}
	if given["window"] && (given["at"] || given["jitter"]) {
		return usagef("give --window, or --at and --jitter, not both")
	}
	if given["every"] || given["at"] || given["jitter"] || given["window"] {
		req.Schedule = &localapi.SetScheduleRequest{}
		if given["every"] {
			d, err := parseDays(*every)
			if err != nil || d <= 0 {
				return usagef("--every: use for example 6h, 24h, 1d or 7d")
			}
			req.Schedule.IntervalS = ptrTo(int64(d / time.Second))
		}
		if given["window"] {
			// The backup window (contracts §25.5): at is its start, the
			// jitter its length.
			from, until, ok := strings.Cut(strings.TrimSpace(*window), "-")
			if !ok {
				return usagef("--window: use HH:MM-HH:MM, for example 18:00-22:00")
			}
			a, j, err := localapi.ParseWindow(strings.TrimSpace(from), strings.TrimSpace(until))
			if err != nil {
				return usagef("--window: %v", err)
			}
			req.Schedule.At, req.Schedule.JitterS = &a, &j
		}
		if given["at"] {
			req.Schedule.At = at
		}
		if given["jitter"] {
			d, err := parseDays(*jitter)
			if err != nil {
				return usagef("--jitter: use for example 30m, 1h or 0")
			}
			req.Schedule.JitterS = ptrTo(int64(d / time.Second))
		}
	}
	switch {
	case *pause && *resume:
		return usagef("give --pause or --resume, not both")
	case *pause:
		req.Paused = ptrTo(true)
	case *resume:
		req.Paused = ptrTo(false)
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	var sg localapi.FolderSuggestion
	hadNone := false
	if *suggested {
		before, err := c.api.DeviceSelf(cx)
		if err != nil {
			return err
		}
		if sg, err = c.api.DeviceSuggestions(cx); err != nil {
			return err
		}
		if len(sg.Sources) == 0 {
			return errors.New("There is no folder to suggest on this computer; choose them with --source FOLDER")
		}
		hadNone = len(before.Sources) == 0
		ex := slices.Clone(before.Excludes)
		for _, e := range sg.Excludes {
			if !slices.Contains(ex, e) {
				ex = append(ex, e)
			}
		}
		req.Sources, req.Excludes = &sg.Sources, &ex
	}
	s, err := c.api.UpdateDeviceSettings(cx, req)
	if err != nil {
		return err
	}
	var started *localapi.DeviceRunInfo
	if *suggested && hadNone {
		// Running the command is the user's confirmation, as the web's
		// "Save and back up now" is.
		info, err := c.api.DeviceRunNow(cx)
		if err != nil {
			return err
		}
		started = &info
	}
	if *asJSON {
		return printJSON(c.out, s)
	}
	if *suggested {
		fmt.Fprintf(c.out, "Backing up: %s", strings.Join(sg.Sources, ", "))
		if len(sg.Excludes) > 0 {
			fmt.Fprint(c.out, " (leaving out caches and the trash)")
		}
		fmt.Fprintln(c.out, ".")
		if started != nil {
			fmt.Fprintln(c.out, runStartedText(*started))
		}
		return nil
	}
	c.printDeviceSelf(s)
	return nil
}

func (c *cli) backupHistory(g globals, args []string) error {
	fs := c.newFlagSet("backup history", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	h, err := c.api.DeviceHistory(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, h)
	}
	if len(h.Runs) == 0 {
		fmt.Fprintln(c.out, "No backups yet.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "STARTED\tKIND\tRESULT\tSNAPSHOT\tNEW FILES\tADDED\tERROR")
	for _, r := range h.Runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", formatTime(r.StartedAt), localapi.HistoryKindWord(r.Kind), r.Result, shortID(r.Snapshot),
			r.FilesNew, localapi.FormatQuota(uint64(max(r.BytesAdded, 0))), firstLine(r.Error+r.Warning))
	}
	return tw.Flush()
}

// deviceSnapshots is `bwf snapshots` without a set (a device).
func (c *cli) deviceSnapshots(asJSON bool) error {
	cx, cancel := ctx()
	defer cancel()
	l, err := c.api.DeviceSnapshots(cx)
	if err != nil {
		var ae *localapi.APIError
		if errors.As(err, &ae) && ae.Code == localapi.CodeWrongRole {
			return usagef("usage: bwf snapshots SET [--from local|FRIEND] [--json]")
		}
		return err
	}
	if asJSON {
		return printJSON(c.out, l)
	}
	if len(l.Snapshots) == 0 {
		fmt.Fprintln(c.out, "No snapshots on the server yet.")
	} else {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tTIME\tPATHS")
		for _, s := range l.Snapshots {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", shortID(s.ID), formatTime(s.Time), strings.Join(s.Paths, ", "))
		}
		tw.Flush()
	}
	for _, w := range l.Warnings {
		fmt.Fprintf(c.out, "warning: %s\n", w)
	}
	return nil
}

func (c *cli) ls(g globals, args []string) error {
	fs := c.newFlagSet("ls", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usagef("usage: bwf ls SNAPSHOT [PATH] [--json]")
	}
	path := "/"
	if len(pos) == 2 {
		path = pos[1]
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	l, err := c.api.DeviceLs(cx, pos[0], path)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, l)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, e := range l.Entries {
		size := ""
		if e.Type == "file" {
			size = localapi.FormatQuota(e.Size)
		}
		name := e.Name
		if e.Type == "dir" {
			name += "/"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", name, size, formatTime(e.MTime))
	}
	tw.Flush()
	if l.Truncated {
		fmt.Fprintln(c.out, "(more entries not shown)")
	}
	return nil
}

// deviceRestore is `bwf restore` without a set (a device).
func (c *cli) deviceRestore(snapshot, target string, includes []string, force, wait, asJSON bool, limit waitLimit) error {
	cx, cancel := ctx()
	job, err := c.api.DeviceRestore(cx, localapi.DeviceRestoreRequest{Snapshot: snapshot, Target: target, Include: includes, Force: force})
	cancel()
	if err != nil {
		return err
	}
	return c.followRestore(job, wait, asJSON, limit)
}

// ---- helpers

func daysText(n int) string {
	if n <= 0 {
		return "off"
	}
	return fmt.Sprintf("after %d days without a backup", n)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 80 {
		s = s[:77] + "..."
	}
	return s
}
