package main

import (
	"bufio"
	"io"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// Every set's destinations chosen (contracts §26.2.4).

// setFake is a box with Bob (active), Carol (active) and Dave (unpaired).
func setFake(t *testing.T) (*localapitest.Server, map[string]string) {
	t.Helper()
	f := localapitest.New(t)
	f.Set("GET /v1/status", 200, localapi.Status{Partners: []localapi.Partner{
		{ID: "id-bob", Name: "Bob", Status: localapi.StatusActive},
		{ID: "id-carol", Name: "Carol", Status: localapi.StatusActive},
		{ID: "id-dave", Name: "Dave", Status: localapi.StatusUnpaired},
	}, Sets: []localapi.Set{}})
	f.Set("GET /v1/recovery", 200, localapi.RecoveryStatus{Initialized: true})
	f.Set("POST /v1/sets", 200, localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Destinations: []localapi.SetDestination{}})
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

// createBody is the body of the last POST /v1/sets.
func createBody(f *localapitest.Server) string {
	body := ""
	for _, c := range f.Calls() {
		if c.Method == "POST" && c.Path == "/v1/sets" {
			body = c.Body
		}
	}
	return body
}

func withTerminal(t *testing.T, on bool) {
	old := stdinIsTerminal
	t.Cleanup(func() { stdinIsTerminal = old })
	stdinIsTerminal = func(io.Reader) bool { return on }
}

func TestSetCreateAsks(t *testing.T) {
	args := []string{"set", "create", "--label", "Docs", "--source", "/srv/docs"}
	const q = "Copy this set's backups to which friends?"
	for _, c := range []struct {
		name, input string
		terminal    bool
		extra       []string
		asked       int
		want, not   []string // in the create body
	}{
		{"Enter", "\n", true, nil, 1, nil, []string{"all_friends", "destinations"}},
		{"end of input", "", true, nil, 1, nil, []string{"all_friends", "destinations"}},
		{"all", "all\n", true, nil, 1, []string{`"all_friends":true`}, []string{"destinations"}},
		{"names", "eve\nbob, CAROL\n", true, nil, 2, []string{`"destinations":["id-bob","id-carol"]`, `"all_friends":false`}, nil},
		{"an unpaired friend is not offered", "dave\n\n", true, nil, 2, nil, []string{"destinations"}},
		{"not a terminal", "bob\n", false, nil, 0, nil, []string{"all_friends", "destinations"}},
		{"--json", "bob\n", true, []string{"--json"}, 0, nil, []string{"all_friends", "destinations"}},
		{"--to", "bob\n", true, []string{"--to", "Carol"}, 0, []string{`"destinations":["Carol"]`}, nil},
		{"--home-only", "bob\n", true, []string{"--home-only"}, 0, []string{`"destinations":[]`, `"all_friends":false`}, nil},
	} {
		withTerminal(t, c.terminal)
		f, env := setFake(t)
		code, out, errs := runCLI(t, env, c.input, append(append([]string{}, args...), c.extra...)...)
		if code != 0 {
			t.Fatalf("%s: exit %d %q", c.name, code, errs)
		}
		if n := strings.Count(out, q); n != c.asked {
			t.Errorf("%s: asked %d times\n%s", c.name, n, out)
		}
		if c.asked > 0 && !strings.Contains(out, "Your friends: Bob, Carol.") {
			t.Errorf("%s: the friends are not listed (or an unpaired one is)\n%s", c.name, out)
		}
		body := createBody(f)
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: body %s lacks %s", c.name, body, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(body, n) {
				t.Errorf("%s: body %s has %s", c.name, body, n)
			}
		}
	}
	// No active friend: no question.
	withTerminal(t, true)
	f, env := setFake(t)
	f.Set("GET /v1/status", 200, localapi.Status{Partners: []localapi.Partner{{ID: "id-dave", Name: "Dave", Status: localapi.StatusUnpaired}}})
	if _, out, _ := runCLI(t, env, "dave\n", args...); strings.Contains(out, q) {
		t.Errorf("asked with no active friend:\n%s", out)
	}
	// --home-only with --to or --all-friends is a usage error.
	for _, extra := range [][]string{{"--home-only", "--to", "Bob"}, {"--home-only", "--all-friends"}} {
		code, _, errs := runCLI(t, env, "", append(append([]string{}, args...), extra...)...)
		if code != 2 || !strings.Contains(errs, "--home-only cannot be combined with --to or --all-friends") {
			t.Errorf("%v: %d %q", extra, code, errs)
		}
	}
}

