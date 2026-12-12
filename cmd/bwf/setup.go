package main

import (
	"bufio"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// bwf setup: the first-run wizard of the web UI (internal/web
// pages_welcome.go) as a terminal interview, for a person who works over
// SSH. It asks the same four questions and makes the same local API
// calls as the individual commands (settings, set create, recovery,
// invite, accept); it has no behaviour of its own. Every step can be
// skipped, and running it again shows what is done.
//
// It is for people: agents and scripts use the individual commands.

// setupNoTerminal is what bwf setup says without a terminal.
const setupNoTerminal = "bwf setup asks questions, so it needs a terminal. " +
	"Without one use the individual commands: bwf settings --display-name NAME, " +
	"bwf set create, bwf recovery show and bwf recovery confirm, bwf invite and bwf accept " +
	"(see bwf help)"

// setupIn is one setup run's input: one buffered reader over standard
// input for every question. At the end of input every later question is
// skipped.
type setupIn struct {
	c   *cli
	in  *bufio.Reader
	eof bool
}

// ask prints prompt and returns the trimmed answer; at the end of input
// it returns "" and sets eof.
func (s *setupIn) ask(prompt string) string {
	if s.eof {
		return ""
	}
	fmt.Fprint(s.c.out, prompt)
	line, err := s.in.ReadString('\n')
	if err != nil {
		s.eof = true
		if strings.TrimSpace(line) == "" {
			fmt.Fprintln(s.c.out)
			return ""
		}
	}
	return strings.TrimSpace(line)
}

// yes asks a yes or no question; def is the answer of Enter and of the
// end of input is always no.
func (s *setupIn) yes(prompt string, def bool) bool {
	hint := " [y/N]: "
	if def {
		hint = " [Y/n]: "
	}
	for {
		a := strings.ToLower(s.ask(prompt + hint))
		switch {
		case s.eof && a == "":
			return false
		case a == "":
			return def
		case a == "y" || a == "yes":
			return true
		case a == "n" || a == "no":
			return false
		}
		fmt.Fprintln(s.c.out, "Please answer y or n.")
	}
}

func (c *cli) setup(g globals, args []string) error {
	fs := c.newFlagSet("setup", &g)
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("setup takes no arguments")
	}
	if !stdinIsTerminal(c.stdin) || !stdoutIsTerminal(c.out) {
		return errors.New(setupNoTerminal)
	}
	if err := c.connect(g); err != nil {
		return err
	}
	st, err := c.setupStatus()
	if err != nil {
		return err
	}
	if st.Role == "device" {
		return errors.New("bwf setup is for a server; this computer is a client. Connect it to your server with: bwf connect CODE")
	}
	s := &setupIn{c: c, in: bufio.NewReader(c.stdin)}
	if st.RoleChoice {
		client, err := c.setupRole(s)
		if err != nil || client {
			return err
		}
	}
	fmt.Fprintln(c.out, "Setting up this server. Press Enter at any question to skip it; run bwf setup again to come back.")
	c.setupSummary(st)

	steps := []func(*setupIn, globals) error{c.setupName, c.setupFolders, c.setupSheet, c.setupFriend}
	for _, step := range steps {
		fmt.Fprintln(c.out)
		if err := step(s, g); err != nil {
			fmt.Fprintf(c.out, "That step stopped: %s\n", explain(err))
		}
		if s.eof {
			break
		}
	}
	fmt.Fprintln(c.out)
	if st, err = c.setupStatus(); err != nil {
		return err
	}
	c.setupSummary(st)
	fmt.Fprintln(c.out, "\nThe rest is in the web page: bwf web open")
	return nil
}

