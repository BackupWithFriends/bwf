package daemon

// Paths inside a device's snapshots (contracts §24.9.6): the listing and
// the restore accept restic's snapshot form ("/C/Users/x" for a Windows
// drive) on every OS, and native Windows paths on Windows.

import (
	"slices"
	"testing"
)

func TestRestoreIncludes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		in      string
		windows bool
		want    string // "" means refused
	}{
		{"unix path", "/home/a/notes.txt", false, "/home/a/notes.txt"},
		{"unix path, cleaned", "/home/a/../a/./notes.txt", false, "/home/a/notes.txt"},
		{"unix glob characters escaped", "/home/a/[x]*?.txt", false, `/home/a/\[x\]\*\?.txt`},
		{"unix backslash is a name character", `/home/a/b\c`, false, `/home/a/b\\c`},
		{"unix relative refused", "home/a", false, ""},
		{"unix native drive path refused", `C:\Users\a`, false, ""},
		{"windows snapshot form from the web UI", "/C/Users/a/notes.txt", true, "/C/Users/a/notes.txt"},
		{"windows native path", `C:\Users\a\notes.txt`, true, "/C/Users/a/notes.txt"},
		{"windows lower-case drive", `c:\Users\a`, true, "/C/Users/a"},
		{"windows drive root", `D:\`, true, "/D"},
		{"windows bracket as a class", "/C/Users/a/[1].txt", true, "/C/Users/a/[[]1].txt"},
		{"windows relative refused", `Users\a`, true, ""},
		{"windows drive-relative refused", `C:Users`, true, ""},
		{"control character refused", "/home/a\nb", false, ""},
		{"empty refused", "", true, ""},
	} {
		got, err := restoreIncludes([]string{c.in}, c.windows)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%s: %q accepted as %q, want refused", c.name, c.in, got)
		case c.want != "" && err != nil:
			t.Errorf("%s: %q refused: %v", c.name, c.in, err)
		case c.want != "" && !slices.Equal(got, []string{c.want}):
			t.Errorf("%s: %q gave %q, want %q", c.name, c.in, got, c.want)
		}
	}
	// The listing uses the same rule.
	for _, w := range []bool{false, true} {
		if p, ok := snapshotPath("/C/Users/a", w); !ok || p != "/C/Users/a" {
			t.Errorf("windows=%v: snapshotPath(/C/Users/a) = %q, %v", w, p, ok)
		}
	}
}
