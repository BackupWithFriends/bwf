package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
)

// osAbs is the slash path p as an absolute path of this system: p
// itself, or on Windows p on drive C: (a source must be absolute, and
// /srv is not on Windows).
func osAbs(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	return `C:` + filepath.FromSlash(p)
}

// fixturePath matches the folder paths in the testdata files, which were
// written on Linux: the backup sources.
var fixturePath = regexp.MustCompile(`"(/(?:tmp/bwf-fixture|home/alice)/[^"]*)"`)

// readFixture reads testdata/name with its folder paths made absolute
// for this system (osAbs).
func readFixture(name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil || runtime.GOOS != "windows" {
		return b, err
	}
	return fixturePath.ReplaceAllFunc(b, func(m []byte) []byte {
		q, _ := json.Marshal(osAbs(string(m[1 : len(m)-1])))
		return q
	}), nil
}