// setupRole asks a new system install whether this computer is a
// server or a client (contracts §35.7), as the web wizard's first step
// does, and makes it a client when asked (bwf service role client). It
// reports whether it did; Enter and the end of input keep the server.
func (c *cli) setupRole(s *setupIn) (client bool, err error) {
	fmt.Fprintln(c.out, "bwf is installed for all the accounts of this computer. Is this computer:")
	fmt.Fprintln(c.out, "  1. a server: it keeps backups, your friends' and those of your other computers")
	fmt.Fprintln(c.out, "  2. a client: it backs up its accounts' folders to a server you already have")
	for {
		a := s.ask("Answer 1 or 2 [1]: ")
		switch strings.ToLower(a) {
		case "", "1", "server":
			fmt.Fprintln(c.out)
			return false, nil
		case "2", "client":
			cx, cancel := ctx()
			defer cancel()
			if _, err := c.api.SetRole(cx, "device"); err != nil {
				return false, err
			}
			fmt.Fprintln(c.out, "This computer is now a client: bwfd is starting again as one.")
			fmt.Fprintln(c.out, `In a few seconds, connect it to your server: on the server's web page open Clients and "Add a client" (or run bwf client add NAME there) for a code, then run bwf connect CODE here.`)
			return true, nil
		}
		fmt.Fprintln(c.out, "Please answer 1 or 2.")
	}
}

func (c *cli) setupStatus() (localapi.Status, error) {
	cx, cancel := ctx()
	defer cancel()
	return c.api.Status(cx)
}

// setupSummary prints the four steps and whether each is done, from the
// server's state (the same rules as the web wizard's steps).
func (c *cli) setupSummary(st localapi.Status) {
	mark := func(done bool, text string) {
		box := "[ ]"
		if done {
			box = "[x]"
		}
		fmt.Fprintf(c.out, "  %s %s\n", box, text)
	}
	name := strings.TrimSpace(st.Box.DisplayName)
	text := "1. Name this server"
	if name != "" {
		text += ": " + name
	}
	mark(name != "", text)
	text = "2. Choose folders to back up"
	if len(st.Sets) > 0 {
		text += ": " + strconv.Itoa(len(st.Sets)) + " backup set" + plural(len(st.Sets))
	}
	mark(len(st.Sets) > 0 || st.Recovery.Initialized, text)
	mark(st.Recovery.Confirmed, "3. Save and confirm the recovery sheet")
	text = "4. Invite a friend, or accept a friend's invite"
	if n := len(st.Partners); n > 0 {
		text += ": " + strconv.Itoa(n) + " friend" + plural(n)
	}
	mark(len(st.Partners) > 0, text)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// ---- step 1: the name

func (c *cli) setupName(s *setupIn, _ globals) error {
	cx, cancel := ctx()
	set, err := c.api.Settings(cx)
	cancel()
	if err != nil {
		return err
	}
	cur := deref(set.DisplayName)
	fmt.Fprintln(c.out, "Step 1 of 4: the name of this server (your friends see it).")
	var name string
	if cur != "" {
		fmt.Fprintf(c.out, "It is called %q.\n", cur)
		name = s.ask("Type a new name, or Enter to keep it: ")
	} else {
		name = s.ask("Name (for example Alex's NAS), or Enter to skip: ")
	}
	if name == "" || name == cur {
		return nil
	}
	cx, cancel = ctx()
	defer cancel()
	if _, err := c.api.UpdateSettings(cx, localapi.Settings{DisplayName: &name}); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "This server is now called %q.\n", name)
	return nil
}

// ---- step 2: the folders

