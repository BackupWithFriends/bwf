package web

import (
	"net"
	"net/netip"
	"strings"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// Bring-your-own restic commands for the friend page (plan §12.1 item 4,
// contracts §20.10).
//
// They are built from locally generated values only: the repository URL
// (made by this box from its forwarder address) and the first 8 hex digits
// of the local pairing id. The partner's display name, which the partner
// chose, never goes into a command.

// Placeholders the user (and the e2e test) replaces.
const (
	byoDataPlaceholder    = "/path/to/data"
	byoRestorePlaceholder = "/path/to/restore"
)

// BYO are the command blocks shown on the friend page.
type BYO struct {
	Env, Init, Backup, Restore, Cron string
	// RestoreFirst: this box replaced an earlier one (kind "replace"),
	// so the page shows the restore block before the backup block.
	RestoreFirst bool
	// Loopback: the forwarder listens on a loopback address only.
	Loopback bool
	// Forwarder and ForwarderError are copied from the partner.
	Forwarder      string
	ForwarderError string
	RepoURL        string
}

// shellQuote single-quotes s for sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// BYOCommands returns the command text for a partner (a pure function).
func BYOCommands(p localapi.Partner) BYO {
	id8 := p.ID
	if len(id8) > 8 {
		id8 = id8[:8]
	}
	repo := shellQuote(p.RepoURL)
	pwFile := `"$HOME/.config/bwf-restic/` + id8 + `.password"`
	b := BYO{
		Env: "export RESTIC_REPOSITORY=" + repo + "\n" +
			"export RESTIC_PASSWORD_FILE=" + pwFile,
		Init: "umask 077\n" +
			`mkdir -p "$HOME/.config/bwf-restic"` + "\n" +
			`test -e "$RESTIC_PASSWORD_FILE" || head -c 32 /dev/urandom | base64 > "$RESTIC_PASSWORD_FILE"` + "\n" +
			"restic init",
		Backup:  "restic backup " + byoDataPlaceholder,
		Restore: "restic snapshots\nrestic restore latest --target " + byoRestorePlaceholder,
		Cron: "30 2 * * * RESTIC_REPOSITORY=" + repo + " RESTIC_PASSWORD_FILE=" + pwFile +
			" restic backup --quiet " + byoDataPlaceholder,
		RestoreFirst:   p.Kind == "replace",
		Forwarder:      p.Forwarder,
		ForwarderError: p.ForwarderError,
		RepoURL:        p.RepoURL,
	}
	if host, _, err := net.SplitHostPort(p.Forwarder); err == nil {
		if ip, err := netip.ParseAddr(host); err == nil && ip.IsLoopback() {
			b.Loopback = true
		}
	}
	return b
}
