package main

import (
	"bytes"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// fakeNetsh records the command lines and fails those whose verb ("add",
// "delete", "show") is in fail.
type fakeNetsh struct {
	lines []string
	fail  map[string]bool
}

func (f *fakeNetsh) run(args []string) ([]byte, error) {
	f.lines = append(f.lines, strings.Join(args, " "))
	if f.fail[args[3]] {
		return []byte("No rules match the specified criteria."), errors.New("exit status 1")
	}
	return []byte("Ok."), nil
}

// TestFirewall: the netsh command lines of contracts §35.6, add and
// remove idempotent, and exit 2 off Windows or for a usage error.
func TestFirewall(t *testing.T) {
	const exe = `C:\Program Files\bwf\bwfd.exe`
	const (
		del  = `netsh advfirewall firewall delete rule name="bwf (bwfd)"`
		add  = `netsh advfirewall firewall add rule name="bwf (bwfd)" dir=in action=allow program="C:\Program Files\bwf\bwfd.exe" protocol=UDP profile=any`
		show = `netsh advfirewall firewall show rule name="bwf (bwfd)"`
	)
	for _, tc := range []struct {
		name  string
		goos  string
		args  []string
		fail  map[string]bool
		code  int
		lines []string
		err   string
	}{
		{"add", "windows", []string{"add"}, nil, 0, []string{del, add}, ""},
		{"add, none to delete", "windows", []string{"add"}, map[string]bool{"delete": true}, 0, []string{del, add}, ""},
		{"add fails", "windows", []string{"add"}, map[string]bool{"add": true}, 1, []string{del, add}, "bwfd: firewall add: netsh: exit status 1"},
		{"remove", "windows", []string{"remove"}, nil, 0, []string{del}, ""},
		{"remove, none there", "windows", []string{"remove"}, map[string]bool{"delete": true, "show": true}, 0, []string{del, show}, ""},
		{"remove fails", "windows", []string{"remove"}, map[string]bool{"delete": true}, 1, []string{del, show}, "bwfd: firewall remove: netsh"},
		{"linux", "linux", []string{"add"}, nil, 2, nil, "bwfd: firewall is for Windows"},
		{"darwin", "darwin", []string{"remove"}, nil, 2, nil, "bwfd: firewall is for Windows"},
		{"no verb", "windows", nil, nil, 2, nil, firewallUsage},
		{"other verb", "windows", []string{"open"}, nil, 2, nil, firewallUsage},
		{"two verbs", "windows", []string{"add", "remove"}, nil, 2, nil, firewallUsage},
	} {
		f := &fakeNetsh{fail: tc.fail}
		var stderr bytes.Buffer
		fw := firewall{exe: func() (string, error) { return exe, nil }, netsh: f.run}
		if code := firewallMain(tc.goos, tc.args, &stderr, fw); code != tc.code {
			t.Errorf("%s: exit %d, want %d (%s)", tc.name, code, tc.code, stderr.String())
		}
		if !reflect.DeepEqual(f.lines, tc.lines) {
			t.Errorf("%s: netsh ran\n%q\nwant\n%q", tc.name, f.lines, tc.lines)
		}
		if tc.err == "" && stderr.Len() > 0 || !strings.Contains(stderr.String(), tc.err) {
			t.Errorf("%s: stderr %q, want %q", tc.name, stderr.String(), tc.err)
		}
	}
}

// TestFirewallCommand: "bwfd firewall" is a subcommand, before the flags
// (which take no argument); off Windows it exits 2.
func TestFirewallCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("off Windows only")
	}
	var stderr bytes.Buffer
	if code := run([]string{"firewall", "add"}, env(nil), &stderr); code != 2 || !strings.Contains(stderr.String(), "firewall is for Windows") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}
