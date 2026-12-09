package e2e

import (
	"testing"

	"github.com/backupwithfriends/bwf/internal/storage"
)

// The purge floor (contracts §21.5.1): a rule whose numeric hold is
// shorter than storage.MinPurgeHold (24 h) purges nothing. bwfd lowers it
// to 7 test days from BWF_TEST_HOLD_DAY; the boxes here run in this
// process (daemon.New), so the test binary lowers it, to 7 of these
// tests' hold days. This is the only file that names the variable.
//
// It is set once, from TestMain before any test (and so any box) runs,
// and never restored: every box of every test reads the variable from its
// own goroutines, so writing it while a box runs would be a data race.
// Lowering it for the whole package is harmless to the tests that do not
// shorten HoldDay: their holds are days long, far above 3.5 s, and a zero
// rule (Hold 0) is still below the floor and still purges nothing.

// purgeFloor is the floor the e2e boxes run with.
const purgeFloor = 7 * holdDay

// lowerPurgeFloorForPackage is called by TestMain before m.Run.
func lowerPurgeFloorForPackage() { storage.MinPurgeHold = purgeFloor }

// lowerPurgeFloor checks that the floor is the one the hold tests need
// (set by TestMain); it never writes the variable.
func lowerPurgeFloor(t *testing.T) {
	t.Helper()
	if storage.MinPurgeHold != purgeFloor {
		t.Fatalf("storage.MinPurgeHold = %v, want %v (TestMain did not lower it)", storage.MinPurgeHold, purgeFloor)
	}
}
