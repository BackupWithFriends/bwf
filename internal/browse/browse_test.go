package browse

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tree makes dirs and files (with sizes) under a temporary root.
func tree(t *testing.T, dirs []string, files map[string]int) string {
	t.Helper()
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for f, n := range files {
		if err := os.WriteFile(filepath.Join(root, f), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func names(l Listing) []string {
	var out []string
	for _, e := range l.Entries {
		out = append(out, e.Name)
	}
	return out
}

// TestListHidesDataDir: bwf's data folder is never an entry, a folder
// holding it is (marked), and listing it or inside it is refused.
func TestListHidesDataDir(t *testing.T) {
	root := tree(t, []string{"photos", "var/bwf/keys", "Docs"}, map[string]int{"a.txt": 3, "photos/p.jpg": 10})
	r := Rules{DataDir: filepath.Join(root, "var", "bwf")}
	l, err := List(root, r)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(l); !slices.Equal(got, []string{"Docs", "photos", "var"}) {
		t.Errorf("entries %v", got)
	}
	if l.Files != 1 {
		t.Errorf("files %d, want 1", l.Files)
	}
	for _, e := range l.Entries {
		if e.HoldsData != (e.Name == "var") || !e.Selectable {
			t.Errorf("entry %+v", e)
		}
	}
	l, err = List(filepath.Join(root, "var"), r)
	if err != nil || len(l.Entries) != 0 {
		t.Errorf("var: %v %v, want no entries", names(l), err)
	}
	for _, p := range []string{filepath.Join(root, "var", "bwf"), filepath.Join(root, "var", "bwf", "keys")} {
		if _, err := List(p, r); !errors.Is(err, ErrDataDir) {
			t.Errorf("List(%s): %v, want ErrDataDir", p, err)
		}
	}
}

// TestListSymlinks: a link to a folder is shown with its real path and
// cannot be ticked; a link into the data folder and a broken link are
// left out; listing through a link lists the real folder; a link to a
// file counts as a file.
func TestListSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need privileges on Windows")
	}
	root := tree(t, []string{"real/inner", "data"}, map[string]int{"f": 1})
	link := func(old, name string) {
		if err := os.Symlink(old, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	link(filepath.Join(root, "real"), "toreal")
	link(filepath.Join(root, "data"), "todata")
	link(filepath.Join(root, "missing"), "broken")
	link(filepath.Join(root, "f"), "tofile")
	r := Rules{DataDir: filepath.Join(root, "data")}
	l, err := List(root, r)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(l); !slices.Equal(got, []string{"real", "toreal"}) {
		t.Fatalf("entries %v", got)
	}
	if e := l.Entries[1]; e.Selectable || e.Link != filepath.Join(root, "real") {
		t.Errorf("link entry %+v", e)
	}
	if l.Files != 2 {
		t.Errorf("files %d, want 2 (f and the link to it)", l.Files)
	}
	l, err = List(filepath.Join(root, "toreal"), r)
	if err != nil || l.Path != filepath.Join(root, "real") || !slices.Equal(names(l), []string{"inner"}) {
		t.Errorf("through the link: %+v %v", l, err)
	}
	if _, err := List(filepath.Join(root, "todata"), r); !errors.Is(err, ErrDataDir) {
		t.Errorf("a link to the data folder: %v", err)
	}
}

// TestListRules: the set validation's path rules apply.
func TestListRules(t *testing.T) {
	root := tree(t, []string{"a"}, map[string]int{"file": 1})
	for _, p := range []string{"", "relative", root + "/a/../a", root + "/a/", "/x\x01y"} {
		if _, err := List(p, Rules{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("List(%q): %v, want ErrInvalid", p, err)
		}
	}
	if _, err := List(filepath.Join(root, "file"), Rules{}); !errors.Is(err, ErrNotDir) {
		t.Errorf("a file: %v", err)
	}
	if _, err := List(filepath.Join(root, "missing"), Rules{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if runtime.GOOS == "linux" {
		if _, err := List("/proc", Rules{}); !errors.Is(err, ErrSystem) {
			t.Errorf("/proc: %v", err)
		}
		l, err := List("/", Rules{})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names(l) {
			if n == "proc" || n == "sys" || n == "dev" || n == "run" {
				t.Errorf("/ lists %s", n)
			}
		}
		if l.Parent != "" {
			t.Errorf("parent of /: %q", l.Parent)
		}
	}
}

// TestListCap: at most MaxEntries folders.
func TestListCap(t *testing.T) {
	if testing.Short() {
		t.Skip("makes many folders")
	}
	root := t.TempDir()
	for i := range MaxEntries + 5 {
		if err := os.Mkdir(filepath.Join(root, "d"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l, err := List(root, Rules{})
	if err != nil || len(l.Entries) != MaxEntries || !l.Truncated {
		t.Errorf("%d entries, truncated %v, %v", len(l.Entries), l.Truncated, err)
	}
}

// TestWalk: bytes and files, the data folder and links not followed, and
// the caps.
func TestWalk(t *testing.T) {
	root := tree(t, []string{"a/b", "data"}, map[string]int{"a/x": 100, "a/b/y": 50, "z": 7, "data/secret": 1000})
	r := Rules{DataDir: filepath.Join(root, "data")}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(root, "data"), filepath.Join(root, "a", "link")); err != nil {
			t.Fatal(err)
		}
	}
	got := Walk(context.Background(), root, r, MaxFiles, nil)
	wantFiles := uint64(3)
	if runtime.GOOS != "windows" {
		wantFiles = 4 // the link counts as a file of no size
	}
	if got.State != SizeDone || got.Bytes != 157 || got.Files != wantFiles {
		t.Errorf("walk %+v, want done 157 bytes %d files", got, wantFiles)
	}
	if got := Walk(context.Background(), root, r, 2, nil); got.State != SizeCapped || got.Files != 2 {
		t.Errorf("file cap: %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := Walk(ctx, root, r, MaxFiles, nil); got.State != SizeCapped {
		t.Errorf("time cap: %+v", got)
	}
	if got := Walk(context.Background(), filepath.Join(root, "missing"), r, MaxFiles, nil); got.State != SizeError {
		t.Errorf("missing: %+v", got)
	}
}

// TestWalkParent: a folder that holds no file of its own counts the files
// of the folders inside it (a home folder with Documents and Pictures).
func TestWalkParent(t *testing.T) {
	root := tree(t, []string{"Desktop", "Documents", "Pictures/2026"}, map[string]int{"Documents/a": 150, "Documents/b": 150, "Pictures/2026/c": 300})
	r := Rules{DataDir: filepath.Join(t.TempDir(), "data")}
	parent := Walk(context.Background(), root, r, MaxFiles, nil)
	var bytes, files uint64
	for _, d := range []string{"Desktop", "Documents", "Pictures"} {
		c := Walk(context.Background(), filepath.Join(root, d), r, MaxFiles, nil)
		bytes, files = bytes+c.Bytes, files+c.Files
	}
	if parent.State != SizeDone || parent.Bytes != 600 || parent.Files != 3 || parent.Bytes != bytes || parent.Files != files {
		t.Errorf("parent %+v, children %d bytes in %d files", parent, bytes, files)
	}
}

// TestSizer: a count starts on the first Get, its result is cached, a
// data folder path is an error, and the cache expires.
func TestSizer(t *testing.T) {
	root := tree(t, []string{"a", "data"}, map[string]int{"a/x": 10})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSizer(ctx, Rules{DataDir: filepath.Join(root, "data")}, nil)
	now := time.Now()
	s.now = func() time.Time { return now }
	p := filepath.Join(root, "a")
	if got := s.Get(p); got.State != SizeCounting {
		t.Errorf("first Get: %+v", got)
	}
	var got Size
	for range 200 {
		if got = s.Get(p); got.State == SizeDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.State != SizeDone || got.Bytes != 10 || got.Files != 1 {
		t.Fatalf("after the count: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "y"), make([]byte, 5), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(p); got.Bytes != 10 {
		t.Errorf("cached: %+v", got)
	}
	now = now.Add(CacheFor + time.Minute)
	if got := s.Get(p); got.State != SizeCounting {
		t.Errorf("expired: %+v", got)
	}
	if got := s.Get(filepath.Join(root, "data")); got.State != SizeError {
		t.Errorf("data folder: %+v", got)
	}
}

func TestSum(t *testing.T) {
	got := Sum([]Size{{State: SizeDone, Bytes: 1, Files: 1}, {State: SizeCapped, Bytes: 2, Files: 2}})
	if got.State != SizeCapped || got.Bytes != 3 || got.Files != 3 {
		t.Errorf("%+v", got)
	}
	if got := Sum([]Size{{State: SizeCapped}, {State: SizeCounting}}); got.State != SizeCounting {
		t.Errorf("%+v", got)
	}
}

const mountinfo = `22 1 0:21 / / rw,relatime - overlay overlay rw,lowerdir=/x
23 22 0:22 / /proc rw - proc proc rw
24 22 0:23 / /dev rw - tmpfs tmpfs rw
30 22 8:1 /var/lib/docker/volumes/bwf-data/_data /data rw - ext4 /dev/sda1 rw
31 22 8:1 /srv/photos /srv/photos ro - ext4 /dev/sda1 rw
32 22 8:1 /var/lib/docker/containers/x/hosts /etc/hosts rw - ext4 /dev/sda1 rw
33 22 0:40 / /mnt/tank rw - zfs tank rw
34 22 8:2 /music /media/My\040Music ro - btrfs /dev/sdb rw
`

func TestParseMountInfo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linux server or container (mount table, Unix paths); Windows places are tested on their own")
	}
	var binds []string
	for _, m := range parseMountInfo(strings.NewReader(mountinfo)) {
		if m.bind {
			binds = append(binds, m.point)
		}
	}
	want := []string{"/data", "/srv/photos", "/mnt/tank", "/media/My Music"}
	if !slices.Equal(binds, want) {
		t.Errorf("bind mounts %v, want %v", binds, want)
	}
}

type fakeFI struct{ dir bool }

func (f fakeFI) Name() string       { return "" }
func (f fakeFI) Size() int64        { return 0 }
func (f fakeFI) Mode() fs.FileMode  { return map[bool]fs.FileMode{true: fs.ModeDir}[f.dir] }
func (f fakeFI) ModTime() time.Time { return time.Time{} }
func (f fakeFI) IsDir() bool        { return f.dir }
func (f fakeFI) Sys() any           { return nil }

func fakeEnv(exist ...string) PlaceEnv {
	return PlaceEnv{
		GOOS: "linux",
		Stat: func(p string) (fs.FileInfo, error) {
			if slices.Contains(exist, p) {
				return fakeFI{dir: true}, nil
			}
			return nil, fs.ErrNotExist
		},
		Glob: func(pat string) ([]string, error) {
			var out []string
			for _, p := range exist {
				if ok, _ := filepath.Match(pat, p); ok {
					out = append(out, p)
				}
			}
			return out, nil
		},
		MountInfo: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(mountinfo)), nil },
	}
}

func paths(ps []Place) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Path)
	}
	return out
}

// TestPlacesServer: the NAS places that exist, in order; in a container
// the mounted folders too, never the data folder.
func TestPlacesServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linux server or container (mount table, Unix paths); Windows places are tested on their own")
	}
	env := fakeEnv("/volume2", "/volume1", "/mnt/user", "/mnt/tank", "/srv", "/home", "/data", "/srv/photos", "/media/My Music")
	env.DataDir = "/data"
	got := paths(Places(env))
	want := []string{"/volume1", "/volume2", "/mnt/user", "/mnt/tank", "/srv", "/home"}
	if !slices.Equal(got, want) {
		t.Errorf("places %v, want %v", got, want)
	}
	env.InContainer = true
	got = paths(Places(env))
	want = append(want, "/srv/photos", "/media/My Music")
	if !slices.Equal(got, want) {
		t.Errorf("in a container: %v, want %v", got, want)
	}
	env = fakeEnv("/srv", "/data")
	env.DataDir = "/var/lib/bwf"
	if got := paths(Places(env)); !slices.Equal(got, []string{"/srv", "/data"}) {
		t.Errorf("a plain server: %v", got)
	}
}

// TestPlacesClient: home, the known folders and the disk.
func TestPlacesClient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a Linux server or container (mount table, Unix paths); Windows places are tested on their own")
	}
	env := fakeEnv("/home/alex", "/home/alex/Documents", "/home/alex/Pictures", "/")
	env.Device, env.Home = true, "/home/alex"
	got := paths(Places(env))
	want := []string{"/home/alex", "/home/alex/Documents", "/home/alex/Pictures", "/"}
	if !slices.Equal(got, want) {
		t.Errorf("places %v, want %v", got, want)
	}
}

