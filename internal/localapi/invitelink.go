package localapi

import (
	"net/url"
	"strings"
)

// The invite link and the ready-to-send message (contracts §34). Both
// `bwf invite` and the web page that shows a new invite use these, so the
// two say the same thing.

// InviteLinkHost and InviteLinkPath are where an invite link points: a
// static page of the project's website that reads the invite from the
// link's fragment, in the browser, and never sends it anywhere.
const (
	InviteLinkHost = "backupwithfriends.com"
	InviteLinkPath = "/i"
)

// InviteLink is the share link for an invite:
// https://backupwithfriends.com/i#<invite>. The invite is the fragment,
// which a browser never sends to the web server. The invite alphabet
// (bwf1:, a-z, 2-7, @, a host name, :port) is left as it is; only what a
// fragment may not hold, such as the brackets of an IPv6 host, is escaped.
func InviteLink(invite string) string {
	u := url.URL{Scheme: "https", Host: InviteLinkHost, Path: InviteLinkPath, Fragment: strings.TrimSpace(invite)}
	return u.String()
}

// InviteFromLink returns the invite of a link made by InviteLink (or the
// fragment of any URL, unescaped), and false when there is none.
func InviteFromLink(link string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Fragment == "" {
		return "", false
	}
	return u.Fragment, true
}

// InviteMessage is one short paragraph to send to the friend with an
// invite: what bwf is, the space this server offers, when the invite
// expires (expires is already formatted, with its time zone), the link,
// and the raw invite for a friend who already runs a server.
func InviteMessage(invite string, quotaBytes uint64, expires string) string {
	invite = strings.TrimSpace(invite)
	return "Would you back up with me? Backup With Friends (bwf) lets our home servers " +
		"keep an encrypted copy of each other's backups: neither of us can read the other's files. " +
		"My server offers you " + FormatQuota(quotaBytes) + " of space. " +
		"This invite works once and expires " + expires + ". " +
		"Open this link to see what it means and what to do: " + InviteLink(invite) + " " +
		"If you already run a bwf server, paste this invite into it (Friends, Accept an invite, or: bwf accept -): " +
		invite + " " +
		"Once we are paired, let's call each other and compare the six words our servers show."
}
