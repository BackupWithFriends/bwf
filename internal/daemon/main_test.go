package daemon

import (
	"os"
	"testing"

	"github.com/backupwithfriends/bwf/internal/testnet"
)

// TestMain caps how many tests run at once when -parallel is not given:
// most tests here run two or three daemons, and Go's default (GOMAXPROCS)
// is too many on a shared host. Tests that change process-wide state
// (t.Setenv, t.Chdir, a package variable such as forwarderRetry) do not
// call t.Parallel and say why; Go runs them before the parallel ones.
func TestMain(m *testing.M) {
	testnet.SetDefaultParallel(8, 4)
	os.Exit(m.Run())
}
