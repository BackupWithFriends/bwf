package e2e

// Running the tests in parallel. Every top-level test calls t.Parallel
// unless a comment says why it cannot; each test has its own rendezvous,
// its own temporary directories, its own loopback addresses
// (world.loopbackAddr and startBox, harness_test.go) and ports chosen by
// the kernel (port 0), so tests share nothing but the process. A parallel
// test must not use t.Setenv or t.Chdir or write a package variable:
// those belong to the whole process.

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/backupwithfriends/bwf/internal/testnet"
)

// How many tests run at once when -parallel is not given (Go's default
// would be GOMAXPROCS). Each test runs two to five daemons and, in many
// tests, restic processes; on a shared host more than this saturates the
// CPUs and turns the tests' time budgets into flakes. Under -race the
// daemons are several times slower, so fewer run at once. Measured:
// docs/dev/testing.md.
const (
	defaultParallel = 8
	raceParallel    = 4
)

// setParallelDefault applies defaultParallel or raceParallel unless the
// command line gives -parallel.
func setParallelDefault() { testnet.SetDefaultParallel(defaultParallel, raceParallel) }

// setResticEnv sets BWF_RESTIC for the whole process to the restic
// findRestic would find, if it is not set already, so that a daemon
// started without daemon.Config.ResticPath finds restic as bwfd would
// with the variable set. (The helpers once set it per test with
// t.Setenv, which t.Parallel forbids.)
func setResticEnv() {
	if os.Getenv("BWF_RESTIC") != "" {
		return
	}
	if p, err := lookRestic(); err == nil {
		os.Setenv("BWF_RESTIC", p)
	}
}

// lookRestic is findRestic's search without a test: PATH, then the
// repository's .cache/restic/restic.
func lookRestic() (string, error) {
	if p, err := exec.LookPath("restic"); err == nil {
		return filepath.Abs(p)
	}
	cached := filepath.Join("..", "..", ".cache", "restic", "restic")
	if _, err := os.Stat(cached); err != nil {
		return "", err
	}
	return filepath.Abs(cached)
}
