package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bwf/bwf/internal/daemon"
	"github.com/bwf/bwf/internal/localapi"
	"github.com/bwf/bwf/internal/pairing"
)

// Owner follow-ups after laptop app slice 1 (contracts §25), CLI side.

// TestDeviceAddCLIDefaults: without --to, --all-friends or --home-only a
// non-interactive add is home only and says how to add friends; --quota
// and the box's default limit (contracts §25.2, §25.3).
func TestDeviceAddCLIDefaults(t *testing.T) {
	rv := testRendezvous(t)
	socket, _ := startDaemonWith(t, func(c *daemon.Config) {
		c.Rendezvous = rv
		c.EnrolKDF = &pairing.EnrolKDFParams{Time: 1, MemoryKiB: 64, Threads: 1}
	})
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "device", "add", "Laptop A", "--no-wait")
	if code != 0 || !strings.Contains(out, "Copies: home only.") || !strings.Contains(out, `bwf set edit "Laptop A" --to FRIEND`) ||
		!strings.Contains(out, "Storage limit: none.") {
		t.Fatalf("device add: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "", "device", "add", "Laptop B", "--quota", "5G", "--no-wait")
	if code != 0 || !strings.Contains(out, "Storage limit: 5 GB.") {
		t.Fatalf("device add --quota: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "", "settings", "--device-default-quota", "10G")
	if code != 0 || !strings.Contains(out, "new device limit 10 GB") {
		t.Fatalf("settings --device-default-quota: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "", "device", "add", "Laptop C", "--no-wait")
	if code != 0 || !strings.Contains(out, "Storage limit: 10 GB.") {
		t.Fatalf("device add with the default: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "device", "list")
	if code != 0 || !strings.Contains(out, "copies: home only") || !strings.Contains(out, "limit: 10 GB") {
		t.Fatalf("device list: %d %q", code, out)
	}
	if code, _, errs := runCLI(t, env, "", "device", "add", "Laptop D", "--quota", "lots", "--no-wait"); code != 2 {
		t.Fatalf("a bad --quota: %d %q", code, errs)
	}
	// --to sends only the friend list: the box judges the friend, and
	// does not refuse the request for naming two choices (found in the
	// first real test, where every --to was refused).
	code, out, errs = runCLI(t, env, "", "device", "add", "Laptop E", "--to", "Nobody", "--no-wait")
	if code == 0 || strings.Contains(errs, "give one of") || !strings.Contains(errs, "Nobody") {
		t.Fatalf("device add --to an unknown friend: %d %q %q", code, out, errs)
	}
}

// TestPickFriends: the answer to "copy to which friends?".
func TestPickFriends(t *testing.T) {
	ps := []localapi.Partner{{ID: "id-bob", Name: "Bob"}, {ID: "id-carol", Name: "Carol Smith"}}
	for _, c := range []struct {
		line    string
		ids     []string
		unknown string
	}{
		{"", nil, ""},
		{"bob", []string{"id-bob"}, ""},
		{" carol smith , BOB, bob", []string{"id-carol", "id-bob"}, ""},
		{"Bob, Dave", nil, "Dave"},
	} {
		ids, unknown := pickFriends(c.line, ps)
		if !slices.Equal(ids, c.ids) || unknown != c.unknown {
			t.Errorf("pickFriends(%q) = %v, %q", c.line, ids, unknown)
		}
	}
}

// TestBackupWindowCLI: bwf backup edit --window sets the device's window;
// bwf backup show prints it (contracts §25.5).
func TestBackupWindowCLI(t *testing.T) {
	socket, _ := startDaemonWith(t, func(c *daemon.Config) { c.Mode = "device" })
	env := map[string]string{"BWF_SOCKET": socket}
	code, out, errs := runCLI(t, env, "", "backup", "edit", "--window", "22:00-06:00")
	if code != 0 || !strings.Contains(out, "every day, starting between 22:00 and 06:00") {
		t.Fatalf("backup edit --window: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "backup")
	if code != 0 || !strings.Contains(out, "starting between 22:00 and 06:00") {
		t.Fatalf("backup show: %d %q", code, out)
	}
	for _, bad := range []string{"22:00", "08:00-21:00", "8:00-9:00"} {
		if code, _, errs := runCLI(t, env, "", "backup", "edit", "--window", bad); code != 2 {
			t.Errorf("--window %q: %d %q", bad, code, errs)
		}
	}
	if code, _, _ := runCLI(t, env, "", "backup", "edit", "--window", "10:00-11:00", "--at", "10:00"); code != 2 {
		t.Error("--window with --at accepted")
	}
	// A window as long as the interval: the daemon refuses it.
	if code, _, errs := runCLI(t, env, "", "backup", "edit", "--every", "6h", "--window", "00:00-06:00"); code != 1 {
		t.Errorf("a window as long as the interval: %d %q", code, errs)
	}
}

// TestAskDestinations: at a terminal, `bwf device add` asks which friends
// get the laptop's backups; nothing is preselected (Enter = this box
// only), an unknown name asks again, "all" is every friend (contracts
// §25.3).
func TestAskDestinations(t *testing.T) {
	dir, err := os.MkdirTemp("", "bwfcli")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(localapi.Status{Partners: []localapi.Partner{{ID: "id-bob", Name: "Bob"}, {ID: "id-carol", Name: "Carol"}}})
	})}
	go srv.Serve(ln)
	defer srv.Close()
	old := stdinIsTerminal
	defer func() { stdinIsTerminal = old }()

	for _, c := range []struct {
		input    string
		terminal bool
		home     bool
		all      bool
		dests    []string
		asked    int
	}{
		{"\n", true, true, false, nil, 1},
		{"", true, true, false, nil, 1},
		{"dave\nbob, carol\n", true, false, false, []string{"id-bob", "id-carol"}, 2},
		{"ALL\n", true, false, true, nil, 1},
		{"bob\n", false, true, false, nil, 0}, // not a terminal: no question
	} {
		stdinIsTerminal = func(io.Reader) bool { return c.terminal }
		var out bytes.Buffer
		cl := &cli{stdin: strings.NewReader(c.input), out: &out, errw: &out, api: localapi.NewClient(sock)}
		var req localapi.DeviceAddRequest
		if err := cl.askDestinations(bufio.NewReader(cl.stdin), &req, false); err != nil {
			t.Fatalf("%q: %v", c.input, err)
		}
		var dests []string
		if req.Destinations != nil {
			dests = *req.Destinations
		}
		all := req.AllFriends != nil && *req.AllFriends
		if req.HomeOnly != c.home || all != c.all || !slices.Equal(dests, c.dests) {
			t.Errorf("%q: home %v all %v dests %v", c.input, req.HomeOnly, all, dests)
		}
		if n := strings.Count(out.String(), "Copy this laptop's backups to which friends?"); n != c.asked {
			t.Errorf("%q: asked %d times\n%s", c.input, n, out.String())
		}
		if c.asked == 2 && !strings.Contains(out.String(), `No friend is called "dave".`) {
			t.Errorf("no word about the unknown name:\n%s", out.String())
		}
	}
}
