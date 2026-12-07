package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/bwf/bwf/internal/localapi"
)

// Health and alert output and flags (contracts §18.4).

// lastSeen prints the last liveness reply, or "never".
func lastSeen(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return formatTime(t)
}

// myDataCell is the "MY DATA THERE" cell: "used of quota", "?" before the
// partner's first report, with " (stale)" when the report is old.
func myDataCell(v localapi.DataView) string {
	if v.FetchedAt.IsZero() {
		return "? of " + localapi.FormatQuota(v.QuotaBytes)
	}
	s := localapi.FormatQuota(v.UsedBytes) + " of " + localapi.FormatQuota(v.QuotaBytes)
	if v.Stale {
		s += " (stale)"
	}
	return s
}

// theirDataCell is the "THEIR DATA HERE" cell.
func theirDataCell(v localapi.DataView) string {
	return localapi.FormatQuota(v.UsedBytes) + " of " + localapi.FormatQuota(v.QuotaBytes)
}

// printDataView prints one direction of a partner's storage, one block per
// repository.
func (c *cli) printDataView(title string, v localapi.DataView, mine bool) {
	fmt.Fprintf(c.out, "\n%s:\n", title)
	if mine {
		switch {
		case v.FetchedAt.IsZero():
			fmt.Fprintln(c.out, "  (no report from the partner yet)")
		case v.Stale:
			fmt.Fprintf(c.out, "  (stale: reported %s)\n", formatTime(v.FetchedAt))
		default:
			fmt.Fprintf(c.out, "  (reported %s)\n", formatTime(v.FetchedAt))
		}
	}
	if v.Error != "" {
		fmt.Fprintf(c.out, "  problem              %s\n", v.Error)
	}
	for _, r := range v.Repositories {
		switch {
		case r.ID == "default":
			fmt.Fprintf(c.out, "  repository default\n")
		case mine && r.Label != "":
			fmt.Fprintf(c.out, "  backup set %q (%s)\n", r.Label, r.ID)
		case mine:
			fmt.Fprintf(c.out, "  backup set %s (deleted on this box)\n", r.ID)
		default:
			fmt.Fprintf(c.out, "  backup set %s\n", r.ID)
		}
		if r.Missing {
			fmt.Fprintln(c.out, "    not there yet")
			continue
		}
		if r.Orphan {
			fmt.Fprintln(c.out, "    no longer sent there (its data stays, and counts against the quota)")
		}
		if r.RepoURL != "" && r.ID != "default" {
			fmt.Fprintf(c.out, "    restic URL         %s\n", r.RepoURL)
		}
		fmt.Fprintf(c.out, "    used               %s of %s\n", localapi.FormatQuota(r.UsedBytes), localapi.FormatQuota(r.QuotaBytes))
		fmt.Fprintf(c.out, "    files              %d of %d\n", r.Files, r.MaxFiles)
		fmt.Fprintf(c.out, "    initialised        %s\n", yesNo(r.Initialized))
		last := "none"
		if r.LastSnapshotAt != nil {
			last = formatTime(*r.LastSnapshotAt)
		}
		fmt.Fprintf(c.out, "    last snapshot      %s\n", last)
		fmt.Fprintf(c.out, "    append-only        %s\n", yesNo(r.AppendOnly))
		if r.PruneWindowUntil != nil {
			fmt.Fprintf(c.out, "    prune allowed until %s\n", formatTime(*r.PruneWindowUntil))
		}
		if r.GraceUntil != nil {
			fmt.Fprintf(c.out, "    kept until         %s\n", formatTime(*r.GraceUntil))
		}
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// alertFlagValues collects the alert flags of "bwf settings".
type alertFlagValues struct {
	set          bool // any alert flag given
	webhook      *string
	smtp         localapi.SMTPSettings
	smtpSet      bool
	passwordFlag *string
	unreachable  *int64
	snapshotAge  *int64
	quotaPercent *int
	holdBurst    *int
	// The follow-ups (contracts §23.10).
	burstBytes *int64
	burstSnaps *int64
	burstWeek  *int
	graceLead  *int
}

// registerAlertFlags adds the alert flags to fs.
func (c *cli) registerAlertFlags(fs *flag.FlagSet) *alertFlagValues {
	a := &alertFlagValues{}
	str := func(name, help string, dst **string, smtp bool) {
		fs.Func(name, help, func(v string) error {
			*dst = &v
			a.set = true
			a.smtpSet = a.smtpSet || smtp
			return nil
		})
	}
	str("alert-webhook", "webhook URL for alerts, \"-\" to read it from standard input, \"\" to turn it off", &a.webhook, false)
	str("alert-smtp-host", "SMTP server for alert emails (\"\" turns email off)", &a.smtp.Host, true)
	str("alert-smtp-user", "SMTP user name", &a.smtp.Username, true)
	str("alert-smtp-from", "sender address of alert emails", &a.smtp.From, true)
	str("alert-smtp-to", "recipients of alert emails, separated by commas", &a.smtp.To, true)
	fs.Func("alert-smtp-password", "\"-\": read the SMTP password from standard input", func(v string) error {
		// Any other value is refused in finish, not here: the flag
		// package would repeat the value in its error message.
		a.passwordFlag = &v
		a.set, a.smtpSet = true, true
		return nil
	})
	fs.Func("alert-smtp-port", "SMTP port: 587 (STARTTLS) or 465 (TLS)", func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("use a port from 1 to 65535")
		}
		a.smtp.Port = &n
		a.set, a.smtpSet = true, true
		return nil
	})
	fs.Func("alert-smtp-insecure", "true: send without TLS (only to a server on this machine)", func(v string) error {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("use true or false")
		}
		a.smtp.Insecure = &b
		a.set, a.smtpSet = true, true
		return nil
	})
	dur := func(name, help string, dst **int64) {
		fs.Func(name, help, func(v string) error {
			d, err := parseDays(v)
			if err != nil {
				return err
			}
			secs := int64(d / time.Second)
			*dst = &secs
			a.set = true
			return nil
		})
	}
	dur("alert-unreachable", "alert when a partner is unreachable this long (e.g. 3d; 0 = off)", &a.unreachable)
	dur("alert-snapshot-age", "alert when your last backup on a partner is this old (e.g. 7d; 0 = off)", &a.snapshotAge)
	fs.Func("alert-hold-burst", "alert when more than this % of a backup is deleted within a day (0 = off)", func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			return errors.New("use a number from 0 to 100")
		}
		a.holdBurst = &n
		a.set = true
		return nil
	})
	fs.Func("alert-hold-burst-size", "also alert when more than SIZE of a backup is deleted within a day (e.g. 10GiB; 0 = off)", func(v string) error {
		n, err := localapi.ParseQuota(v)
		if err != nil {
			return err
		}
		b := int64(n)
		a.burstBytes = &b
		a.set = true
		return nil
	})
	fs.Func("alert-hold-burst-snapshots", "also alert when N snapshot files of one backup are deleted within a day (0 = off)", func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return errors.New("use a number, 0 to turn it off")
		}
		a.burstSnaps = &n
		a.set = true
		return nil
	})
	fs.Func("alert-hold-burst-week", "also alert when more than this % of a backup is deleted within 7 days (0 = off)", func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			return errors.New("use a number from 0 to 100")
		}
		a.burstWeek = &n
		a.set = true
		return nil
	})
	fs.Func("alert-grace-lead", "warn this many days before an ended pairing's data is deleted (1 to 365)", func(v string) error {
		n, err := strconv.Atoi(strings.TrimSuffix(v, "d"))
		if err != nil || n < 1 || n > 365 {
			return errors.New("use a number of days from 1 to 365")
		}
		a.graceLead = &n
		a.set = true
		return nil
	})
	fs.Func("alert-quota-percent", "alert when a repository uses this % of its quota (0 = off)", func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			return errors.New("use a number from 0 to 100")
		}
		a.quotaPercent = &n
		a.set = true
		return nil
	})
	return a
}

