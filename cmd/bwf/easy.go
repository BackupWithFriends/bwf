package main

import (
	"bufio"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Easier configuration on the command line (contracts §32.4): presets of
// what to back up and how long to keep, the size of the folders before a
// set is made, the space to ask a friend for, and the free space when
// offering some.

// addEasyFlags registers --preset and --keep on set create and set edit.
func (f *setFlags) addEasyFlags() {
	f.preset = f.fs.String("preset", "", "what to back up: "+strings.Join(localapi.PresetNames, ", ")+" (the folders of that kind on this server, with their exclusions)")
	f.keep = f.fs.String("keep", "", "how long to keep: standard (7 daily, 4 weekly, 12 monthly, 3 yearly) or lean (7 daily, 4 weekly, 3 monthly); --keep-* flags change single numbers")
}

func (f *setFlags) given(name string) bool {
	found := false
	f.fs.Visit(func(fl *flag.Flag) { found = found || fl.Name == name })
	return found
}

// hasPreset reports whether --preset was given.
func (f *setFlags) hasPreset() bool { return f.preset != nil && f.given("preset") }

// applyKeep fills the retention of --keep; --keep-* numbers given too
// override single numbers.
func (f *setFlags) applyKeep(req *localapi.SetRequest) error {
	if f.keep == nil || !f.given("keep") {
		return nil
	}
	ret, ok := localapi.KeepPresetRetention(*f.keep)
	if !ok {
		return usagef("--keep: use standard or lean (or the --keep-daily, --keep-weekly, --keep-monthly and --keep-yearly numbers)")
	}
	if req.Retention == nil {
		req.Retention = &localapi.SetRetentionRequest{}
	}
	r := req.Retention
	for _, k := range []struct {
		dst **int
		v   int
	}{{&r.KeepDaily, ret.KeepDaily}, {&r.KeepWeekly, ret.KeepWeekly}, {&r.KeepMonthly, ret.KeepMonthly}, {&r.KeepYearly, ret.KeepYearly}} {
		if *k.dst == nil {
			*k.dst = ptrTo(k.v)
		}
	}
	return nil
}

// applyPreset fills the folders and exclusions of --preset, as bwfd finds
// them on this computer; --source and --exclude given too are added. It
// prints what it chose unless asJSON.
func (c *cli) applyPreset(f *setFlags, req *localapi.SetRequest) error {
	if !f.hasPreset() {
		return nil
	}
	name := strings.ToLower(strings.TrimSpace(*f.preset))
	if !slices.Contains(localapi.PresetNames, name) {
		return usagef("--preset: use one of %s", strings.Join(localapi.PresetNames, ", "))
	}
	cx, cancel := ctx()
	l, err := c.api.Presets(cx)
	cancel()
	if err != nil {
		return err
	}
	p, ok := l.Preset(name)
	if !ok {
		return fmt.Errorf("this bwfd does not know the preset %s", name)
	}
	if len(p.Sources) == 0 && (req.Sources == nil || len(*req.Sources) == 0) {
		return fmt.Errorf("no %s folder was found on this computer; choose the folders with --source FOLDER", strings.ToLower(p.Name))
	}
	sources := slices.Clone(p.Sources)
	if req.Sources != nil {
		for _, s := range *req.Sources {
			if !slices.Contains(sources, s) {
				sources = append(sources, s)
			}
		}
	}
	excludes := slices.Clone(p.Excludes)
	if req.Excludes != nil {
		for _, x := range *req.Excludes {
			if !slices.Contains(excludes, x) {
				excludes = append(excludes, x)
			}
		}
	}
	req.Sources, req.Excludes = &sources, &excludes
	if !*f.asJSON {
		fmt.Fprintf(c.out, "%s: %s", p.Name, strings.Join(sources, ", "))
		if len(excludes) > 0 {
			fmt.Fprintf(c.out, " (leaving out %s)", strings.Join(excludes, ", "))
		}
		fmt.Fprintln(c.out, ".")
		if p.Note != "" {
			fmt.Fprintln(c.out, p.Note)
		}
	}
	return nil
}

// sizeWait is how long set create waits at a terminal for the folders'
// size, and sizePoll how often it asks.
var (
	sizeWait = 10 * time.Second
	sizePoll = 500 * time.Millisecond
)

// printSourceSizes prints the size of sources and an estimate of the
// first backup, at a terminal only (not with --json): "Folders: about 84
// GB in 31,000 files." It waits up to sizeWait for the count; a count
// still running is said to be one.
func (c *cli) printSourceSizes(sources []string, asJSON bool) {
	if asJSON || len(sources) == 0 || len(sources) > localapi.MaxSizePaths || !stdinIsTerminal(c.stdin) || !stdoutIsTerminal(c.out) {
		return
	}
	deadline := time.Now().Add(sizeWait)
	var rep localapi.SizeReport
	for {
		cx, cancel := ctx()
		r, err := c.api.Sizes(cx, sources)
		cancel()
		if err != nil {
			return // an older bwfd: say nothing
		}
		rep = r
		if rep.Total.State != localapi.SizeCounting || time.Now().After(deadline) {
			break
		}
		time.Sleep(sizePoll)
	}
	text := localapi.SizeText(rep.Total)
	if text == "" {
		return
	}
	if rep.Total.State == localapi.SizeCounting {
		text = "still counting, " + localapi.FormatQuota(rep.Total.Bytes) + " in " + localapi.FormatCount(rep.Total.Files) + " files so far"
	}
	fmt.Fprintf(c.out, "Folders: %s.\n", text)
	if rep.FirstBackupS > 0 {
		fmt.Fprintf(c.out, "The first backup may take %s (from the speed of an earlier backup here).\n", localapi.DurationText(rep.FirstBackupS))
	}
}

// spaceAtTerminal reads GET /v1/space for the invite and accept lines; ok
// false when not at a terminal, with --json, or with an older bwfd.
func (c *cli) spaceAtTerminal(asJSON bool) (localapi.Space, bool) {
	if asJSON || !stdoutIsTerminal(c.out) {
		return localapi.Space{}, false
	}
	cx, cancel := ctx()
	defer cancel()
	sp, err := c.api.Space(cx)
	return sp, err == nil
}

// printFreeSpace prints the free space on this server, and a warning when
// quota is more.
func (c *cli) printFreeSpace(sp localapi.Space, quota uint64) {
	if sp.FreeError != "" || sp.TotalBytes == 0 {
		return
	}
	fmt.Fprintf(c.out, "Free on this server now: %s.\n", localapi.FormatQuota(sp.FreeBytes))
	if quota > sp.FreeBytes {
		fmt.Fprintf(c.errw, "warning: you offer %s, more than the %s free on this server; add space before your friend needs it, or offer less.\n",
			localapi.FormatQuota(quota), localapi.FormatQuota(sp.FreeBytes))
	}
}

// printQuotaSuggestion prints the space to ask a friend for.
func (c *cli) printQuotaSuggestion(sp localapi.Space) {
	if sp.SuggestBytes == 0 {
		return
	}
	about := "about"
	if sp.Counting {
		about = "at least"
	}
	fmt.Fprintf(c.out, "Your backups on this server take %s %s. With room to grow, ask your friend to offer you about %s.\n",
		about, localapi.FormatQuota(sp.BackupsBytes), localapi.FormatQuota(sp.SuggestBytes))
}

// askQuota asks, at a terminal and without --json, for the space to offer
// a friend, with the suggested space as the answer to Enter. It returns ""
// when it cannot ask (or there is no suggestion and the answer is empty).
func (c *cli) askQuota(g globals, asJSON bool) (string, error) {
	if asJSON || !stdinIsTerminal(c.stdin) {
		return "", nil
	}
	if err := c.connect(g); err != nil {
		return "", err
	}
	return c.askQuotaIn(bufio.NewReader(c.stdin)), nil
}

// askQuotaIn is askQuota's question, read from in (bwf setup shares one
// reader across its questions); the connection is already made. It
// returns "" at the end of input with nothing to take.
func (c *cli) askQuotaIn(in *bufio.Reader) string {
	cx, cancel := ctx()
	sp, err := c.api.Space(cx)
	cancel()
	def := ""
	if err == nil {
		c.printQuotaSuggestion(sp)
		if sp.SuggestBytes > 0 {
			def = localapi.QuotaField(sp.SuggestBytes)
		}
	}
	for {
		if def != "" {
			fmt.Fprintf(c.out, "Space you offer your friend on this server [%s]: ", def)
		} else {
			fmt.Fprint(c.out, "Space you offer your friend on this server (for example 500G): ")
		}
		line, rerr := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			if rerr != nil || def != "" {
				return def
			}
			continue
		}
		if _, err := localapi.ParseQuota(line); err != nil {
			fmt.Fprintf(c.out, "%v\n", err)
			if rerr != nil {
				return ""
			}
			continue
		}
		return line
	}
}
