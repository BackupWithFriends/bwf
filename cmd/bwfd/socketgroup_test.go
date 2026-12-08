package main

import (
	"errors"
	"io"
	"os"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// fakeGroups is a group table for parseSocketGroup.
type fakeGroups map[string]int

func (f fakeGroups) LookupGroup(name string) (int, error) {
	if gid, ok := f[name]; ok {
		return gid, nil
	}
	return 0, user.UnknownGroupError(name)
}

func (f fakeGroups) LookupGroupID(id string) (int, error) {
	for _, gid := range f {
		if strconv.Itoa(gid) == id {
			return gid, nil
		}
	}
	return 0, user.UnknownGroupIdError(id)
}

// TestParseSocketGroup: the checks of contracts §27.4.1, each named in
// its error: Windows refused, an unknown name, a numeric id, the socket
// inside the (private) data directory refused, and the error naming the
// flag or the variable.
func TestParseSocketGroup(t *testing.T) {
	groups := fakeGroups{"bwf": 973}
	cases := []struct {
		name, goos, value, src, data, socket string
		gid                                  int
		err                                  string
	}{
		{"name", "linux", "bwf", "flag", "/var/lib/bwf", "/run/bwf/bwfd.sock", 973, ""},
		{"numeric id", "linux", "973", "env", "/var/lib/bwf", "/run/bwf/bwfd.sock", 973, ""},
		{"darwin works too", "darwin", "bwf", "flag", "/d", "/s/bwfd.sock", 973, ""},
		{"windows", "windows", "bwf", "flag", `C:\d`, `C:\s\bwfd.sock`, 0, "--socket-group: --socket-group is not supported on Windows"},
		{"unknown name", "linux", "nosuch", "flag", "/d", "/s/x.sock", 0, "--socket-group: group nosuch not found in /etc/group: give its numeric id instead"},
		{"unknown name (env)", "linux", "nosuch", "env", "/d", "/s/x.sock", 0, "BWF_SOCKET_GROUP (env): group nosuch not found in /etc/group"},
		{"unknown id", "linux", "4242", "flag", "/d", "/s/x.sock", 0, "--socket-group: no group with id 4242"},
		{"default socket", "linux", "bwf", "flag", "/var/lib/bwf", "", 0, "a group-readable socket must be outside the data directory (which is private); give --socket too, for example /run/bwf/bwfd.sock"},
		{"socket inside", "linux", "bwf", "flag", "/var/lib/bwf", "/var/lib/bwf/sub/bwfd.sock", 0, "must be outside the data directory"},
		{"socket inside, unclean", "linux", "bwf", "env", "/var/lib/bwf/", "/var/lib/x/../bwf/bwfd.sock", 0, "BWF_SOCKET_GROUP (env): a group-readable socket must be outside"},
		{"sibling with the same prefix", "linux", "bwf", "flag", "/var/lib/bwf", "/var/lib/bwf2/bwfd.sock", 973, ""},
		{"socket named like ..x", "linux", "bwf", "flag", "/d", "/d/..x", 0, "must be outside the data directory"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.goos != "windows" && runtime.GOOS == "windows" {
				t.Skip("Unix paths")
			}
			g, err := parseSocketGroup(c.goos, c.value, c.src, c.data, c.socket, groups)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g.GID != c.gid || g.Name != c.value {
				t.Fatalf("group = %+v", g)
			}
		})
	}
}

// TestSocketGroupFlags: --socket-group over BWF_SOCKET_GROUP, the real
// group lookup with the test process's own group (by id and by name),
// and no group at all by default (contracts §27.4.1).
func TestSocketGroupFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no socket group on Windows")
	}
	gid := os.Getgid()
	id := strconv.Itoa(gid)
	base := map[string]string{"BWF_DATA": "/var/lib/bwf-test", "BWF_SOCKET": "/run/bwf-test/bwfd.sock"}

	cfg, _, err := parseConfig(nil, env(base), io.Discard)
	if err != nil || cfg.SocketGroup != nil {
		t.Fatalf("default: %v %+v", err, cfg.SocketGroup)
	}

	withEnv := map[string]string{"BWF_SOCKET_GROUP": "no-such-group-bwf-test"}
	for k, v := range base {
		withEnv[k] = v
	}
	// The variable alone: its error names it.
	if _, _, err := parseConfig(nil, env(withEnv), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "BWF_SOCKET_GROUP (env): group no-such-group-bwf-test not found") {
		t.Fatalf("env: %v", err)
	}
	// The flag wins over the variable.
	cfg, _, err = parseConfig([]string{"--socket-group", id}, env(withEnv), io.Discard)
	if err != nil || cfg.SocketGroup == nil || cfg.SocketGroup.GID != gid {
		t.Fatalf("flag over env: %v %+v", err, cfg.SocketGroup)
	}
	// By name, when the group has one.
	if g, err := user.LookupGroupId(id); err == nil {
		cfg, _, err = parseConfig([]string{"--socket-group", g.Name}, env(base), io.Discard)
		if err != nil || cfg.SocketGroup == nil || cfg.SocketGroup.GID != gid || cfg.SocketGroup.Name != g.Name {
			t.Fatalf("by name %s: %v %+v", g.Name, err, cfg.SocketGroup)
		}
	}
	// An empty variable means none.
	withEnv["BWF_SOCKET_GROUP"] = " "
	if cfg, _, err := parseConfig(nil, env(withEnv), io.Discard); err != nil || cfg.SocketGroup != nil {
		t.Fatalf("empty: %v %+v", err, cfg.SocketGroup)
	}
	// The run exits 2 on a bad group, before the data directory is touched.
	dir := t.TempDir() + "/never-made"
	code := run([]string{"--data", dir, "--socket-group", "no-such-group-bwf-test", "--socket", t.TempDir() + "/s.sock"},
		func(string) string { return "" }, io.Discard)
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the data directory was made: %v", err)
	}
}
