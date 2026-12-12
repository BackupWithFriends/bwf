package restoreplan

import (
	"path"
	"reflect"
	"strings"
	"testing"
)

func winJoin(e ...string) string { return strings.TrimRight(e[0], `\`) + `\` + e[1] }

func req(paths []string, target string) Request {
	return Request{Paths: paths, Target: target, Join: winJoin, Escape: func(s string) string { return s }}
}

type got struct {
	From, To, Parent, Base string
	Includes               []string
}

func short(fs []Folder) []got {
	var out []got
	for _, f := range fs {
		out = append(out, got{f.From, f.To, f.Parent, f.Base, f.Includes})
	}
	return out
}

func TestTreePath(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\me\Documents`: "/C/Users/me/Documents",
		`c:/x/`:                 "/C/x",
		`D:\`:                   "/D",
		`/srv/photos/`:          "/srv/photos",
		`/`:                     "/",
	} {
		if g, ok := TreePath(in); !ok || g != want {
			t.Errorf("TreePath(%q) = %q %v, want %q", in, g, ok, want)
		}
	}
	for _, in := range []string{"", "rel/x", "C:rel", "a\x00b"} {
		if _, ok := TreePath(in); ok {
			t.Errorf("TreePath(%q) ok", in)
		}
	}
}

// The owner's example: two folders in the profile, two at the drive's
// top. Each becomes one folder in the target; nothing above them.
func TestPlanWholeBackup(t *testing.T) {
	paths := []string{`C:\Users\me\Documents`, `C:\Users\me\Desktop`, `C:\iisdata`, `C:\sprockets`}
	fs, err := Plan(req(paths, `C:\restore`))
	if err != nil {
		t.Fatal(err)
	}
	want := []got{
		{`C:\Users\me\Documents`, `C:\restore\Documents`, "/C/Users/me", "Documents", []string{"/Documents"}},
		{`C:\Users\me\Desktop`, `C:\restore\Desktop`, "/C/Users/me", "Desktop", []string{"/Desktop"}},
		{`C:\iisdata`, `C:\restore\iisdata`, "/C", "iisdata", []string{"/iisdata"}},
		{`C:\sprockets`, `C:\restore\sprockets`, "/C", "sprockets", []string{"/sprockets"}},
	}
	if g := short(fs); !reflect.DeepEqual(g, want) {
		t.Fatalf("got  %+v\nwant %+v", g, want)
	}
}

func TestPlanIncludes(t *testing.T) {
	paths := []string{`C:\Users\me\Documents`, `C:\Users\me\Desktop`, `C:\iisdata`}
	r := req(paths, `C:\restore`)
	// A file in Documents (either form), all of iisdata, and the profile,
	// which is above Documents and Desktop: those two come back whole.
	r.Includes = []string{`C:\Users\me\Documents\taxes\2025.pdf`, "/C/iisdata"}
	fs, err := Plan(r)
	if err != nil {
		t.Fatal(err)
	}
	want := []got{
		{`C:\Users\me\Documents`, `C:\restore\Documents`, "/C/Users/me", "Documents", []string{"/Documents/taxes/2025.pdf"}},
		{`C:\iisdata`, `C:\restore\iisdata`, "/C", "iisdata", []string{"/iisdata"}},
	}
	if g := short(fs); !reflect.DeepEqual(g, want) {
		t.Fatalf("got  %+v\nwant %+v", g, want)
	}
	r.Includes = []string{`C:\Users\me`}
	fs, err = Plan(r)
	if err != nil || len(fs) != 2 || fs[0].Includes[0] != "/Documents" || fs[1].Includes[0] != "/Desktop" {
		t.Fatalf("include above two folders: %+v %v", short(fs), err)
	}
	r.Includes = []string{`C:\Windows\x`}
	if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "not in any folder") {
		t.Fatalf("include outside: %v", err)
	}
}

func TestPlanDestinations(t *testing.T) {
	paths := []string{`C:\Users\me\Documents`, `C:\iisdata`}
	r := req(paths, `C:\restore`)
	r.Destinations = map[string]string{`C:\iisdata`: `D:\iis-recovered`}
	fs, err := Plan(r)
	if err != nil || fs[0].To != `C:\restore\Documents` || fs[1].To != `D:\iis-recovered` {
		t.Fatalf("override: %+v %v", short(fs), err)
	}
	r.Destinations = map[string]string{`C:\iisdata`: ""}
	if fs, err = Plan(r); err != nil || len(fs) != 2 || fs[1].To != "" || fs[1].Default != `C:\restore\iisdata` ||
		len(Restored(fs)) != 1 || Restored(fs)[0].Base != "Documents" {
		t.Fatalf("left out: %+v %v", short(fs), err)
	}
	// Every folder with its own destination: no target needed.
	r = req(paths, "")
	r.Destinations = map[string]string{`C:\iisdata`: `D:\a`, `C:\Users\me\Documents`: `D:\b`}
	if _, err := Plan(r); err != nil {
		t.Fatal(err)
	}
	delete(r.Destinations, `C:\iisdata`)
	if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "give a target") {
		t.Fatalf("no target: %v", err)
	}
	r.Destinations = map[string]string{`C:\nope`: `D:\x`}
	r.Target = `C:\restore`
	if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "no such folder") {
		t.Fatalf("unknown folder: %v", err)
	}
	r.Destinations = map[string]string{`C:\iisdata`: "", `C:\Users\me\Documents`: ""}
	if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "nothing to restore") {
		t.Fatalf("all left out: %v", err)
	}
}

func TestRootsNamesAndNesting(t *testing.T) {
	paths := []string{`C:\a\data`, `D:\b\Data`, `C:\a\data\inner`, `E:\`, `C:\a\data`}
	roots := Roots(paths)
	var names []string
	for _, f := range roots {
		names = append(names, f.Name)
	}
	if want := []string{"a/data", "b/Data", "E"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names %v, want %v", names, want)
	}
	if roots[2].Parent != "/" || roots[2].Base != "E" {
		t.Fatalf("drive root: %+v", roots[2])
	}
	if c := Clashes(paths); len(c) != 1 || !reflect.DeepEqual(c[0], Clash{[]string{`C:\a\data`, `D:\b\Data`}, []string{`a\data`, `b\Data`}}) {
		t.Fatalf("clashes %v", c)
	}
	if c := Clashes([]string{"/srv/a", "/srv/b"}); c != nil {
		t.Fatalf("no clash: %v", c)
	}
}

func TestPlanPOSIX(t *testing.T) {
	r := Request{Paths: []string{"/srv/photos", "/home/me"}, Target: "/restore", Join: path.Join,
		Escape: func(s string) string { return s }, Includes: []string{"/home/me/notes/a.txt"}}
	fs, err := Plan(r)
	want := []got{{"/home/me", "/restore/me", "/home", "me", []string{"/me/notes/a.txt"}}}
	if err != nil || !reflect.DeepEqual(short(fs), want) {
		t.Fatalf("%+v %v", short(fs), err)
	}
	// / itself: restored as it is, includes stay absolute.
	r = Request{Paths: []string{"/"}, Target: "/restore", Join: path.Join, Escape: func(s string) string { return s }}
	fs, err = Plan(r)
	if err != nil || fs[0].Parent != "" || fs[0].To != "/restore/root" || fs[0].Includes != nil {
		t.Fatalf("root: %+v %v", short(fs), err)
	}
}

// TestPlanDestinationKeys: a destination's folder may be given in either
// path form, and ignoring case when the system's names do; twice is an
// error. SubIncludes are relative to the folder itself.
func TestPlanDestinationKeys(t *testing.T) {
	paths := []string{`C:\Users\me\Documents`}
	r := req(paths, `C:\restore`)
	r.Destinations = map[string]string{"/C/Users/me/Documents": `D:\x`}
	if fs, err := Plan(r); err != nil || fs[0].To != `D:\x` {
		t.Fatalf("restic form: %+v %v", short(fs), err)
	}
	r.Destinations = map[string]string{`c:\users\ME\documents`: `D:\x`}
	if _, err := Plan(r); err == nil {
		t.Fatal("a case difference matched without FoldCase")
	}
	r.FoldCase = true
	if fs, err := Plan(r); err != nil || fs[0].To != `D:\x` {
		t.Fatalf("fold case: %+v %v", short(fs), err)
	}
	r.Destinations = map[string]string{`C:\Users\me\Documents`: `D:\x`, "/C/Users/me/Documents": `D:\y`}
	if _, err := Plan(r); err == nil || !strings.Contains(err.Error(), "given twice") {
		t.Fatalf("twice: %v", err)
	}
	r = req(paths, `C:\restore`)
	r.Includes = []string{`C:\Users\me\Documents\taxes\a.pdf`}
	fs, err := Plan(r)
	if err != nil || len(fs[0].SubIncludes) != 1 || fs[0].SubIncludes[0] != "/taxes/a.pdf" {
		t.Fatalf("sub includes: %+v %v", fs, err)
	}
}

// TestNames: folders that share a last part take as many parts as tell
// them apart; when one place would be inside another, " (2)" instead.
func TestNames(t *testing.T) {
	names := func(paths ...string) []string {
		var out []string
		for _, f := range Roots(paths) {
			out = append(out, f.Name)
		}
		return out
	}
	for _, c := range []struct {
		paths []string
		want  []string
	}{
		{[]string{`C:\Users\alex\Documents`, `C:\Users\sam\Documents`, `C:\Users\alex\Pictures`},
			[]string{"alex/Documents", "sam/Documents", "Pictures"}},
		{[]string{"/a/x/docs", "/b/x/docs", "/c/y/docs"}, []string{"a/x/docs", "b/x/docs", "c/y/docs"}},
		{[]string{"/x/docs", "/b/x/docs"}, []string{"x/docs", "b/x/docs"}},
		{[]string{`C:\data`, `D:\data`}, []string{"C/data", "D/data"}},
		{[]string{"/srv/alex", "/home/alex/docs", "/home/sam/docs"}, []string{"alex", "docs", "docs (2)"}},
		{[]string{"/srv/Photos", "/mnt/photos"}, []string{"srv/Photos", "mnt/photos"}},
	} {
		if got := names(c.paths...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %v, want %v", c.paths, got, c.want)
		}
	}
	plan, err := Plan(Request{Paths: []string{"/home/alex/docs", "/home/sam/docs"}, Target: "/restore",
		Join: path.Join, Escape: func(s string) string { return s }})
	if err != nil || plan[0].Default != "/restore/alex/docs" || plan[1].Default != "/restore/sam/docs" {
		t.Errorf("plan %+v %v", plan, err)
	}
	if got := Clashes([]string{"/home/alex/docs", "/home/sam/docs"})[0].Sentence(); got !=
		"/home/alex/docs and /home/sam/docs have the same name: a restore puts them in alex/docs and sam/docs." {
		t.Errorf("sentence %q", got)
	}
}
