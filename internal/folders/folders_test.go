package folders

import (
	"errors"
	"io/fs"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeInfo struct{ dir bool }

func (fakeInfo) Name() string       { return "x" }
func (fakeInfo) Size() int64        { return 0 }
func (fakeInfo) Mode() fs.FileMode  { return 0 }
func (fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool      { return f.dir }
func (fakeInfo) Sys() any           { return nil }

// statOf says these paths (compared as given) are directories; a path
// listed in files is a file.
func statOf(dirs []string, files ...string) func(string) (fs.FileInfo, error) {
	return func(p string) (fs.FileInfo, error) {
		for _, d := range dirs {
			if d == p {
				return fakeInfo{true}, nil
			}
		}
		for _, f := range files {
			if f == p {
				return fakeInfo{false}, nil
			}
		}
		return nil, fs.ErrNotExist
	}
}

func envOf(home string, vars map[string]string, known map[string]string, dirs ...string) Env {
	return Env{
		Home:   home,
		Getenv: func(k string) string { return vars[k] },
		Known: func(id string) (string, error) {
			if p, ok := known[id]; ok {
				return p, nil
			}
			return "", errors.New("no such known folder")
		},
		Stat: statOf(dirs),
	}
}

func TestSuggestWindows(t *testing.T) {
	const home = `C:\Users\u`
	vars := map[string]string{"USERPROFILE": home, "LOCALAPPDATA": home + `\AppData\Local`}
	// OneDrive moved Documents; Desktop's call fails and falls back to the
	// profile; Pictures does not exist and is dropped.
	env := envOf(home, vars, map[string]string{"Documents": home + `\OneDrive\Documents`, "Pictures": home + `\Pictures`},
		home+`\OneDrive\Documents`, home+`\Desktop`)
	got := suggest("windows", env)
	want := []string{home + `\OneDrive\Documents`, home + `\Desktop`}
	if !reflect.DeepEqual(got.Sources, want) {
		t.Fatalf("sources %v, want %v", got.Sources, want)
	}
	wantEx := []string{home + `\AppData\Local\Temp`, home + `\AppData\Local\Microsoft\Windows\INetCache`}
	if !reflect.DeepEqual(got.Excludes, wantEx) {
		t.Errorf("excludes %v, want %v", got.Excludes, wantEx)
	}
	// Two known folders that differ only in case are one folder.
	env = envOf(home, vars, map[string]string{"Documents": home + `\Documents`, "Desktop": `c:\users\U\documents`, "Pictures": home + `\Pictures`},
		home+`\Documents`, `c:\users\U\documents`, home+`\Pictures`)
	got = suggest("windows", env)
	if want := []string{home + `\Documents`, home + `\Pictures`}; !reflect.DeepEqual(got.Sources, want) {
		t.Errorf("case-insensitive duplicates: %v, want %v", got.Sources, want)
	}
}

func TestSuggestDarwin(t *testing.T) {
	env := envOf("/Users/u", nil, nil, "/Users/u/Documents", "/Users/u/Pictures")
	got := suggest("darwin", env)
	if want := []string{"/Users/u/Documents", "/Users/u/Pictures"}; !reflect.DeepEqual(got.Sources, want) {
		t.Errorf("sources %v, want %v", got.Sources, want)
	}
	if want := []string{"/Users/u/Library/Caches", "/Users/u/.Trash"}; !reflect.DeepEqual(got.Excludes, want) {
		t.Errorf("excludes %v, want %v", got.Excludes, want)
	}
}

func TestSuggestLinux(t *testing.T) {
	got := suggest("linux", envOf("/home/u", nil, nil, "/home/u", "/home/u/Documents"))
	if want := []string{"/home/u"}; !reflect.DeepEqual(got.Sources, want) {
		t.Errorf("sources %v, want %v", got.Sources, want)
	}
	want := []string{"/home/u/.cache", "/home/u/.local/share/Trash", "/home/u/.var/app/*/cache", "/home/u/snap/*/*/.cache"}
	if !reflect.DeepEqual(got.Excludes, want) {
		t.Errorf("excludes %v, want %v", got.Excludes, want)
	}
}

func TestSuggestNested(t *testing.T) {
	// A Desktop inside Documents is already covered, whichever comes first.
	const home = `C:\Users\u`
	env := envOf(home, map[string]string{"USERPROFILE": home}, map[string]string{"Documents": home + `\Documents`, "Desktop": home + `\Documents\Desktop`},
		home+`\Documents`, home+`\Documents\Desktop`)
	if got := suggest("windows", env); !reflect.DeepEqual(got.Sources, []string{home + `\Documents`}) {
		t.Errorf("nested: %v", got.Sources)
	}
	env = envOf(home, map[string]string{"USERPROFILE": home}, map[string]string{"Documents": home + `\Docs\Inner`, "Desktop": home + `\Docs`},
		home+`\Docs\Inner`, home+`\Docs`)
	if got := suggest("windows", env); !reflect.DeepEqual(got.Sources, []string{home + `\Docs`}) {
		t.Errorf("nested, outer last: %v", got.Sources)
	}
	// A sibling with a shared prefix is not nested.
	env = envOf("/Users/u", nil, nil, "/Users/u/Documents", "/Users/u/Documents2")
	if got := suggest("darwin", env); len(got.Sources) != 1 {
		t.Errorf("sources %v", got.Sources)
	}
}

func TestSuggestNothing(t *testing.T) {
	for _, goos := range []string{"windows", "darwin", "linux"} {
		got := suggest(goos, envOf("/nowhere", map[string]string{"USERPROFILE": "/nowhere"}, nil))
		if got.Sources == nil || got.Excludes == nil || len(got.Sources) != 0 || len(got.Excludes) != 0 {
			t.Errorf("%s: %+v, want empty and not nil", goos, got)
		}
	}
	// A file is not a folder; no home gives nothing.
	env := envOf("/home/u", nil, nil)
	env.Stat = statOf(nil, "/home/u")
	if got := suggest("linux", env); len(got.Sources) != 0 {
		t.Errorf("a file: %v", got.Sources)
	}
	if got := suggest("linux", envOf("", nil, nil)); len(got.Sources) != 0 {
		t.Errorf("no home: %v", got.Sources)
	}
}

func TestBaseCachePatterns(t *testing.T) {
	env := envOf("/home/u", map[string]string{"LOCALAPPDATA": `C:\L`}, nil)
	if got := BaseCachePatterns("linux", env); !reflect.DeepEqual(got, []string{"/home/u/.cache", "/home/u/.local/share/Trash"}) {
		t.Errorf("linux base %v", got)
	}
	if got := CachePatterns("linux", env); len(got) != 4 || !reflect.DeepEqual(got[:2], BaseCachePatterns("linux", env)) {
		t.Errorf("linux all %v", got)
	}
	for _, goos := range []string{"windows", "darwin"} {
		if !reflect.DeepEqual(BaseCachePatterns(goos, env), CachePatterns(goos, env)) || len(CachePatterns(goos, env)) != 2 {
			t.Errorf("%s: base and all differ: %v %v", goos, BaseCachePatterns(goos, env), CachePatterns(goos, env))
		}
	}
	if got := CachePatterns("linux", Env{}); got == nil || len(got) != 0 {
		t.Errorf("no home: %v", got)
	}
}

// TestKnownFolderReal runs on Windows only: the three IDs resolve to
// existing directories.
func TestKnownFolderReal(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("known folders exist on Windows only")
	}
	for _, id := range []string{"Documents", "Desktop", "Pictures"} {
		p, err := knownFolder(id)
		if err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			t.Errorf("%s: %q is not a directory (%v)", id, p, err)
		}
	}
}

