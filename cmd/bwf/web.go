package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"

	"github.com/backupwithfriends/bwf/internal/browser"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// openBrowser opens an address in the default browser; a test replaces
// it so that no real browser starts.
var openBrowser = browser.Open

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
	var acme *acmeFlags
	if sub == "acme" {
		acme = addACMEFlags(fs)
	}
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	switch sub {
	case "status", "token", "password", "logout-all":
	case "acme":
		return c.webACME(g, fs, acme, pos, *asJSON)
	case "open":
		if len(pos) > 1 || *asJSON {
			return usagef("usage: bwf web open [PAGE]")
		}
		page := ""
		if len(pos) == 1 {
			page = pos[0]
			if page == "" || !localapi.ValidLinkNext(page) {
				return usagef("PAGE must be a page of bwf's web UI, such as /snapshots")
			}
		}
		return c.webOpen(g, page)
	default:
		return usagef("unknown web command %q; use status, open, token, password, logout-all or acme", sub)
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
	fmt.Fprintf(w, "listen           %s (%s)\n", ws.Listen, sourceWord(ws.ListenSource))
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
	if ws.Scheme == "http" {
		// A device's pages on loopback (contracts §25.1).
		fmt.Fprintln(w, "connection       plain HTTP, on this computer only (no certificate)")
	}
	if ws.AllowRemote {
		fmt.Fprintln(w, "warning          reachable from the network (bwfd --web-allow-remote)")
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
	c.printACME(ws.ACME)
}

// ---- web acme (contracts §21.12.5): the Let's Encrypt setting.

// acmeFlags are the flags of bwf web acme.
type acmeFlags struct {
	email, challenge, directory *string
	acceptTerms                 *bool
}

func addACMEFlags(fs *flag.FlagSet) *acmeFlags {
	return &acmeFlags{
		email:       fs.String("email", "", "contact address given to Let's Encrypt (optional; \"\" clears)"),
		challenge:   fs.String("challenge", "", "tls-alpn-01 (public port 443 forwarded to the web UI's port; the default) or http-01 (public port 80)"),
		directory:   fs.String("directory", "", "ACME directory URL (default: Let's Encrypt's production service; \"\" restores it)"),
		acceptTerms: fs.Bool("accept-terms", false, "accept the certificate authority's subscriber agreement (https://letsencrypt.org/repository/)"),
	}
}

// webACME is bwf web acme [NAME|off]: without an argument it prints the
// Let's Encrypt state; with one it changes the setting (only the flags
// given change their fields).
func (c *cli) webACME(g globals, fs *flag.FlagSet, f *acmeFlags, pos []string, asJSON bool) error {
	if len(pos) > 1 {
		return usagef("web acme takes one name, or off")
	}
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if len(pos) == 0 && (set["email"] || set["challenge"] || set["directory"] || set["accept-terms"]) {
		return usagef("web acme: give the name (or off) with the flags, e.g. bwf web acme backup.example.org --accept-terms")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	if len(pos) == 1 {
		req := localapi.ACMESettings{}
		name := pos[0]
		if name == "off" {
			name = ""
		}
		req.Domain = &name
		if name != "" {
			if set["email"] {
				req.Email = f.email
			}
			if set["challenge"] {
				req.Challenge = f.challenge
			}
			if set["directory"] {
				req.DirectoryURL = f.directory
			}
			if *f.acceptTerms {
				req.AcceptTerms = f.acceptTerms
			}
		}
		st, err := c.api.SetACME(cx, req)
		if err != nil {
			return err
		}
		if st.Web != nil && st.Web.ACME != nil && len(st.Web.ACME.Overridden) > 0 {
			fmt.Fprintf(c.errw, "Note: a bwfd flag or variable sets %s for this run; the stored setting applies once it is removed.\n",
				strings.Join(st.Web.ACME.Overridden, ", "))
		}
	}
	ws, err := c.api.Web(cx)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(c.out, ws.ACME)
	}
	if ws.ACME == nil {
		fmt.Fprintln(c.out, "Let's Encrypt    off (the web UI uses its self-signed certificate)")
		return nil
	}
	c.printACME(ws.ACME)
	if len(pos) == 1 && ws.ACME.Domain != "" && ws.ACME.State != localapi.ACMEStateRestartNeeded {
		fmt.Fprintln(c.out, "The web UI asks Let's Encrypt for a certificate now; check with: bwf web acme")
	}
	return nil
}

// printACME prints the Let's Encrypt block of bwf web.
func (c *cli) printACME(a *localapi.ACMEStatus) {
	if a == nil {
		return
	}
	w := c.out
	if a.Domain == "" {
		fmt.Fprintln(w, "Let's Encrypt    off; restart bwfd to stop renewing the old certificate")
		return
	}
	fmt.Fprintf(w, "Let's Encrypt    %s (challenge %s)\n", a.Domain, a.Challenge)
	if a.Directory != localapi.LetsEncryptDirectory {
		fmt.Fprintf(w, "  authority      %s\n", a.Directory)
	}
	switch a.State {
	case localapi.ACMEStateOK:
		fmt.Fprintf(w, "  certificate    from %s, valid until %s\n", a.CertIssuer, formatTime(a.CertNotAfter))
		fmt.Fprintf(w, "  fingerprint    %s\n", a.CertSHA256)
	case localapi.ACMEStateFailed:
		fmt.Fprintf(w, "  problem        %s\n", a.Error)
		fmt.Fprintln(w, "                 (the web UI uses its self-signed certificate meanwhile)")
		if !a.NextAttemptAt.IsZero() {
			fmt.Fprintf(w, "  next try       %s\n", formatTimeOr(a.NextAttemptAt, "not planned"))
		}
	case localapi.ACMEStateObtaining:
		fmt.Fprintln(w, "  state          asking Let's Encrypt for a certificate")
	case localapi.ACMEStateRestartNeeded:
		fmt.Fprintln(w, "  state          changed after a certificate was obtained: restart bwfd to use the new setting")
	default:
		fmt.Fprintln(w, "  state          starting")
	}
}

// webOpen is "bwf web open [PAGE]" (contracts §26.8.4, §28.2.5): a
// one-time link from the daemon, opened in the browser, that leads to
// PAGE ("" for the default page). Before an admin password exists it is a
// setup link: the page asks only for a new password. The link is never
// printed. Without a link (a UI that is not on loopback, an older bwfd)
// it opens the plain address and says why.
func (c *cli) webOpen(g globals, page string) error {
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	link, err := c.api.WebSignInLinkTo(cx, page)
	if err == nil {
		if oerr := openBrowser(link.URL); oerr != nil {
			return c.couldNotOpen(oerr, link.Setup, page)
		}
		if link.Setup {
			fmt.Fprintln(c.out, "Opened bwf in your browser: choose a password there (the link works once, for 60 seconds).")
		} else {
			fmt.Fprintln(c.out, "Opened bwf in your browser (the sign-in link works once, for 60 seconds).")
		}
		return nil
	}
	var why string
	var ae *localapi.APIError
	switch {
	case !errors.As(err, &ae):
		return err
	case ae.Code == localapi.CodeWebSetupNeeded:
		why = "bwf has no admin password yet: the page asks for the setup token (bwf web token)."
	case ae.Code == localapi.CodeWebNotLocal:
		why = "Sign in with your password."
	case ae.Status == http.StatusNotFound && ae.Code == localapi.CodeUnknownAPI:
		why = "Sign in with your password (bwfd is an older version)."
	default:
		return err // web_off and others: the daemon's message, exit 1
	}
	ws, err := c.api.Web(cx)
	if err != nil {
		return err
	}
	setupNeeded := ae.Code == localapi.CodeWebSetupNeeded
	if ae.Code == localapi.CodeWebNotLocal && !ws.PasswordSet {
		// No link for a UI off loopback, and no password yet either.
		setupNeeded = true
		why = "bwf has no admin password yet: the page asks for the setup token (bwf web token)."
	}
	addr := localapi.WebPlainAddress(ws)
	if addr == "" {
		return errors.New("the web UI is not listening now")
	}
	addr += strings.TrimPrefix(page, "/")
	if oerr := openBrowser(addr); oerr != nil {
		if setupNeeded {
			return fmt.Errorf("Could not open a browser (%v). Open %s and enter the setup token (bwf web token).", oerr, addr)
		}
		return fmt.Errorf("Could not open a browser (%v). Open %s and sign in with your password.", oerr, addr)
	}
	fmt.Fprintf(c.out, "Opened %s in your browser. %s\n", addr, why)
	return nil
}

// couldNotOpen is the error when the browser cannot be opened for a
// link: the plain address (and the page) instead, never the link. For a
// setup link (no password yet) the page there asks for the setup token.
func (c *cli) couldNotOpen(oerr error, setup bool, page string) error {
	cx, cancel := ctx()
	defer cancel()
	addr := "the web UI"
	if ws, err := c.api.Web(cx); err == nil {
		if a := localapi.WebPlainAddress(ws); a != "" {
			addr = a + strings.TrimPrefix(page, "/")
		}
	}
	if setup {
		return fmt.Errorf("Could not open a browser (%v). Open %s and enter the setup token (bwf web token).", oerr, addr)
	}
	return fmt.Errorf("Could not open a browser (%v). Open %s and sign in with your password.", oerr, addr)
}
