package web

import "testing"

// TestRestoredUnder: restic's layout under the target, also for Windows
// paths (the restore page once showed "C:\tC:\Users\me", found in the
// Windows VM, where restic made C:\t\C\Users\me).
func TestRestoredUnder(t *testing.T) {
	for _, c := range []struct{ target, src, want string }{
		{`C:\Users\me\Desktop\r`, `C:\Users\me\Documents`, `C:\Users\me\Desktop\r\C\Users\me\Documents`},
		{`C:\r\`, `D:\data`, `C:\r\D\data`},
		{`C:\r`, `/C/Users/me/a.txt`, `C:\r\C\Users\me\a.txt`},
		{"/restore", "/home/me/notes.txt", "/restore/home/me/notes.txt"},
		{"/restore/", "/srv", "/restore/srv"},
	} {
		if got := restoredUnder(c.target, c.src); got != c.want {
			t.Errorf("restoredUnder(%q, %q) = %q, want %q", c.target, c.src, got, c.want)
		}
	}
	if e := restoreExampleFor("windows"); e.At != `C:\restore\C\Users\me\notes.txt` {
		t.Errorf("windows example: %+v", e)
	}
	if e := restoreExampleFor("linux"); e.At != "/restore/home/me/notes.txt" {
		t.Errorf("linux example: %+v", e)
	}
}
