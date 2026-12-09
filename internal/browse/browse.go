// Package browse lists folders for the folder picker of the web UI and
// counts their sizes (contracts §32). It reads directory names, counts
// and sizes only: never a file's contents, and never anything inside
// bwf's own data directory.
package browse

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/backupwithfriends/bwf/internal/state"
)

// MaxEntries is the most folders one listing returns; the rest are left
// out and Listing.Truncated is set.
const MaxEntries = 2000

// Errors of List. ErrInvalid wraps the path rule that failed.
var (
	ErrInvalid = errors.New("invalid path")
	ErrDataDir = errors.New("this is bwf's own data folder, which holds its keys; it is never listed or backed up")
	ErrSystem  = errors.New("this is a system folder of the operating system; it is not backed up")
	ErrNotDir  = errors.New("not a folder")
)

// Entry is one folder in a listing.
type Entry struct {
	Name string
	Path string // absolute, clean
	// Link is set for a symbolic link to a folder: its real path. A link
	// cannot be chosen (restic would save the link, not the files), but
	// the picker can open its real path.
	Link string
	// Selectable: the folder can be ticked as a source.
	Selectable bool
	// HoldsData: bwf's data folder is inside it (the backup leaves it out).
	HoldsData bool
}

// Listing is the folders directly inside Path.
type Listing struct {
	Path      string // the real path listed (symbolic links resolved)
	Parent    string // "" at a root
	Entries   []Entry
	Files     int // regular files directly in Path (a count, no names)
	Truncated bool
}

// Rules are what a listing and a size count respect.
type Rules struct {
	// DataDir is bwf's data directory; it and everything inside it are
	// never listed or counted.
	DataDir string
	// GOOS is runtime.GOOS unless a test says otherwise.
	GOOS string
}

func (r Rules) goos() string {
	if r.GOOS == "" {
		return runtime.GOOS
	}
	return r.GOOS
}

// realDataDir is the data directory with symbolic links resolved.
func (r Rules) realDataDir() string {
	if r.DataDir == "" {
		return ""
	}
	d, err := filepath.Abs(r.DataDir)
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(d); err == nil {
		d = real
	}
	return d
}

// Inside reports whether p is dir or inside it (both absolute and clean).
func Inside(p, dir string) bool {
	if dir == "" {
		return false
	}
	if p == dir {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(p, dir)
}

// systemDirs are the pseudo file systems of Linux and the BSDs: never
// listed, never counted, never offered.
var systemDirs = []string{"/proc", "/sys", "/dev", "/run"}

// IsSystem reports whether p is a system folder or inside one.
func IsSystem(goos, p string) bool {
	if goos == "windows" {
		return false
	}
	for _, s := range systemDirs {
		if Inside(p, s) {
			return true
		}
	}
	return false
}

// Check applies the set validation's path rules to p (absolute, clean,
// valid UTF-8, no control characters: state.ValidateSource) and returns
// the real path, refusing bwf's data folder and system folders.
func Check(p string, r Rules) (string, error) {
	if err := state.ValidateSource(p); err != nil {
		return "", errors.Join(ErrInvalid, err)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if dd := r.realDataDir(); Inside(real, dd) {
		return "", ErrDataDir
	}
	if IsSystem(r.goos(), real) {
		return "", ErrSystem
	}
	return real, nil
}

// List lists the folders directly inside p. A symbolic link in p's path
// is resolved: the listing is of the real folder. Folders that are bwf's
// data folder (or lead into it through a link) and system folders are
// left out.
func List(p string, r Rules) (Listing, error) {
	real, err := Check(p, r)
	if err != nil {
		return Listing{}, err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return Listing{}, err
	}
	if !fi.IsDir() {
		return Listing{}, ErrNotDir
	}
	des, err := os.ReadDir(real)
	if err != nil && len(des) == 0 {
		return Listing{}, err
	}
	goos, dd := r.goos(), r.realDataDir()
	l := Listing{Path: real, Entries: []Entry{}}
	if parent := filepath.Dir(real); parent != real {
		l.Parent = parent
	}
	for _, de := range des {
		child := filepath.Join(real, de.Name())
		switch t := de.Type(); {
		case t.IsRegular():
			l.Files++
		case t.IsDir():
			if Inside(child, dd) || IsSystem(goos, child) {
				continue
			}
			l.add(Entry{Name: de.Name(), Path: child, Selectable: true, HoldsData: dd != "" && Inside(dd, child)})
		case t&fs.ModeSymlink != 0:
			target, err := filepath.EvalSymlinks(child)
			if err != nil {
				continue // a broken link
			}
			ti, err := os.Stat(target)
			if err != nil {
				continue
			}
			if !ti.IsDir() {
				if ti.Mode().IsRegular() {
					l.Files++
				}
				continue
			}
			if Inside(target, dd) || IsSystem(goos, target) {
				continue
			}
			l.add(Entry{Name: de.Name(), Path: child, Link: target})
		}
	}
	slices.SortStableFunc(l.Entries, func(a, b Entry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return l, nil
}

func (l *Listing) add(e Entry) {
	if len(l.Entries) >= MaxEntries {
		l.Truncated = true
		return
	}
	l.Entries = append(l.Entries, e)
}