func TestStatusHomeOnlyLine(t *testing.T) {
	f, env := setFake(t)
	st := localapi.Status{
		Partners: []localapi.Partner{{ID: "id-bob", Name: "Bob", Status: localapi.StatusActive}},
		Sets: []localapi.Set{
			{ID: "a", Label: "Photos", AllFriends: true, Destinations: []localapi.SetDestination{{Partner: "Bob"}}},
			{ID: "b", Label: "Docs", Destinations: []localapi.SetDestination{}},
			{ID: "c", Label: "Laptop", Source: "device", Destinations: []localapi.SetDestination{}},
		},
	}
	f.Set("GET /v1/status", 200, st)
	const line = `Kept on this server only (no friend): Docs, Laptop. Choose friends with: bwf set edit "Docs" --to FRIEND`
	if _, out, _ := runCLI(t, env, "", "status"); !strings.Contains(out, line) {
		t.Errorf("status:\n%s", out)
	}
	st.Partners[0].Status = localapi.StatusUnpaired
	f.Set("GET /v1/status", 200, st)
	if _, out, _ := runCLI(t, env, "", "status"); strings.Contains(out, "Kept on this server only") {
		t.Errorf("status without an active friend:\n%s", out)
	}
}

// One friend is the default answer at a terminal (owner decision
// 2026-12-09): Enter accepts it, "none" keeps the set home only; with no
// terminal, --json or end of input nothing is chosen.
func TestSetCreateSoleFriendDefault(t *testing.T) {
	args := []string{"set", "create", "--label", "Docs", "--source", "/srv/docs"}
	const q = "Copy this set's backups to which friends?"
	for _, c := range []struct {
		name, input string
		terminal    bool
		extra       []string
		asked       bool
		want, not   []string
	}{
		{"Enter", "\n", true, nil, true, []string{`"destinations":["id-bob"]`, `"all_friends":false`}, nil},
		{"none", "none\n", true, nil, true, nil, []string{"all_friends", "destinations"}},
		{"end of input", "", true, nil, true, nil, []string{"all_friends", "destinations"}},
		{"all", "all\n", true, nil, true, []string{`"all_friends":true`}, nil},
		{"not a terminal", "\n", false, nil, false, nil, []string{"all_friends", "destinations"}},
		{"--json", "\n", true, []string{"--json"}, false, nil, []string{"all_friends", "destinations"}},
	} {
		withTerminal(t, c.terminal)
		f, env := setFake(t)
		f.Set("GET /v1/status", 200, localapi.Status{Partners: []localapi.Partner{
			{ID: "id-bob", Name: "Bob", Status: localapi.StatusActive},
			{ID: "id-dave", Name: "Dave", Status: localapi.StatusUnpaired},
		}, Sets: []localapi.Set{}})
		code, out, errs := runCLI(t, env, c.input, append(append([]string{}, args...), c.extra...)...)
		if code != 0 {
			t.Fatalf("%s: exit %d %q", c.name, code, errs)
		}
		if asked := strings.Contains(out, q); asked != c.asked {
			t.Errorf("%s: asked %v\n%s", c.name, asked, out)
		}
		if c.asked && !strings.Contains(out, "Enter for Bob") {
			t.Errorf("%s: the default is not offered\n%s", c.name, out)
		}
		body := createBody(f)
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: body %s lacks %s", c.name, body, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(body, n) {
				t.Errorf("%s: body %s has %s", c.name, body, n)
			}
		}
	}
}

// bwf client add asks the same question with the same default.
func TestClientAddSoleFriendDefault(t *testing.T) {
	withTerminal(t, true)
	f := localapitest.New(t)
	f.Set("GET /v1/status", 200, localapi.Status{Partners: []localapi.Partner{
		{ID: "id-bob", Name: "Bob", Status: localapi.StatusActive},
	}})
	cl := &cli{stdin: strings.NewReader("\n"), out: io.Discard, errw: io.Discard, api: localapi.NewClient(f.Socket)}
	var req localapi.DeviceAddRequest
	if err := cl.askDestinations(bufio.NewReader(cl.stdin), &req, false); err != nil {
		t.Fatal(err)
	}
	if req.HomeOnly || req.Destinations == nil || len(*req.Destinations) != 1 || (*req.Destinations)[0] != "id-bob" {
		t.Errorf("Enter did not pick the only friend: %+v", req)
	}
	cl = &cli{stdin: strings.NewReader("none\n"), out: io.Discard, errw: io.Discard, api: localapi.NewClient(f.Socket)}
	req = localapi.DeviceAddRequest{}
	if err := cl.askDestinations(bufio.NewReader(cl.stdin), &req, false); err != nil {
		t.Fatal(err)
	}
	if !req.HomeOnly || req.Destinations != nil {
		t.Errorf("none did not keep it home only: %+v", req)
	}
	// No terminal: no question, home only.
	withTerminal(t, false)
	cl = &cli{stdin: strings.NewReader("\n"), out: io.Discard, errw: io.Discard, api: localapi.NewClient(f.Socket)}
	req = localapi.DeviceAddRequest{}
	cl.askDestinations(bufio.NewReader(cl.stdin), &req, false)
	if !req.HomeOnly || req.Destinations != nil {
		t.Errorf("no terminal chose a friend: %+v", req)
	}
}
