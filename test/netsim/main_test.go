//go:build netsim

// Package netsim is the rootless network-namespace simulation suite (plan
// §16 "Network simulation"). It builds two "homes" behind NAT routers and a
// "public" network holding the rendezvous, entirely inside a private user,
// network and mount namespace, so it needs no root and touches nothing on
// the host. See README.md.
//
// Process layout:
//
//	go test (outer)  -> builds bwfd, bwf, bwf-rendezvous into a temp dir
//	  unshare -rnm   -> re-runs this same test binary (inner), which runs the tests
//	    ip netns ... -> the daemons run in their own namespaces
//
// The test binary also doubles as a tiny helper for flushing conntrack in a
// router namespace (the lab images have the conntrack tool, this host may not).
package netsim

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const (
	envInner  = "BWF_NETSIM_INNER"  // set (to 1) in the re-executed inner process
	envBin    = "BWF_NETSIM_BIN"    // directory holding prebuilt bwfd, bwf, bwf-rendezvous
	envHelper = "BWF_NETSIM_HELPER" // helper mode, see helperMain
)

// binDir is where bwfd, bwf and bwf-rendezvous live (inner process only).
var binDir string

func TestMain(m *testing.M) {
	if os.Getenv(envHelper) != "" {
		os.Exit(helperMain(os.Getenv(envHelper)))
	}
	if os.Getenv(envInner) == "1" {
		binDir = os.Getenv(envBin)
		os.Exit(m.Run())
	}

	// Outer process. Without permission to create namespaces, run the tests
	// anyway: each one skips itself with the reason.
	if out, err := exec.Command("unshare", "-rnm", "true").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "netsim: unshare -rnm is not permitted here (%v: %s); tests will skip\n", err, out)
		os.Exit(m.Run())
	}

	dir := os.Getenv(envBin)
	if dir == "" {
		tmp, err := os.MkdirTemp("", "bwf-netsim-bin")
		if err != nil {
			fmt.Fprintln(os.Stderr, "netsim:", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tmp)
		if err := buildBinaries(tmp); err != nil {
			fmt.Fprintln(os.Stderr, "netsim:", err)
			os.Exit(1)
		}
		dir = tmp
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "netsim:", err)
		os.Exit(1)
	}
	// unshare -r maps our uid to root inside; -n new network ns; -m new mount ns.
	args := append([]string{"-rnm", "--", self}, os.Args[1:]...)
	cmd := exec.Command("unshare", args...)
	cmd.Env = append(os.Environ(), envInner+"=1", envBin+"="+dir)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	code := 0
	if err := cmd.Run(); err != nil {
		code = 1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	os.RemoveAll(dir) // os.Exit skips the defer above
	os.Exit(code)
}

// buildBinaries compiles the three programs under test into dir. The test
// runs with the package directory as its working directory, so the module
// root is two levels up.
func buildBinaries(dir string) error {
	root, err := filepath.Abs("../..")
	if err != nil {
		return err
	}
	for _, name := range []string{"bwfd", "bwf", "bwf-rendezvous"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, name), "./cmd/"+name)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build %s: %v\n%s", name, err, out)
		}
	}
	return nil
}