// TestSystemProfiles: a system install's client suggests every account's
// Documents, Desktop and Pictures, and their caches; the accounts are the
// folders of C:\Users with a profile (not Public or Default) or of /Users
// with a Library (not Shared).
func TestSystemProfiles(t *testing.T) {
	ent := func(names ...string) []fs.DirEntry {
		var out []fs.DirEntry
		for _, n := range names {
			out = append(out, fs.FileInfoToDirEntry(namedDir(n)))
		}
		return out
	}
	has := map[string]bool{`C:\Users\alex\NTUSER.DAT`: true, `C:\Users\sam\NTUSER.DAT`: true, `C:\Users\Default\NTUSER.DAT`: true,
		"/Users/alex/Library": true, "/Users/Shared/Library": true}
	stat := func(p string) (fs.FileInfo, error) {
		if has[p] || strings.HasSuffix(p, "Documents") || strings.HasSuffix(p, "Pictures") || strings.HasSuffix(p, "Desktop") {
			return fakeInfo{dir: true}, nil
		}
		return nil, fs.ErrNotExist
	}
	readDir := func(root string) ([]fs.DirEntry, error) {
		if root == `C:\Users` {
			return ent("alex", "Default", "Public", "sam", "nobody"), nil
		}
		return ent("alex", "Shared", ".localized"), nil
	}
	getenv := func(string) string { return "" }
	win := Profiles("windows", getenv, readDir, stat)
	if !slices.Equal(win, []string{`C:\Users\alex`, `C:\Users\sam`}) {
		t.Fatalf("windows profiles %v", win)
	}
	if mac := Profiles("darwin", getenv, readDir, stat); !slices.Equal(mac, []string{"/Users/alex"}) {
		t.Errorf("macOS profiles %v", mac)
	}
	env := Env{Stat: stat, Getenv: getenv, Home: `C:\Windows\system32\config\systemprofile`, Profiles: win}
	s := suggest("windows", env)
	want := []string{`C:\Users\alex\Documents`, `C:\Users\alex\Desktop`, `C:\Users\alex\Pictures`,
		`C:\Users\sam\Documents`, `C:\Users\sam\Desktop`, `C:\Users\sam\Pictures`}
	if !slices.Equal(s.Sources, want) || !slices.Contains(s.Excludes, `C:\Users\sam\AppData\Local\Temp`) {
		t.Errorf("suggestion %+v", s)
	}
	ps := Presets("windows", true, PresetEnv{Env: env, DataDir: `C:\ProgramData\bwf`})
	if ps[0].ID != "photos" || !slices.Equal(ps[0].Sources, []string{`C:\Users\alex\Pictures`, `C:\Users\sam\Pictures`}) {
		t.Errorf("photos preset %+v", ps[0])
	}
}

// namedDir is a directory's FileInfo with a name.
type namedDir string

func (n namedDir) Name() string     { return string(n) }
func (namedDir) Size() int64        { return 0 }
func (namedDir) Mode() fs.FileMode  { return fs.ModeDir }
func (namedDir) ModTime() time.Time { return time.Time{} }
func (namedDir) IsDir() bool        { return true }
func (namedDir) Sys() any           { return nil }

// TestWindowsTemplate: Windows' own folders are not a server's presets.
func TestWindowsTemplate(t *testing.T) {
	for p, want := range map[string]bool{`C:\Users\Default\Documents`: true, `C:\Users\All Users\Documents`: true,
		`C:\ProgramData\Documents`: true, `C:\Users\alex\Documents`: false, `C:\Users\Public\Documents`: false, `D:\Photos`: false} {
		if windowsTemplate(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}
