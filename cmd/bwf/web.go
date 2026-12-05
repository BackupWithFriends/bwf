package main

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/bwf/bwf/internal/localapi"
)

// ---- web (contracts §20.11): the web UI's status, the setup token, the
// admin password and its sessions. bwf talks to /v1/web over the socket;
// it does not import the web UI.

func (c *cli) web(g globals, args []string) error {
	sub := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := c.newFlagSet("web "+sub, &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	switch sub {
	case "status", "token", "password", "logout-all":
	default:
		return usagef("unknown web command %q; use status, token, password or logout-all", sub)
	}
	if len(pos) > 0 {
		if sub == "password" {
			// Never from argv: it would show in the process list and the
			// shell history.
			return usagef("bwf web password reads the new password from standard input, not from the command line")
		}
		return usagef("web %s takes no arguments", sub)
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	switch sub {
	case "token":
		tok, err := c.api.WebSetupToken(cx)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, tok)
		return nil
	case "password":
		fmt.Fprintln(c.errw, "New web UI admin password (at least 12 characters), then Enter.")
		fmt.Fprintln(c.errw, "The input is shown as typed; you can also pipe it in: ... | bwf web password")
		pw, err := readSecretLine(bufio.NewReader(c.stdin))
		if err != nil {
			return fmt.Errorf("reading the password from standard input: %w", err)
		}
		ws, err := c.api.WebSetPassword(cx, pw)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, ws)
		}
		fmt.Fprintln(c.out, "Admin password set. Every web session was signed out.")
		return nil
	case "logout-all":
		n, err := c.api.WebLogoutAll(cx)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(c.out, localapi.WebLogoutAllAnswer{SignedOut: n})
		}
		fmt.Fprintf(c.out, "Signed out %d web session(s).\n", n)
		return nil
	}
	ws, err := c.api.Web(cx)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, ws)
	}
	c.printWeb(ws)
	return nil
}

// printWeb prints GET /v1/web for people.
func (c *cli) printWeb(ws localapi.WebStatus) {
	w := c.out
	state := "on"
	if !ws.Enabled {
		state = "off"
	}
	fmt.Fprintf(w, "web UI           %s\n", state)
	fmt.Fprintf(w, "listen           %s (%s)\n", ws.Listen, ws.ListenSource)
	if len(ws.Addresses) > 0 {
		fmt.Fprintf(w, "listening on     %s\n", strings.Join(ws.Addresses, ", "))
	}
	for i, u := range ws.URLs {
		label := ""
		if i == 0 {
			label = "open"
		}
		fmt.Fprintf(w, "%-16s %s\n", label, u)
	}
	if ws.CertSHA256 != "" {
		who := "your own"
		if ws.CertSelfSigned {
			who = "made by bwf"
		}
		fmt.Fprintf(w, "certificate      %s, valid until %s\n", who, formatTime(ws.CertNotAfter))
		fmt.Fprintf(w, "fingerprint      %s\n", ws.CertSHA256)
		fmt.Fprintln(w, "                 (check that your browser shows the same SHA-256 fingerprint)")
	}
	if ws.PasswordSet {
		fmt.Fprintln(w, "admin password   set")
	} else {
		fmt.Fprintln(w, "admin password   not yet: run bwf web token and open one of the URLs")
	}
	done := "no"
	if ws.SetupComplete {
		done = "yes"
	}
	fmt.Fprintf(w, "setup complete   %s\n", done)
	fmt.Fprintf(w, "sessions         %d\n", ws.Sessions)
	if len(ws.AllowedHosts) > 0 {
		fmt.Fprintf(w, "answers to       %s and any IP address\n", strings.Join(ws.AllowedHosts, ", "))
	}
	if ws.Error != "" {
		fmt.Fprintf(w, "problem          %s\n", ws.Error)
	}
}
