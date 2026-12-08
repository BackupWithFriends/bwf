package testnet

import (
	"flag"
	"strconv"
)

// SetDefaultParallel sets how many parallel tests run at once (the
// -test.parallel flag) to n, or to underRace when the test binary runs
// under the race detector, unless the command line gives -parallel. Go's
// own default is GOMAXPROCS, far too many for tests that each run several
// daemons on a shared host. Call it from TestMain before m.Run.
func SetDefaultParallel(n, underRace int) {
	if !flag.Parsed() {
		flag.Parse()
	}
	given := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "test.parallel" {
			given = true
		}
	})
	if given {
		return
	}
	if RaceEnabled {
		n = underRace
	}
	flag.Set("test.parallel", strconv.Itoa(n))
}
