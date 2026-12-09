// Package version holds the software version and commit, set at build
// time with
//
//	-ldflags "-X github.com/backupwithfriends/bwf/internal/version.Version=1.2.3
//	          -X github.com/backupwithfriends/bwf/internal/version.Commit=<40 hex>"
//
// (scripts/release.sh, contracts §27.13.2).
package version

// Version is the release version, or "0.0.0-dev" for development builds.
var Version = "0.0.0-dev"

// Commit is the full commit hash the binary was built from, or "" when
// unknown (a plain "go build"). It is printed by --version only; it is
// never part of Software(), so partners and the rendezvous never see it
// (contracts §27.4.6).
var Commit = ""

// Software returns the software string sent to partners and the rendezvous,
// for example "bwf/1.2.3".
func Software() string { return "bwf/" + Version }

// CommitSuffix is " (commit ABCDEF123456)", the first 12 characters of
// Commit, or "" when Commit is not set. --version output appends it.
func CommitSuffix() string {
	if Commit == "" {
		return ""
	}
	c := Commit
	if len(c) > 12 {
		c = c[:12]
	}
	return " (commit " + c + ")"
}

// Describe is what bwfd, bwf and bwf-rendezvous print for --version:
// Software() and the commit suffix.
func Describe() string { return Software() + CommitSuffix() }
