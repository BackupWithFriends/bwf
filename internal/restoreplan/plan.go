// Package restoreplan lays a restore out by backed-up folder (contracts
// §19.12.1): each folder a snapshot holds becomes one folder in the target,
// named after its last part, unless a destination of its own is given.
// No folder above a backed-up folder is created, so everything restored
// is backed-up data with its own saved permissions.
//
// The package is pure: the daemon checks each destination on disk and
// runs restic (one run per folder, from the folder's parent, so the
// folder's own metadata comes back too).
package restoreplan

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Folder is one backed-up folder of a restore and where it goes.
type Folder struct {
	// From is the folder as the snapshot lists it (C:\Users\me\Documents,
	// /srv/photos).
	From string
	// Tree is its path in the snapshot's tree (/C/Users/me/Documents).
	Tree string
	// Name is its name in the target (Documents, or "data (2)").
	Name string
	// To is the destination: Default, or the override; "" when the
	// folder is left out (it stays in the plan so a form can show it).
	To string
	// Default is target joined with Name ("" without a target).
	Default string
	// Parent and Base split Tree: restic restores Parent with an
	// include of /Base, so Base itself and its metadata come back. Parent
	// is "" when Tree is the snapshot's root ("/"): it is restored as is.
	Parent, Base string
	// Includes are the restic --include patterns, relative to Parent
	// (always under /Base): /Base alone for the whole folder.
	Includes []string
	// SubIncludes are the same patterns relative to the folder itself
	// (for restic's <id>:<Tree> form); none for the whole folder.
	SubIncludes []string
}

