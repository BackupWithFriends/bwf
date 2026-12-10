package restic

import (
	"os"
	"path/filepath"
	"testing"
)

// TestIsProgram: on Windows a regular .exe file is a program whatever its
// mode bits (Go reports 0666 for every file there; the first real Windows
// test refused the bundled restic.exe); elsewhere the execute bits decide.
func TestIsProgram(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, mode os.FileMode) (os.FileInfo, string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi, p
	}
	exeFI, exe := write("restic.exe", 0o666)
	txtFI, txt := write("restic.txt", 0o666)
	runFI, run := write("restic", 0o755)
	plainFI, plain := write("plain", 0o644)
	// Windows has no execute bits to write: the Linux cases get the mode
	// they would have there.
	runFI, plainFI = withMode{runFI, 0o755}, withMode{plainFI, 0o644}
	dirFI, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		fi   os.FileInfo
		path string
		goos string
		want bool
	}{
		{"windows .exe without execute bits", exeFI, exe, "windows", true},
		{"windows .EXE in capitals", exeFI, filepath.Join(dir, "RESTIC.EXE"), "windows", true},
		{"windows not .exe", txtFI, txt, "windows", false},
		{"windows directory", dirFI, dir + ".exe", "windows", false},
		{"linux with execute bits", runFI, run, "linux", true},
		{"linux without execute bits", plainFI, plain, "linux", false},
		{"linux directory", dirFI, dir, "linux", false},
	}
	for _, c := range cases {
		if got := isProgram(c.fi, c.path, c.goos); got != c.want {
			t.Errorf("%s: isProgram = %v, want %v", c.name, got, c.want)
		}
	}
}

// withMode is a FileInfo of a regular file with the given permissions.
type withMode struct {
	os.FileInfo
	perm os.FileMode
}

func (w withMode) Mode() os.FileMode { return w.perm }
