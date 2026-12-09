package tray

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// openBWF is "Open bwf" (contracts §26.8.5): a one-time sign-in link
// from the daemon, opened in the browser; without one, the plain address
// and a notice that says what the page asks. The link is held in this
// function only: it is never logged, put in a notice, the tooltip or an
// error.
func (a *App) openBWF(ctx context.Context) string { return a.openPage(ctx, "") }

// openPage is openBWF for a page of the web UI (contracts §28.2.5): next
// is "" for the default page, else a path that localapi.ValidLinkNext
// accepts. Before an admin password exists the link is a setup link: the
// browser asks only for a new password.
func (a *App) openPage(ctx context.Context, next string) string {
	cx, cancel := context.WithTimeout(ctx, webTimeout)
	link, err := a.api.WebSignInLinkTo(cx, next)
	cancel()
	if err == nil {
		if oerr := a.open(link.URL); oerr != nil {
			return "Could not open a browser: " + oerr.Error()
		}
		if link.Setup {
			return "Choose a password for bwf in your browser."
		}
		return "Opening bwf in your browser."
	}
	var ae *localapi.APIError
	if !errors.As(err, &ae) {
		return "bwfd does not answer"
	}
	var notice string
	switch {
	case ae.Code == localapi.CodeWebOff:
		return `bwf's web pages are off: bwf settings --web-listen ""`
	case ae.Code == localapi.CodeWebSetupNeeded:
		notice = "Finish setting up bwf in your browser: it asks for the setup token (bwf web token)."
	case ae.Code == localapi.CodeWebNotLocal:
		notice = "Sign in with your password."
	case ae.Status == http.StatusNotFound && ae.Code == localapi.CodeUnknownAPI:
		notice = "Sign in with your password (bwfd is an older version)."
	default:
		return "Could not open bwf: " + ae.Error()
	}
	cx, cancel = context.WithTimeout(ctx, webTimeout)
	ws, err := a.api.Web(cx)
	cancel()
	if err != nil {
		return failed(err, "Could not open bwf: ")
	}
	if ae.Code == localapi.CodeWebNotLocal && !ws.PasswordSet {
		// No link for a UI off loopback, and no password yet either.
		notice = "Finish setting up bwf in your browser: it asks for the setup token (bwf web token)."
	}
	addr := localapi.WebPlainAddress(ws)
	if addr == "" {
		return "Could not open bwf: the web UI is not listening now"
	}
	if oerr := a.open(addr + strings.TrimPrefix(next, "/")); oerr != nil {
		return "Could not open a browser: " + oerr.Error()
	}
	return notice
}
