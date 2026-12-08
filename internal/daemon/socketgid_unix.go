//go:build unix

package daemon

import (
	"io/fs"
	"syscall"
)

// fileGID is the file's group id.
func fileGID(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Gid), true
}