// TreePath is a snapshot path as restic's tree holds it: a Windows path
// (C:\x, C:/x) becomes /C/x, a POSIX path is cleaned. ok is false for a
// path that is neither.
func TreePath(p string) (string, bool) {
	if p == "" || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", false
	}
	if isDrive(p) {
		q := strings.ReplaceAll(p, `\`, "/")
		return path.Clean("/" + strings.ToUpper(q[:1]) + "/" + q[2:]), true
	}
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	return path.Clean(p), true
}

// isDrive: C:, C:\..., C:/...
func isDrive(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ('a' <= p[0] && p[0] <= 'z' || 'A' <= p[0] && p[0] <= 'Z') &&
		(len(p) == 2 || p[2] == '\\' || p[2] == '/')
}

// baseName is a folder's name in the target: its last part, the drive
// letter for a drive (/C), "root" for /.
func baseName(tree string) string {
	if tree == "/" {
		return "root"
	}
	return path.Base(tree)
}

// under reports whether tree p is q or inside q.
func under(p, q string) bool {
	return p == q || q == "/" || strings.HasPrefix(p, q+"/")
}

// Roots are a snapshot's folders, in its order, without a folder that is
// inside another (it is restored as part of that one) and without
// repeats, each with its name in the target: a name already taken
// (ignoring case) gets " (2)", " (3)", ...
func Roots(paths []string) []Folder {
	var trees []Folder
	for _, p := range paths {
		t, ok := TreePath(p)
		if !ok {
			continue
		}
		trees = append(trees, Folder{From: p, Tree: t})
	}
	var out []Folder
	taken := map[string]bool{}
	for i, f := range trees {
		inside := false
		for j, g := range trees {
			if i != j && under(f.Tree, g.Tree) && (f.Tree != g.Tree || j < i) {
				inside = true
				break
			}
		}
		if inside {
			continue
		}
		name := baseName(f.Tree)
		for n := 2; taken[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s (%d)", baseName(f.Tree), n)
		}
		taken[strings.ToLower(name)] = true
		f.Name = name
		if f.Tree != "/" {
			f.Parent, f.Base = path.Dir(f.Tree), path.Base(f.Tree)
		}
		out = append(out, f)
	}
	return out
}

// Clash is a folder that a restore renames because an earlier folder has
// its name (ignoring case).
type Clash struct {
	First, Second string // the folders, as the snapshot lists them
	Name          string // what Second is called in the target ("data (2)")
}

// Clashes lists the folders a restore renames.
func Clashes(paths []string) []Clash {
	var out []Clash
	roots := Roots(paths)
	for i, f := range roots {
		if f.Name == baseName(f.Tree) {
			continue
		}
		for _, g := range roots[:i] {
			if strings.EqualFold(baseName(g.Tree), baseName(f.Tree)) {
				out = append(out, Clash{First: g.From, Second: f.From, Name: f.Name})
				break
			}
		}
	}
	return out
}

// Request is what a restore asks for.
type Request struct {
	// Paths are the snapshot's folders (its "paths").
	Paths []string
	// Includes are absolute snapshot paths to restore only (either form:
	// C:\x or /C/x); none restores every folder.
	Includes []string
	// Target is the folder the destinations go into by default.
	Target string
	// Destinations override a folder's destination, keyed by the folder
	// as the snapshot lists it (Folder.From; either path form, C:\x or
	// /C/x); "" leaves it out.
	Destinations map[string]string
	// FoldCase matches Destinations' folders ignoring case (Windows and
	// macOS, whose file names do).
	FoldCase bool
	// Join joins Target and a name on the restoring computer
	// (filepath.Join).
	Join func(elem ...string) string
	// Escape turns a snapshot path into a restic --include pattern.
	Escape func(string) string
}

// Plan lays a restore out: the folders to restore, each with its
// destination and restic includes, in the snapshot's order. A folder left
// out by an empty destination is in the plan with To "" (Restored drops
// it).
func Plan(req Request) ([]Folder, error) {
	roots := Roots(req.Paths)
	if len(roots) == 0 {
		return nil, errors.New("the snapshot lists no folders")
	}
	key := func(p string) string {
		t, ok := TreePath(p)
		if !ok {
			t = p
		}
		if req.FoldCase {
			t = strings.ToLower(t)
		}
		return t
	}
	byKey := map[string]int{}
	for i, f := range roots {
		byKey[key(f.From)] = i
	}
	dests := map[int]string{}
	for k, v := range req.Destinations {
		i, ok := byKey[key(k)]
		if !ok {
			return nil, fmt.Errorf("destination for %s: the snapshot has no such folder (it has %s)", k, froms(roots))
		}
		if _, dup := dests[i]; dup {
			return nil, fmt.Errorf("destination for %s: given twice", roots[i].From)
		}
		dests[i] = v
	}
	// Includes: each goes to the folder it is in; one above a folder
	// takes that whole folder.
	var incs []string
	for _, inc := range req.Includes {
		t, ok := TreePath(inc)
		if !ok {
			return nil, fmt.Errorf("include %s: give an absolute path inside the snapshot", inc)
		}
		incs = append(incs, t)
	}
	want := make([][]string, len(roots))
	whole := make([]bool, len(roots))
	for _, inc := range incs {
		hit := false
		for i, f := range roots {
			switch {
			case under(inc, f.Tree):
				hit = true
				if inc == f.Tree {
					whole[i] = true
				} else {
					want[i] = append(want[i], inc)
				}
			case under(f.Tree, inc):
				hit, whole[i] = true, true
			}
		}
		if !hit {
			return nil, fmt.Errorf("include %s: not in any folder of the snapshot (%s)", inc, froms(roots))
		}
	}
	var out []Folder
	for i, f := range roots {
		if len(incs) > 0 && !whole[i] && len(want[i]) == 0 {
			continue
		}
		if req.Target != "" {
			f.Default = req.Join(req.Target, f.Name)
		}
		to, given := dests[i]
		if !given {
			if req.Target == "" {
				return nil, fmt.Errorf("give a target, or a destination for %s", f.From)
			}
			to = f.Default
		}
		f.To = to
		rel := func(t string) string {
			if f.Parent == "" {
				return t
			}
			return "/" + f.Base + strings.TrimPrefix(t, f.Tree)
		}
		if whole[i] || len(incs) == 0 {
			if f.Parent != "" {
				f.Includes = []string{req.Escape("/" + f.Base)}
			}
		} else {
			for _, t := range want[i] {
				f.Includes = append(f.Includes, req.Escape(rel(t)))
				f.SubIncludes = append(f.SubIncludes, req.Escape(strings.TrimPrefix(t, f.Tree)))
			}
		}
		out = append(out, f)
	}
	if len(Restored(out)) == 0 {
		return nil, errors.New("nothing to restore: every folder is left out")
	}
	return out, nil
}

// Restored is a plan without the folders left out.
func Restored(fs []Folder) []Folder {
	var out []Folder
	for _, f := range fs {
		if f.To != "" {
			out = append(out, f)
		}
	}
	return out
}

func froms(fs []Folder) string {
	s := make([]string, len(fs))
	for i, f := range fs {
		s[i] = f.From
	}
	return strings.Join(s, ", ")
}
