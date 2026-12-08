package localapi

import (
	"path/filepath"
	"testing"
)

// TestResolveSocket checks the order of contracts §11.4 and §26.4: the
// socket flag, BWF_SOCKET, the data flag, BWF_DATA, the default
// directory.
func TestResolveSocket(t *testing.T) {
	def, derr := DefaultDataDir()
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	all := map[string]string{"BWF_SOCKET": "/env/s.sock", "BWF_DATA": "/env/data"}
	for _, tc := range []struct {
		name         string
		socket, data string
		env          map[string]string
		want         string
	}{
		{"flag first", "/flag/s.sock", "/flag/data", all, "/flag/s.sock"},
		{"variable second", "", "/flag/data", all, "/env/s.sock"},
		{"data flag third", "", "/flag/data", map[string]string{"BWF_DATA": "/env/data"}, filepath.Join("/flag/data", SocketName)},
		{"data variable fourth", "", "", map[string]string{"BWF_DATA": "/env/data"}, filepath.Join("/env/data", SocketName)},
		{"relative kept", "rel/s.sock", "", nil, "rel/s.sock"},
	} {
		got, err := ResolveSocket(tc.socket, tc.data, env(tc.env))
		if err != nil || got != tc.want {
			t.Errorf("%s: ResolveSocket = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if derr != nil {
		t.Skip("no default data directory here:", derr)
	}
	got, err := ResolveSocket("", "", env(nil))
	if err != nil || got != DefaultSocketPath(def) {
		t.Errorf("default: ResolveSocket = %q, %v; want %q", got, err, DefaultSocketPath(def))
	}
}