// finish reads what is to be read from standard input and puts the alert
// flags into s.Alerts.
func (a *alertFlagValues) finish(stdin io.Reader, s *localapi.Settings) error {
	if !a.set {
		return nil
	}
	if a.passwordFlag != nil && *a.passwordFlag != "-" {
		return usagef("the SMTP password is only read from standard input: use --alert-smtp-password - (never put it on the command line)")
	}
	webhookStdin := a.webhook != nil && *a.webhook == "-"
	if webhookStdin && a.passwordFlag != nil {
		return usagef("only one of --alert-webhook - and --alert-smtp-password - can read standard input")
	}
	var r *bufio.Reader
	if webhookStdin || a.passwordFlag != nil {
		r = bufio.NewReader(stdin)
	}
	if webhookStdin {
		line, err := readSecretLine(r)
		if err != nil {
			return fmt.Errorf("reading the webhook URL from standard input: %w", err)
		}
		a.webhook = &line
	}
	if a.passwordFlag != nil {
		line, err := readSecretLine(r)
		if err != nil {
			return fmt.Errorf("reading the SMTP password from standard input: %w", err)
		}
		a.smtp.Password = &line
	}
	al := &localapi.AlertSettings{
		WebhookURL:        a.webhook,
		UnreachableAfterS: a.unreachable,
		SnapshotMaxAgeS:   a.snapshotAge,
		QuotaPercent:      a.quotaPercent,
		HoldBurstPercent:  a.holdBurst,

		HoldBurstBytes:       a.burstBytes,
		HoldBurstSnapshots:   a.burstSnaps,
		HoldBurstWeekPercent: a.burstWeek,
		GraceEndingLeadDays:  a.graceLead,
	}
	if a.smtpSet {
		sm := a.smtp
		al.SMTP = &sm
	}
	if s.Alerts != nil {
		// --alert-device-backup-old was given too.
		al.DeviceBackupOldDays = s.Alerts.DeviceBackupOldDays
	}
	s.Alerts = al
	return nil
}

