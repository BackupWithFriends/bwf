package main

import (
	"os"

	"github.com/backupwithfriends/bwf/internal/bwfdlog"
)

// rotateLog rotates the log at path as bwfdlog.OpenAppend does (10 MiB,
// then PATH.1), for a log that launchd opened for bwfd (contracts
// §35.2.2: StandardErrorPath): only when cur, bwfd's stderr, is that
// file, and only when it has reached bwfdlog.RotateSize. Then a new file
// is made (0640: in the log directory, whose group is admin, so that
// administrators may read it) and redirect points stdout and stderr at
// it. Anything else (stderr is a terminal or another file, the log is
// small) changes nothing.
func rotateLog(path string, cur *os.File, redirect func(*os.File) error) error {
	ci, err := cur.Stat()
	if err != nil {
		return nil
	}
	li, err := os.Stat(path)
	if err != nil || !os.SameFile(ci, li) || li.Size() < bwfdlog.RotateSize {
		return nil
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	return redirect(f)
}