func (c *cli) setupFolders(s *setupIn, g globals) error {
	st, err := c.setupStatus()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Step 2 of 4: what to back up.")
	have := len(st.Sets) > 0
	switch {
	case have:
		fmt.Fprintf(c.out, "This server has %d backup set%s (bwf set list).\n", len(st.Sets), plural(len(st.Sets)))
		if !s.yes("Add another backup set?", false) {
			return nil
		}
	case st.Recovery.Initialized:
		fmt.Fprintln(c.out, "A household key exists and no backup set yet (this server stores friends' backups only).")
		if !s.yes("Make a backup set now?", false) {
			return nil
		}
	default:
		fmt.Fprintln(c.out, "Lost a server and recovering? Skip this and run: bwf recovery import")
	}

	cx, cancel := ctx()
	pl, err := c.api.Presets(cx)
	cancel()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Choose what to back up:")
	var found []localapi.FolderPreset
	for _, name := range localapi.PresetNames {
		if p, ok := pl.Preset(name); ok {
			found = append(found, p)
			where := "no folder found here"
			if len(p.Sources) > 0 {
				where = strings.Join(p.Sources, ", ")
			}
			fmt.Fprintf(c.out, "  %d. %s: %s\n", len(found), p.Name, where)
		}
	}
	own := len(found) + 1
	fmt.Fprintf(c.out, "  %d. Folders I type\n", own)
	only := own + 1
	if !st.Recovery.Initialized {
		fmt.Fprintf(c.out, "  %d. Nothing: I only store a friend's backups\n", only)
	}
	ans := s.ask("Number, or Enter to skip: ")
	n, _ := strconv.Atoi(ans)
	var args []string
	label := ""
	switch {
	case ans == "":
		return nil
	case n >= 1 && n <= len(found):
		p := found[n-1]
		if len(p.Sources) == 0 {
			fmt.Fprintf(c.out, "No %s folder was found on this server; choose \"Folders I type\" instead.\n", strings.ToLower(p.Name))
			return nil
		}
		label, args = p.Name, []string{"--preset", p.ID}
		if p.Note != "" {
			fmt.Fprintln(c.out, p.Note)
		}
	case n == own:
		list := s.ask("Folders, separated by commas (for example /srv/photos,/srv/docs): ")
		for _, f := range strings.Split(list, ",") {
			if f = strings.TrimSpace(f); f != "" {
				args = append(args, "--source", f)
			}
		}
		if len(args) == 0 {
			return nil
		}
		label = "Home"
	case n == only && !st.Recovery.Initialized:
		cx, cancel := ctx()
		defer cancel()
		if _, err := c.api.RecoveryInit(cx); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "A household key was created. Step 3 shows its recovery sheet.")
		return nil
	default:
		fmt.Fprintln(c.out, "That is not one of the numbers; skipped.")
		return nil
	}

	if l := s.ask("Name of this backup set [" + label + "]: "); l != "" {
		label = l
	}
	fmt.Fprintln(c.out, "How long to keep old versions:")
	for i, k := range localapi.KeepPresets {
		fmt.Fprintf(c.out, "  %d. %s: %s\n", i+1, k.Name, k.Text)
	}
	keep := localapi.KeepStandard
	if a, _ := strconv.Atoi(s.ask("Number [1]: ")); a >= 1 && a <= len(localapi.KeepPresets) {
		keep = localapi.KeepPresets[a-1].ID
	}

	// Where the backups go: with one friend that friend is the answer of
	// Enter (contracts §26.2.2); none, or nobody to ask, is this server
	// only. The same question as set create's.
	dest := []string{"--home-only"}
	all, ids := c.askFriends(s.in, "this set's backups", false, true)
	switch {
	case all:
		dest = []string{"--all-friends"}
	case len(ids) > 0:
		dest = nil
		for _, id := range ids {
			dest = append(dest, "--to", id)
		}
	}

	args = append([]string{"--label", label, "--keep", keep}, append(args, dest...)...)
	if err := c.setCreate(g, args); err != nil {
		return err
	}
	// The first backup starts now, as in the web wizard; a failure shows
	// on the set and must not stop the interview.
	cx, cancel = ctx()
	defer cancel()
	if _, err := c.api.RunSet(cx, label); err != nil {
		fmt.Fprintf(c.out, "The first backup did not start (%s); start it with: bwf set run %s\n", explain(err), strconv.Quote(label))
	} else {
		fmt.Fprintln(c.out, "The first backup has started (bwf set list shows it).")
	}
	return nil
}

// ---- step 3: the recovery sheet