// readSecretLine reads one line, without its line ending. The value is not
// echoed or logged.
func readSecretLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		if errors.Is(err, io.EOF) {
			return "", errors.New("nothing to read")
		}
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// parseDays parses a duration: a Go duration ("36h", "90m") or a number of
// days ("3d", "1.5d"); "0" is zero.
func parseDays(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "0" {
		return 0, nil
	}
	if n, ok := strings.CutSuffix(v, "d"); ok {
		f, err := strconv.ParseFloat(n, 64)
		if err == nil && f >= 0 && f <= 3650 {
			return time.Duration(f * float64(24*time.Hour)), nil
		}
	} else if d, err := time.ParseDuration(v); err == nil && d >= 0 {
		return d, nil
	}
	return 0, fmt.Errorf("invalid duration %q: use for example 3d, 36h or 90m (0 turns the alert off)", v)
}

// formatSeconds prints a threshold in days, hours or minutes.
func formatSeconds(s int64) string {
	if s == 0 {
		return "off"
	}
	d := time.Duration(s) * time.Second
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	default:
		return d.String()
	}
}

// printAlertSettings prints the alert part of the settings. The webhook is
// shown redacted and the password only as set or not set: the daemon
// never returns them.
func (c *cli) printAlertSettings(a *localapi.AlertSettings, overridden []string) {
	if a == nil {
		return
	}
	// note is " (set by bwfd's --flag)" for a value this run's bwfd
	// overrides (contracts §23.6.3).
	note := func(path string) string { return overrideNote(overridden, path) }
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	fmt.Fprintln(c.out, "\nAlerts:")
	hook := a.Webhook
	if hook == "" {
		hook = "(none)"
	}
	fmt.Fprintf(c.out, "  webhook          %s\n", hook)
	if sm := a.SMTP; sm != nil && deref(sm.Host) != "" {
		port := 0
		if sm.Port != nil {
			port = *sm.Port
		}
		fmt.Fprintf(c.out, "  email via        %s port %d\n", deref(sm.Host), port)
		fmt.Fprintf(c.out, "  email from       %s\n", deref(sm.From))
		fmt.Fprintf(c.out, "  email to         %s\n", deref(sm.To))
		if u := deref(sm.Username); u != "" {
			pw := "no password set"
			if sm.PasswordSet {
				pw = "password set"
			}
			fmt.Fprintf(c.out, "  email login      %s (%s)\n", u, pw)
		}
		if sm.Insecure != nil && *sm.Insecure {
			fmt.Fprintln(c.out, "  email security   NONE (insecure, for tests on this machine)")
		}
	} else {
		fmt.Fprintln(c.out, "  email            (none)")
	}
	if a.UnreachableAfterS != nil {
		fmt.Fprintf(c.out, "  unreachable      %s%s\n", formatSeconds(*a.UnreachableAfterS), note("alerts.unreachable_after_s"))
	}
	if a.SnapshotMaxAgeS != nil {
		fmt.Fprintf(c.out, "  snapshot age     %s%s\n", formatSeconds(*a.SnapshotMaxAgeS), note("alerts.snapshot_max_age_s"))
	}
	if a.QuotaPercent != nil {
		q := "off"
		if *a.QuotaPercent > 0 {
			q = fmt.Sprintf("%d%%", *a.QuotaPercent)
		}
		fmt.Fprintf(c.out, "  quota above      %s\n", q)
	}
	if a.HoldBurstPercent != nil {
		q := "off"
		if *a.HoldBurstPercent > 0 {
			q = fmt.Sprintf("%d%% within a day", *a.HoldBurstPercent)
		}
		fmt.Fprintf(c.out, "  deleted above    %s\n", q)
	}
	if a.HoldBurstBytes != nil {
		q := "off"
		if *a.HoldBurstBytes > 0 {
			q = formatSize(*a.HoldBurstBytes) + " within a day"
		}
		fmt.Fprintf(c.out, "  deleted size     %s\n", q)
	}
	if a.HoldBurstSnapshots != nil {
		q := "off"
		if *a.HoldBurstSnapshots > 0 {
			q = fmt.Sprintf("%d snapshot files within a day", *a.HoldBurstSnapshots)
		}
		fmt.Fprintf(c.out, "  deleted count    %s\n", q)
	}
	if a.HoldBurstWeekPercent != nil {
		q := "off"
		if *a.HoldBurstWeekPercent > 0 {
			q = fmt.Sprintf("%d%% within 7 days", *a.HoldBurstWeekPercent)
		}
		fmt.Fprintf(c.out, "  deleted in week  %s\n", q)
	}
	if a.GraceEndingLeadDays != nil {
		fmt.Fprintf(c.out, "  grace warning    %d days before the deletion%s\n", *a.GraceEndingLeadDays, note("alerts.grace_ending_lead_days"))
	}
}

