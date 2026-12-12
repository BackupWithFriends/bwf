package main

import (
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// bwf setup: the first-run interview, against the fake local API with a
// scripted standard input.

func setupCalls(f *localapitest.Server, method, path string) []string {
	var out []string
	for _, c := range f.Calls() {
		if c.Method == method && c.Path == path {
			out = append(out, c.Body)
		}
	}
	return out
}

func setupFake(t *testing.T, partners []localapi.Partner, rec localapi.RecoveryStatus, sets []localapi.Set) (*localapitest.Server, map[string]string) {
	t.Helper()
	f := localapitest.New(t)
	f.Set("GET /v1/status", 200, localapi.Status{Role: "box", Box: localapi.BoxStatus{}, Partners: partners, Sets: sets, Recovery: rec})
	f.Set("GET /v1/settings", 200, localapi.Settings{})
	f.Set("PUT /v1/settings", 200, localapi.Settings{})
	f.Set("GET /v1/presets", 200, localapi.PresetList{Keep: localapi.KeepPresets, What: []localapi.FolderPreset{
		{ID: "photos", Name: "Photos", Sources: []string{"/srv/photos"}, Excludes: []string{"@eaDir"}},
		{ID: "documents", Name: "Documents", Sources: []string{}, Excludes: []string{}},
		{ID: "home", Name: "Home folder", Sources: []string{"/home"}, Excludes: []string{".cache"}},
		{ID: "docker", Name: "Docker volumes", Sources: []string{}, Excludes: []string{}},
	}})
	f.Set("GET /v1/recovery", 200, rec)
	f.Set("POST /v1/recovery/init", 200, rec)
	f.Set("POST /v1/sets", 200, localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Photos", Destinations: []localapi.SetDestination{}})
	f.Set("POST /v1/sets/Photos/run", 200, localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Photos"})
	f.Set("POST /v1/recovery/sheet", 200, localapi.RecoverySheet{Text: "RECOVERY SHEET TEXT\n"})
	f.Set("POST /v1/recovery/challenge", 200, localapi.RecoveryChallenge{ID: "ch1", Positions: []int{1, 5, 9, 32}})
	f.Set("POST /v1/recovery/confirm", 200, localapi.RecoveryConfirmResult{Confirmed: true})
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

var oneFriend = []localapi.Partner{{ID: "id-bob", Name: "Bob", Status: localapi.StatusActive}}

// TestSetupWalkThrough: name, a preset with the sole friend pre-selected
// (Enter), the sheet shown and confirmed, a friend step skipped.
func TestSetupWalkThrough(t *testing.T) {
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	f, env := setupFake(t, oneFriend, localapi.RecoveryStatus{Initialized: true}, []localapi.Set{})
	input := strings.Join([]string{
		"Pi in the hall", // name
		"y",              // make a backup set now (key exists, no set)
		"1",              // Photos
		"",               // label
		"2",              // keep: lean
		"",               // friends: Enter = Bob
		"",               // show the sheet: yes
		"",               // saved: yes
		"word1", "word5", "word9", "word32",
		"", // friend step: Bob exists, "Add another?": no
	}, "\n") + "\n"
	code, out, errs := runCLI(t, env, input, "setup")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	if b := setupCalls(f, "PUT", "/v1/settings"); len(b) != 1 || !strings.Contains(b[0], `"display_name":"Pi in the hall"`) {
		t.Errorf("settings %v", b)
	}
	b := setupCalls(f, "POST", "/v1/sets")
	if len(b) != 1 {
		t.Fatalf("create calls %v", b)
	}
	for _, w := range []string{`"label":"Photos"`, `"sources":["/srv/photos"]`, `"excludes":["@eaDir"]`, `"destinations":["id-bob"]`,
		`"keep_monthly":3`, `"keep_yearly":0`} {
		if !strings.Contains(b[0], w) {
			t.Errorf("create body %s lacks %s", b[0], w)
		}
	}
	if len(setupCalls(f, "POST", "/v1/sets/Photos/run")) != 1 {
		t.Error("the first backup was not started")
	}
	cb := setupCalls(f, "POST", "/v1/recovery/confirm")
	if len(cb) != 1 || !strings.Contains(cb[0], `"words":["word1","word5","word9","word32"]`) {
		t.Errorf("confirm %v", cb)
	}
	for _, w := range []string{"RECOVERY SHEET TEXT", "Word 5 (row 2, word 1): ", "Confirmed.", "Enter for Bob"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

// TestSetupSkipAndRerun: Enter skips every step and changes nothing; a
// finished server shows its steps as done and asks only whether to add.
func TestSetupSkipAndRerun(t *testing.T) {
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	f, env := setupFake(t, nil, localapi.RecoveryStatus{}, []localapi.Set{})
	code, out, errs := runCLI(t, env, "\n\n\n\n", "setup")
	if code != 0 || !strings.Contains(out, "[ ] 1. Name this server") || !strings.Contains(out, "Lost a server and recovering?") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	for _, c := range f.Calls() {
		if c.Method != "GET" {
			t.Errorf("a change was made: %s %s", c.Method, c.Path)
		}
	}

	set := localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Photos"}
	f2 := localapitest.New(t)
	f2.Set("GET /v1/status", 200, localapi.Status{Role: "box", Box: localapi.BoxStatus{DisplayName: "Pi"}, Partners: oneFriend, Sets: []localapi.Set{set},
		Recovery: localapi.RecoveryStatus{Initialized: true, Confirmed: true}})
	f2.Set("GET /v1/settings", 200, localapi.Settings{DisplayName: ptrTo("Pi")})
	code, out, errs = runCLI(t, map[string]string{"BWF_SOCKET": f2.Socket}, "\n\n\n\n", "setup")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	for _, w := range []string{"[x] 1. Name this server: Pi", "[x] 3. Save and confirm", "Add another backup set? [y/N]", "You saved and confirmed it.", "Add another friend? [y/N]"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	for _, c := range f2.Calls() {
		if c.Method != "GET" {
			t.Errorf("a change was made: %s %s", c.Method, c.Path)
		}
	}
}

// TestSetupInviteStep: a friend is invited with the space asked, using the
// invite command.
func TestSetupInviteStep(t *testing.T) {
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	f, env := setupFake(t, nil, localapi.RecoveryStatus{Initialized: true, Confirmed: true}, []localapi.Set{{ID: "s1", Label: "Photos"}})
	f.Set("GET /v1/space", 200, localapi.Space{FreeBytes: 1e12, TotalBytes: 2e12})
	f.Set("POST /v1/invites", 200, localapi.InviteInfo{ID: "i1", Invite: "bwf1:SECRET", QuotaBytes: 200e9})
	// name skipped, sets: add another? no, sheet: confirmed, friend: 1, 200G, no wait.
	code, out, errs := runCLI(t, env, "\n\n1\n200G\n\n", "setup")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	if b := setupCalls(f, "POST", "/v1/invites"); len(b) != 1 || b[0] != `{"quota_bytes":200000000000}` {
		t.Errorf("invite %v", b)
	}
	if !strings.Contains(out, "bwf1:SECRET") {
		t.Errorf("no invite shown:\n%s", out)
	}
}

// TestSetupRefuses: without a terminal, and on a client.
func TestSetupRefuses(t *testing.T) {
	f, env := setupFake(t, nil, localapi.RecoveryStatus{}, nil)
	withTerminal(t, false)
	code, _, errs := runCLI(t, env, "", "setup")
	if code != 1 || !strings.Contains(errs, "needs a terminal") || !strings.Contains(errs, "bwf set create") {
		t.Errorf("no terminal: %d %q", code, errs)
	}
	if len(f.Calls()) != 0 {
		t.Errorf("calls without a terminal: %v", f.Calls())
	}
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	f.Set("GET /v1/status", 200, localapi.Status{Role: "device"})
	code, _, errs = runCLI(t, env, "", "setup")
	if code != 1 || !strings.Contains(errs, "this computer is a client") {
		t.Errorf("client: %d %q", code, errs)
	}
}

// TestSetupRoleChoice: a new system install asks first whether this
// computer is a server or a client (contracts §35.7). 2 makes it a
// client and ends setup; Enter goes on as a server.
func TestSetupRoleChoice(t *testing.T) {
	withTerminal(t, true)
	withStdoutTerminal(t, true)
	f, env := setupFake(t, nil, localapi.RecoveryStatus{}, []localapi.Set{})
	f.Set("GET /v1/status", 200, localapi.Status{Role: "box", RoleChoice: true, Sets: []localapi.Set{}})
	f.Set("POST /v1/role", 200, localapi.RoleResponse{Role: "device", Restarting: true})
	code, out, errs := runCLI(t, env, "3\n2\n", "setup")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	if b := setupCalls(f, "POST", "/v1/role"); len(b) != 1 || !strings.Contains(b[0], `"role":"device"`) {
		t.Errorf("role calls: %q", b)
	}
	for _, want := range []string{"Is this computer:", "Please answer 1 or 2.", "now a client", "bwf connect CODE"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Step 1 of 4") {
		t.Errorf("setup went on after the client choice:\n%s", out)
	}

	f2, env2 := setupFake(t, nil, localapi.RecoveryStatus{}, []localapi.Set{})
	f2.Set("GET /v1/status", 200, localapi.Status{Role: "box", RoleChoice: true, Sets: []localapi.Set{}})
	code, out, errs = runCLI(t, env2, "\n", "setup")
	if code != 0 {
		t.Fatalf("server: exit %d\n%s\n%s", code, out, errs)
	}
	if b := setupCalls(f2, "POST", "/v1/role"); len(b) != 0 {
		t.Errorf("Enter called POST /v1/role: %q", b)
	}
	if !strings.Contains(out, "Setting up this server.") {
		t.Errorf("Enter did not go on as a server:\n%s", out)
	}
}
