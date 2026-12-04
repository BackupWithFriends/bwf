// Package version holds the software version, set at build time with
//
//	-ldflags "-X github.com/bwf/bwf/internal/version.Version=1.2.3"
package version

// Version is the release version, or "0.0.0-dev" for development builds.
var Version = "0.0.0-dev"

// Software returns the software string sent to partners and the rendezvous,
// for example "bwf/1.2.3".
func Software() string { return "bwf/" + Version }