func (c *cli) setupSheet(s *setupIn, _ globals) error {
	st, err := c.setupStatus()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Step 3 of 4: the recovery sheet.")
	switch {
	case !st.Recovery.Initialized:
		fmt.Fprintln(c.out, "There is no household key yet: the first backup set makes one. Run bwf setup again then.")
		return nil
	case st.Recovery.Confirmed:
		fmt.Fprintln(c.out, "You saved and confirmed it.")
		return nil
	}
	fmt.Fprintln(c.out, "Without this sheet nobody can read your backups if this server is lost.")
	if !s.yes("Show it now?", true) {
		fmt.Fprintln(c.out, "Skipped. Later: bwf recovery show, then bwf recovery confirm.")
		return nil
	}
	cx, cancel := ctx()
	sh, err := c.api.RecoverySheet(cx)
	cancel()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out)
	fmt.Fprint(c.out, sh.Text)
	fmt.Fprintln(c.out, "\nSave it now: print it, or keep it in a password manager, somewhere other than this server.")
	if !s.yes("Saved it, and ready to check the words?", true) {
		fmt.Fprintln(c.out, "Skipped. Later: bwf recovery confirm.")
		return nil
	}
	for {
		ok, err := c.setupConfirm(s)
		if err != nil {
			return err
		}
		if ok || s.eof {
			return nil
		}
		if !s.yes("Try again with new words?", true) {
			fmt.Fprintln(c.out, "Skipped. Later: bwf recovery confirm.")
			return nil
		}
	}
}

// setupConfirm asks the four words of one challenge, the web page's
// confirmation (POST /v1/recovery/challenge and /confirm); true when the
// sheet is confirmed.
func (c *cli) setupConfirm(s *setupIn) (bool, error) {
	cx, cancel := ctx()
	ch, err := c.api.RecoveryChallenge(cx)
	cancel()
	if err != nil {
		return false, err
	}
	fmt.Fprintln(c.out, "Type these words from your recovery sheet (the first 4 letters are enough):")
	words := make([]string, 0, len(ch.Positions))
	for _, p := range ch.Positions {
		row, col := sheetPlace(p)
		w := s.ask(fmt.Sprintf("Word %d (row %d, word %d): ", p, row, col))
		if s.eof {
			return false, nil
		}
		words = append(words, w)
	}
	cx, cancel = ctx()
	defer cancel()
	res, err := c.api.RecoveryConfirm(cx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: words})
	if err != nil {
		return false, err
	}
	if res.Confirmed {
		fmt.Fprintln(c.out, "Confirmed.")
		return true, nil
	}
	pos := make([]string, len(res.Wrong))
	for i, p := range res.Wrong {
		row, col := sheetPlace(p)
		pos[i] = fmt.Sprintf("word %d (row %d, word %d)", p, row, col)
	}
	fmt.Fprintln(c.out, "Not confirmed: wrong "+strings.Join(pos, ", ")+".")
	return false, nil
}

// ---- step 4: a friend

func (c *cli) setupFriend(s *setupIn, g globals) error {
	st, err := c.setupStatus()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Step 4 of 4: a friend who keeps a copy of your backups (and you of theirs).")
	if n := len(st.Partners); n > 0 {
		names := make([]string, n)
		for i, p := range st.Partners {
			names[i] = p.Name
		}
		fmt.Fprintf(c.out, "Your friends: %s.\n", strings.Join(names, ", "))
		if !s.yes("Add another friend?", false) {
			return nil
		}
	}
	if ready := st.Recovery.Confirmed; !ready {
		fmt.Fprintln(c.out, "Note: your recovery sheet is not confirmed yet (step 3).")
	}
	fmt.Fprintln(c.out, "  1. Invite a friend (you make an invite and send it to them)")
	fmt.Fprintln(c.out, "  2. Accept an invite my friend sent me")
	switch s.ask("Number, or Enter to skip: ") {
	case "1":
		q := c.askQuotaIn(s.in)
		if q == "" {
			return nil
		}
		wait := s.yes("Wait here until your friend accepts?", false)
		args := []string{"--quota", q}
		if wait {
			args = append(args, "--wait")
		}
		return c.invite(g, args)
	case "2":
		inv := s.ask("Paste the invite: ")
		if inv == "" {
			return nil
		}
		q := c.askQuotaIn(s.in)
		if q == "" {
			return nil
		}
		return c.accept(g, []string{inv, "--quota", q})
	case "":
		return nil
	}
	fmt.Fprintln(c.out, "That is not one of the numbers; skipped.")
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
