// Package restoreplan lays a restore out by backed-up folder (contracts
// §19.12.1): each folder a snapshot holds becomes one folder in the target,
// named after its last part (folders that share it keep more of their
// path: Names), unless a destination of its own is given. Only those
// telling folders (alex in alex/Documents) are made above a backed-up
// folder, so everything else restored is backed-up data with its own
// saved permissions.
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
	// Name is its place in the target, "/"-separated: Documents, or
	// tester/Documents when another folder is also called Documents
	// (Roots).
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
// repeats, each with its name in the target (Names).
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
		if f.Tree != "/" {
			f.Parent, f.Base = path.Dir(f.Tree), path.Base(f.Tree)
		}
		out = append(out, f)
	}
	names := Names(out)
	for i := range out {
		out[i].Name = names[i]
	}
	return out
}

// Names are the folders' places in the target ("/"-separated): each
// folder's last part (its drive letter for a drive, root for /). Folders
// that share it (ignoring case) each take as many of their last parts as
// it takes to tell them apart: C:\Users\alex\Documents and
// C:\Users\sam\Documents are alex/Documents and sam/Documents. When a
// place would then be inside another's (a folder called alex beside
// alex/Documents), every shared name falls back to the snapshot's order
// with " (2)", " (3)", ...
func Names(fs []Folder) []string {
	parts := make([][]string, len(fs))
	for i, f := range fs {
		if f.Tree == "/" {
			parts[i] = []string{"root"}
		} else {
			parts[i] = strings.Split(strings.TrimPrefix(f.Tree, "/"), "/")
		}
	}
	last := func(i, k int) string {
		p := parts[i]
		if k > len(p) {
			k = len(p)
		}
		return strings.Join(p[len(p)-k:], "/")
	}
	groups := map[string][]int{}
	var order []string
	for i := range fs {
		b := strings.ToLower(last(i, 1))
		if _, ok := groups[b]; !ok {
			order = append(order, b)
		}
		groups[b] = append(groups[b], i)
	}
	names := make([]string, len(fs))
	for _, b := range order {
		g := groups[b]
		for k := 1; ; k++ {
			seen := map[string]bool{}
			distinct, longer := true, false
			for _, i := range g {
				n := last(i, k)
				names[i] = n
				distinct = distinct && !seen[strings.ToLower(n)]
				seen[strings.ToLower(n)] = true
				longer = longer || k < len(parts[i])
			}
			if distinct || !longer {
				break
			}
		}
	}
	if !nested(names) {
		return names
	}
	taken := map[string]bool{}
	for i := range fs {
		n := last(i, 1)
		for c := 2; taken[strings.ToLower(n)]; c++ {
			n = fmt.Sprintf("%s (%d)", last(i, 1), c)
		}
		taken[strings.ToLower(n)] = true
		names[i] = n
	}
	return names
}

// nested: one name is another's or inside it (ignoring case).
func nested(names []string) bool {
	for i, a := range names {
		for j, b := range names {
			a, b := strings.ToLower(a), strings.ToLower(b)
			if i != j && (a == b || strings.HasPrefix(b, a+"/")) {
				return true
			}
		}
	}
	return false
}

// Clash is a group of folders with the same last part (ignoring case),
// which a restore tells apart by name (Names).
type Clash struct {
	Folders []string // the folders, as the snapshot lists them
	Names   []string // their places in a restore's target, in the folders' own style (alex\Documents)
}

// Clashes lists the folders that share a name, with where a restore puts
// them.
func Clashes(paths []string) []Clash {
	var out []Clash
	roots := Roots(paths)
	at := map[string]int{}
	for _, f := range roots {
		b := strings.ToLower(baseName(f.Tree))
		name := f.Name
		if isDrive(f.From) {
			name = strings.ReplaceAll(name, "/", `\`)
		}
		i, ok := at[b]
		if !ok {
			at[b] = len(out)
			out = append(out, Clash{})
			i = len(out) - 1
		}
		out[i].Folders = append(out[i].Folders, f.From)
		out[i].Names = append(out[i].Names, name)
	}
	var clashes []Clash
	for _, c := range out {
		if len(c.Folders) > 1 {
			clashes = append(clashes, c)
		}
	}
	return clashes
}

// Sentence says where a clash's folders go: "C:\a\Docs and C:\b\Docs
// have the same name: a restore puts them in a\Docs and b\Docs."
func (c Clash) Sentence() string {
	return fmt.Sprintf("%s have the same name: a restore puts them in %s.", and(c.Folders), and(c.Names))
}

// and joins "a", "a and b", "a, b and c".
func and(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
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
			f.Default = req.Join(append([]string{req.Target}, strings.Split(f.Name, "/")...)...)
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