// TestPlacesWindowsMacServer: a Windows or macOS server, and a system
// install's client (contracts §35.7), see every account's folders and the
// disks (on macOS the volumes, not the system volume's own entry).
func TestPlacesWindowsMacServer(t *testing.T) {
	env := fakeEnv(`C:\Users`, `C:\`, `D:\`, `C:\Users\alex`)
	env.GOOS = "windows"
	want := []string{`C:\Users`, `C:\`, `D:\`}
	if got := paths(Places(env)); !slices.Equal(got, want) {
		t.Errorf("windows server: %v", got)
	}
	env.Device, env.SystemInstall, env.Home = true, true, `C:\Windows\system32\config\systemprofile`
	if got := paths(Places(env)); !slices.Equal(got, want) {
		t.Errorf("windows system client: %v", got)
	}
	env.SystemInstall, env.Home = false, `C:\Users\alex`
	if got := paths(Places(env)); slices.Contains(got, `C:\Users`) {
		t.Errorf("a per-user client lists every account: %v", got)
	}
	if runtime.GOOS == "windows" {
		return // the macOS paths below are not absolute on Windows
	}
	env = fakeEnv("/Users", "/Volumes/Photos", "/Volumes/Backup")
	env.GOOS = "darwin"
	if got := paths(Places(env)); !slices.Equal(got, []string{"/Users", "/Volumes/Backup", "/Volumes/Photos"}) {
		t.Errorf("macOS server: %v", got)
	}
}
