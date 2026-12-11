package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// TestRestoredAs: a backed-up folder goes under the target by its own
// name, on Windows and elsewhere.
func TestRestoredAs(t *testing.T) {
	for _, c := range []struct{ target, src, want string }{
		{`C:\Users\me\Desktop\r`, `C:\Users\me\Documents`, `C:\Users\me\Desktop\r\Documents`},
		{`C:\r\`, `D:\`, `C:\r\D`},
		{`C:\r`, `/C/iisdata`, `C:\r\iisdata`},
		{"/restore", "/home/me/Documents/", "/restore/Documents"},
	} {
		if got := restoredAs(c.target, c.src); got != c.want {
			t.Errorf("restoredAs(%q, %q) = %q, want %q", c.target, c.src, got, c.want)
		}
	}
	if e := restoreExampleFor("windows"); e.At != `C:\restore\Documents` {
		t.Errorf("windows example: %+v", e)
	}
	if e := restoreExampleFor("linux"); e.At != "/restore/Documents" {
		t.Errorf("linux example: %+v", e)
	}
}

// TestFormFolders: a destination equal to its default follows the
// target; a changed one is the folder's own; an empty one leaves it out.
func TestFormFolders(t *testing.T) {
	v := url.Values{
		"folder":  {"/a/one", "/a/two", "/a/three"},
		"default": {"/r/one", "/r/two", "/r/three"},
		"dest":    {"/r/one", " /elsewhere ", ""},
	}
	r, _ := http.NewRequest(http.MethodPost, "/", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ParseForm()
	rows, dests := formFolders(r)
	if len(rows) != 3 || rows[1].To != "/elsewhere" {
		t.Errorf("rows %+v", rows)
	}
	if want := map[string]string{"/a/two": "/elsewhere", "/a/three": ""}; !reflect.DeepEqual(dests, want) {
		t.Errorf("dests %v, want %v", dests, want)
	}
}

func TestRestoreClashes(t *testing.T) {
	got := restoreClashes("C:\\a\\data\nD:\\b\\data\n")
	if len(got) != 1 || got[0] != `C:\a\data and D:\b\data have the same name: a restore calls the second one "data (2)".` {
		t.Errorf("%q", got)
	}
	if got := restoreClashes([]string{"/srv/a", "/srv/b"}); got != nil {
		t.Errorf("no clash: %q", got)
	}
	s := plainEnv(t).srv
	p := s.newPage(nil, "t", "")
	p.Data = deviceBackupData{Sources: "/x/data\n/y/data", Every: "1d", Choices: []string{"1d"}}
	rec := httptest.NewRecorder()
	s.render(rec, 200, "device_backup.html", p)
	if !strings.Contains(rec.Body.String(), `class="warning-text restore-clash"`) {
		t.Error("the backup page does not warn about the clash")
	}
}