// overrideFlags names the bwfd flag behind each overridable setting
// (contracts §23.6.3).
var overrideFlags = map[string]string{
	"forwarder_first_port":          "--forwarder-port",
	"alerts.unreachable_after_s":    "--alert-unreachable",
	"alerts.snapshot_max_age_s":     "--alert-snapshot-age",
	"alerts.grace_ending_lead_days": "--alert-grace-lead",
}

// overrideNote is " (set by bwfd's --flag)" when path is overridden.
func overrideNote(overridden []string, path string) string {
	if !slices.Contains(overridden, path) {
		return ""
	}
	return fmt.Sprintf(" (set by bwfd's %s)", overrideFlags[path])
}

// formatSize shows a size setting: whole GiB or MiB as such, otherwise
// in decimal units.
func formatSize(n int64) string {
	switch {
	case n > 0 && n%(1<<30) == 0:
		return fmt.Sprintf("%dGiB", n>>30)
	case n > 0 && n%(1<<20) == 0:
		return fmt.Sprintf("%dMiB", n>>20)
	}
	return localapi.FormatQuota(uint64(max(n, 0)))
}

// ---- alerts

func (c *cli) alerts(g globals, args []string) error {
	fs := c.newFlagSet("alerts", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("alerts takes no arguments")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	l, err := c.api.Alerts(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, l)
	}
	if len(l.Active) == 0 {
		fmt.Fprintln(c.out, "No active alerts.")
	} else {
		fmt.Fprintln(c.out, "Active alerts:")
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  PARTNER\tCONDITION\tSINCE\tMESSAGE")
		for _, a := range l.Active {
			cond := a.Condition
			if a.Repository != "" {
				cond += " (" + a.Repository + ")"
			}
			who := a.Partner
			if a.PartnerID == "" {
				who = "(this box)" // a backup set's own alert
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", who, cond, formatTime(a.Since), a.Message)
		}
		tw.Flush()
	}
	fmt.Fprintln(c.out)
	if len(l.Destinations) == 0 {
		fmt.Fprintln(c.out, "No alert destination is configured: alerts are only shown here and in bwf status.")
		fmt.Fprintln(c.out, "Set one with bwf settings --alert-webhook URL, or --alert-smtp-host and friends.")
		return nil
	}
	fmt.Fprintln(c.out, "Destinations:")
	if l.Dropped > 0 {
		fmt.Fprintf(c.out, "  %d notification(s) were dropped undelivered since bwfd started: the queue was full.\n", l.Dropped)
	}
	for _, d := range l.Destinations {
		fmt.Fprintf(c.out, "  %s %s\n", d.Kind, d.Target)
		if !d.LastOK.IsZero() {
			fmt.Fprintf(c.out, "    last delivered   %s\n", formatTime(d.LastOK))
		}
		if d.Pending > 0 {
			fmt.Fprintf(c.out, "    waiting          %d notification(s)\n", d.Pending)
		}
		if d.LastError != "" {
			fmt.Fprintf(c.out, "    last error       %s\n", d.LastError)
		}
	}
	return nil
}
