package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// TestZipMember: one member of a zip archive is copied, mode 0755; a
// missing member fails and leaves nothing. (bzip2 has no writer in the
// standard library; that path is exercised by every release build.)
func TestZipMember(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "r.zip")
	f, _ := os.Create(in)
	zw := zip.NewWriter(f)
	w, _ := zw.Create("restic_0.18.1_windows_amd64.exe")
	w.Write([]byte("MZ program"))
	zw.Close()
	f.Close()

	out := filepath.Join(dir, "restic.exe")
	if err := run([]string{"-o", out, "-member", "restic_0.18.1_windows_amd64.exe", in}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	fi, _ := os.Stat(out)
	if string(b) != "MZ program" || fi.Mode().Perm() != 0o755 {
		t.Errorf("%q %v", b, fi.Mode())
	}
	missing := filepath.Join(dir, "other")
	if err := run([]string{"-o", missing, "-member", "nope.exe", in}); err == nil {
		t.Error("a missing member was accepted")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("output left after a failure")
	}
	if err := run([]string{"-o", out, in}); err == nil {
		t.Error("a zip without -member was accepted")
	}
}
