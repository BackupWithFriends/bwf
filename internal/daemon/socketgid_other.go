//go:build !unix

package daemon

import "io/fs"

// fileGID is unknown off Unix (no socket group there).
func fileGID(fs.FileInfo) (int, bool) { return 0, false }
