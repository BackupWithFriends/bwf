//go:build !windows && !darwin

package daemon

import "os"

// On Linux there is no system install (bwfd --service is refused); a
// test's system install keeps the per-user protection: these do nothing
// and the socket stays 0600.

func protectDataDir(string) error   { return nil }
func prepareSocketDir(string) error { return nil }
func protectSocket(string) error    { return nil }

const systemSocketMode os.FileMode = 0o600

// dataDirProtection: no system install here (contracts §35.8).
func dataDirProtection(string) (string, error) { return "", nil }
