package tray

import (
	"context"
	"errors"
	"net/http"

	"github.com/bwf/bwf/internal/localapi"
)

// openBWF is "Open bwf" (contracts §26.8.5): a one-time sign-in link
// from the daemon, opened in the browser; without one, the plain address
// and a notice that says what the page asks. The link is held in this
// function only: it is never logged, put in a notice, the tooltip or an
// error.
func (a *App) openBWF(ctx context.Context) string {
	cx, cancel := context.WithTimeout(ctx, webTimeout)
	link, err := a.api.WebSignInLink(cx)
	cancel()
	if err == nil {
		if oerr := a.open(link.URL); oerr != nil {
			return "Could not open a browser: " + oerr.Error()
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
	addr := localapi.WebPlainAddress(ws)
	if addr == "" {
		return "Could not open bwf: the web UI is not listening now"
	}
	if oerr := a.open(addr); oerr != nil {
		return "Could not open a browser: " + oerr.Error()
	}
	return notice
}
