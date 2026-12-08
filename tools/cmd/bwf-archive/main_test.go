package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// tree makes a small source tree: an executable, a plain file, a nested
// file; with deliberately odd modes and times, which must not matter.
func tree(t *testing.T, mtime time.Time) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]os.FileMode{"bwfd": 0o700, "LICENSE": 0o600, "sub/notes.txt": 0o664}
	for name, mode := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("content of "+name), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func build(t *testing.T, format, src string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "a."+format)
	if err := run([]string{"-format", format, "-o", out, "-prefix", "top", "-mtime", "1700000000", src}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestDeterministic: two trees with the same names and contents but
// other modes (within the executable rule) and times give the same
// bytes, for both formats.
func TestDeterministic(t *testing.T) {
	a := tree(t, time.Unix(1, 0))
	b := tree(t, time.Now())
	os.Chmod(filepath.Join(b, "bwfd"), 0o755)
	os.Chmod(filepath.Join(b, "LICENSE"), 0o644)
	for _, f := range []string{"tar.gz", "zip"} {
		if !bytes.Equal(build(t, f, a), build(t, f, b)) {
			t.Errorf("%s: archives differ", f)
		}
	}
}

// TestTarGz: sorted names under the prefix, modes 0755/0644, owner 0
// with empty names, the given time, USTAR, and a gzip header with no
// name and no time.
func TestTarGz(t *testing.T) {
	raw := build(t, "tar.gz", tree(t, time.Now()))
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if gz.Name != "" || !gz.ModTime.IsZero() || gz.OS != 255 {
		t.Errorf("gzip header %+v", gz.Header)
	}
	tr := tar.NewReader(gz)
	want := []struct {
		name string
		mode int64
	}{{"top/", 0o755}, {"top/LICENSE", 0o644}, {"top/bwfd", 0o755}, {"top/sub/", 0o755}, {"top/sub/notes.txt", 0o644}}
	for i := 0; ; i++ {
		h, err := tr.Next()
		if err == io.EOF {
			if i != len(want) {
				t.Errorf("%d entries, want %d", i, len(want))
			}
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if i >= len(want) || h.Name != want[i].name || h.Mode != want[i].mode {
			t.Fatalf("entry %d: %s %o", i, h.Name, h.Mode)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || h.ModTime.Unix() != 1700000000 || h.Format != tar.FormatUSTAR {
			t.Errorf("%s: header %+v", h.Name, h)
		}
	}
}

// TestZip: deflated files, the Unix mode in the external attributes, no
// extra fields (no extended timestamp).
func TestZip(t *testing.T) {
	raw := build(t, "zip", tree(t, time.Now()))
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"top/", "top/LICENSE", "top/bwfd", "top/sub/", "top/sub/notes.txt"}
	if len(zr.File) != len(names) {
		t.Fatalf("%d entries", len(zr.File))
	}
	for i, f := range zr.File {
		if f.Name != names[i] || len(f.Extra) != 0 {
			t.Errorf("entry %d: %s extra %x", i, f.Name, f.Extra)
		}
		perm := f.Mode().Perm()
		switch f.Name {
		case "top/bwfd", "top/", "top/sub/":
			if perm != 0o755 {
				t.Errorf("%s mode %v", f.Name, f.Mode())
			}
		default:
			if perm != 0o644 || f.Method != zip.Deflate {
				t.Errorf("%s mode %v method %d", f.Name, f.Mode(), f.Method)
			}
		}
		if f.Modified.Year() != 2023 {
			t.Errorf("%s time %v", f.Name, f.Modified)
		}
	}
}

// TestRefusesLinks: a symbolic link is refused, not followed.
func TestRefusesLinks(t *testing.T) {
	src := tree(t, time.Now())
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "link")); err != nil {
		t.Skip("no symlinks:", err)
	}
	out := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := run([]string{"-format", "tar.gz", "-o", out, "-prefix", "top", "-mtime", "0", src}); err == nil {
		t.Fatal("a link was archived")
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a partial archive was left")
	}
}
