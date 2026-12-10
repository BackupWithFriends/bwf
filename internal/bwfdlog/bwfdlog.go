// Package bwfdlog reads bwfd's last start failure from its log (contracts
// §28.1.2). It links the standard library only, so that cmd/bwf can use it
// without linking the tray.
//
// Only bwfd's main writes lines that begin with "bwfd: ", and only for an
// error that ends the process; the lines after it that begin with two
// spaces belong to it. The setup token is logged by slog with the key
// setup_token, so it is never in a line that begins with "bwfd: ".
package bwfdlog

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ExitRoleMismatch is bwfd's exit status when its data directory belongs
// to the other role: starting again will not help.
const ExitRoleMismatch = 3

// RotateSize: a log this large or larger is renamed to PATH.1 when it is
// opened again (OpenAppend).
const RotateSize = 10 << 20

// OpenAppend opens bwfd's log at path for appending, as the tray's
// launcher (contracts §27.4.5) and a Windows service (§35.2.1) do: the
// directory is made 0700 if missing, the file 0600; a file of RotateSize
// or more is first renamed to PATH.1, replacing it.
func OpenAppend(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() >= RotateSize {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}

// maxRead is the most of the log read.
const maxRead = 64 << 10

// LastFatal returns bwfd's last start failure written to the log at path
// after offset: the last line that begins with "bwfd: " (prefix removed)
// and the lines right after it that begin with two spaces (trimmed). Such
// a block counts only when nothing but blank lines follows it: a later
// line means bwfd ran again after that failure. It reads at most the last
// 64 KiB after offset, and returns "" when there is no such block. A
// missing file is an error (errors.Is fs.ErrNotExist).
func LastFatal(path string, offset int64) (first string, rest []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if offset < 0 {
		offset = 0
	}
	start, cut := offset, false
	if fi.Size()-start > maxRead {
		start, cut = fi.Size()-maxRead, true
	}
	if start >= fi.Size() {
		return "", nil, nil
	}
	buf := make([]byte, fi.Size()-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return "", nil, err
	}
	text := string(buf[:n])
	if cut {
		// The first line may be half a line.
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	first, rest = Parse(text)
	return first, rest, nil
}

// JournalArgs are the arguments, after "journalctl --user", that print
// the last 50 lines bwfd itself wrote to the journal of unit. "-t bwfd"
// keeps only bwfd's own lines: without it, -u also shows the user
// manager's lines about the unit ("bwfd.service: Main process exited,
// ...", "Failed with result ..."), which come after bwfd's fatal block,
// so Parse would take them to mean that bwfd ran again.
func JournalArgs(unit string) []string {
	return []string{"-u", unit, "-t", "bwfd", "-n", "50", "-o", "cat", "--no-pager"}
}

// Parse is LastFatal on text already read (journalctl's output, with
// JournalArgs).
func Parse(text string) (first string, rest []string) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	at := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "bwfd: ") {
			at = i
		}
	}
	if at < 0 {
		return "", nil
	}
	i := at + 1
	for ; i < len(lines) && strings.HasPrefix(lines[i], "  "); i++ {
		rest = append(rest, strings.TrimSpace(lines[i]))
	}
	for ; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" {
			return "", nil // bwfd ran again after the failure
		}
	}
	return strings.TrimSpace(strings.TrimPrefix(lines[at], "bwfd: ")), rest
}
