package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/backupwithfriends/bwf/internal/daemon"
	"github.com/backupwithfriends/bwf/internal/household"
	"github.com/backupwithfriends/bwf/internal/localapi"
)

// absJSON is p made absolute as the CLI does (on Windows /a is D:\a on
// the current drive), as a JSON string.
func absJSON(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(a)
	return string(b)
}

// setRequestOf parses set flags and returns the request as JSON.
func setRequestOf(t *testing.T, edit bool, args ...string) (string, error) {
	t.Helper()
	c := &cli{}
	var g globals
	f := c.newSetFlags("set", &g, edit)
	if _, err := parseArgs(f.fs, args); err != nil {
		return "", err
	}
	req, err := f.request()
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(req)
	return string(b), nil
}

// TestSetFlags: only the flags given are sent; repeated flags make lists;
// relative sources become absolute; the edit-only switches.
func TestSetFlags(t *testing.T) {
	cases := []struct {
		edit bool
		args []string
		want string
	}{
		{false, []string{"--label", "Photos", "--source", "/srv/a", "--source", "b", "--to", "Bob", "--to", "Carol"},
			`{"label":"Photos","sources":[` + absJSON(t, "/srv/a") + `,` + absJSON(t, "b") + `],"destinations":["Bob","Carol"]}`},
		{false, []string{"--label", "X", "--source", "/a", "--all-friends", "--every", "6h", "--at", "02:30", "--jitter", "0", "--keep-daily", "3", "--keep-yearly", "0", "--paused"},
			`{"label":"X","sources":[` + absJSON(t, "/a") + `],"all_friends":true,"schedule":{"interval_s":21600,"at":"02:30","jitter_s":0},"retention":{"keep_daily":3,"keep_yearly":0},"paused":true}`},
		{true, []string{"--home-only"}, `{"destinations":[],"all_friends":false}`},
		{true, []string{"--all-friends=false"}, `{"all_friends":false}`},
		{true, []string{"--no-excludes", "--pause"}, `{"excludes":[],"paused":true}`},
		{true, []string{"--resume", "--every", "2d"}, `{"schedule":{"interval_s":172800},"paused":false}`},
		{true, []string{"--exclude", "*.tmp", "--exclude", "cache"}, `{"excludes":["*.tmp","cache"]}`},
	}
	for _, tc := range cases {
		got, err := setRequestOf(t, tc.edit, tc.args...)
		if err != nil || got != tc.want {
			t.Errorf("%v:\n got %s %v\nwant %s", tc.args, got, err, tc.want)
		}
	}
	for _, args := range [][]string{
		{"--to", "Bob", "--all-friends"},
		{"--home-only", "--to", "Bob"},
		{"--no-excludes", "--exclude", "x"},
		{"--pause", "--resume"},
		{"--every", "0"},
		{"--every", "soon"},
	} {
		if _, err := setRequestOf(t, true, args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	// --home-only is a create flag too (contracts §26.2.4).
	if req, err := setRequestOf(t, false, "--home-only"); err != nil || req != `{"destinations":[],"all_friends":false}` {
		t.Errorf("--home-only on create: %s %v", req, err)
	}
	if _, err := setRequestOf(t, false, "--home-only", "--all-friends"); err == nil {
		t.Error("--home-only --all-friends on create: no error")
	}
	var fl flag.Value = &listFlag{}
	fl.Set("a")
	if fl.String() != "a" {
		t.Error(fl.String())
	}
}

// startDaemon runs a real bwfd (no partners) for the CLI.
func startDaemon(t *testing.T) (socket, dataDir string) {
	return startDaemonWith(t, nil)
}

// startDaemonWith is startDaemon with a change to the configuration.
func startDaemonWith(t *testing.T, mod func(*daemon.Config)) (socket, dataDir string) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	zero := uint16(0)
	cfg := daemon.Config{
		DataDir: t.TempDir(), SocketPath: filepath.Join(sockDir, "s.sock"), UDPPort: &zero,
		Rendezvous: "http://127.0.0.1:9", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mod != nil {
		mod(&cfg)
	}
	d, err := daemon.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	api := localapi.NewClient(cfg.SocketPath)
	for i := 0; ; i++ {
		if _, err := api.Status(context.Background()); err == nil {
			break
		} else if i > 500 {
			t.Fatalf("daemon did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cfg.SocketPath, cfg.DataDir
}

// TestSetAndRecoveryCommands: the set and recovery commands against a
// real bwfd.
func TestSetAndRecoveryCommands(t *testing.T) {
	socket, dataDir := startDaemon(t)
	env := map[string]string{"BWF_SOCKET": socket}
	src := t.TempDir()

	code, out, errs := runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "Backup sets: 0 (0 with friends)") || strings.Contains(out, "warning:") {
		t.Fatalf("status: %d %q %q", code, out, errs)
	}
	code, out, errs = runCLI(t, env, "", "set", "create", "--label", "Photos", "--source", src, "--exclude", "*.tmp")
	if code != 0 || !strings.Contains(out, `Backup set "Photos" created`) || !strings.Contains(out, "home only") ||
		!strings.Contains(out, "A household key was created") || !strings.Contains(out, "bwf recovery show") {
		t.Fatalf("set create: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "set", "create", "--label", "Docs", "--source", src)
	if code != 0 || strings.Contains(out, "household key was created") {
		t.Fatalf("second set: %d %q", code, out)
	}
	code, _, errs = runCLI(t, env, "", "set", "create", "--label", "Bad", "--source", "/no/such/dir")
	if code != 1 || !strings.Contains(errs, "does not exist") {
		t.Fatalf("missing source: %d %q", code, errs)
	}
	code, _, errs = runCLI(t, env, "", "set", "create", "--source", src)
	if code != 2 || !strings.Contains(errs, "needs --label") {
		t.Fatalf("no label: %d %q", code, errs)
	}
	code, out, _ = runCLI(t, env, "", "set", "list")
	if code != 0 || !strings.Contains(out, "LABEL") || !strings.Contains(out, "Photos") || !strings.Contains(out, "home only") ||
		!strings.Contains(out, "warning: Your recovery sheet is not confirmed") {
		t.Fatalf("set list: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "set", "list", "--json")
	var l localapi.SetList
	if code != 0 || json.Unmarshal([]byte(out), &l) != nil || len(l.Sets) != 2 {
		t.Fatalf("set list --json: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "set", "show", "photos")
	if code != 0 || !strings.Contains(out, filepath.Join(dataDir, "sets", l.Sets[0].ID, "repo")) || !strings.Contains(out, "*.tmp") {
		t.Fatalf("set show: %d %q", code, out)
	}
	code, out, errs = runCLI(t, env, "", "set", "edit", "Photos", "--label", "Pictures", "--no-excludes", "--pause", "--every", "12h")
	if code != 0 || !strings.Contains(out, "label        Photos -> Pictures") || !strings.Contains(out, "paused       no -> yes") ||
		!strings.Contains(out, "every 12h") {
		t.Fatalf("set edit: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "status")
	if code != 0 || !strings.Contains(out, "Backup sets: 2 (0 with friends)") || !strings.Contains(out, "warning: Your recovery sheet") {
		t.Fatalf("status: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "set", "delete", "Docs")
	if code != 0 || !strings.Contains(out, "Nothing was deleted from disk") {
		t.Fatalf("set delete: %d %q", code, out)
	}

	// Recovery.
	code, _, errs = runCLI(t, env, "", "recovery", "init")
	if code != 1 || !strings.Contains(errs, "already has a household key") {
		t.Fatalf("recovery init with a key: %d %q", code, errs)
	}
	code, out, _ = runCLI(t, env, "", "recovery", "show", "--json")
	var sheet localapi.RecoverySheet
	if code != 0 || json.Unmarshal([]byte(out), &sheet) != nil || len(sheet.Rows) != 8 {
		t.Fatalf("recovery show: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "recovery", "show")
	if code != 0 || !strings.Contains(out, sheet.Text) {
		t.Fatalf("recovery show text: %d %q", code, out)
	}
	keyWord := func(p int) string { r, c := sheetPlace(p); return sheet.Rows[r-1][c-1] }

	// confirm prompts on stderr and reads the words from stdin; wrong
	// words are named by position.
	code, out, errs = runCLI(t, env, "zzzz\nzzzz\nzzzz\nzzzz\n", "recovery", "confirm")
	if code != 1 || !strings.Contains(errs, "Word ") || !strings.Contains(errs, "(row ") || !strings.Contains(errs, "not confirmed: wrong word") {
		t.Fatalf("wrong words: %d %q %q", code, out, errs)
	}
	if strings.Contains(out+errs, "zzzz") {
		t.Fatalf("a typed word was echoed back: %q %q", out, errs)
	}
	code, _, errs = runCLI(t, env, "abc\n", "recovery", "confirm")
	if code != 1 || !strings.Contains(errs, "not enough words") {
		t.Fatalf("too few words: %d %q", code, errs)
	}
	// The right words: the challenge's positions are random, so the
	// test answers each prompt as it appears.
	ans := &promptAnswerer{keyWord: keyWord}
	var outb strings.Builder
	code = run([]string{"recovery", "confirm"}, func(k string) string { return env[k] }, ans, &outb, ans)
	if code != 0 || !strings.Contains(outb.String(), "Confirmed.") {
		t.Fatalf("confirm: %d %q %q", code, outb.String(), ans.prompts.String())
	}
	// Whole words, not substrings: the fixed prompt text itself contains
	// list words ("letters" holds "letter"), which a substring check
	// mistook for an echo whenever the challenge asked for that word.
	shown := wordsIn(outb.String() + ans.prompts.String())
	for _, w := range ans.typed {
		if shown[strings.ToLower(w)] {
			t.Errorf("the typed word %q was echoed", w)
		}
	}
	code, out, _ = runCLI(t, env, "", "recovery")
	if code != 0 || !strings.Contains(out, "Confirmed ") || strings.Contains(out, "warning") {
		t.Fatalf("recovery status: %d %q", code, out)
	}
}

// promptAnswerer is the CLI's stdin and stderr at once: it reads each
// "Word N (row R, word C): " prompt written to stderr and answers it on
// stdin with the right key word.
// wordsIn returns the set of lower-case words (runs of letters) in text.
func wordsIn(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) }) {
		out[w] = true
	}
	return out
}

// TestSheetPlaceAgrees: the CLI's own row and place of a key word are
// household.KeyWordRow's, which the CLI does not import.
func TestSheetPlaceAgrees(t *testing.T) {
	for n := 1; n <= household.KeySize; n++ {
		r1, c1 := sheetPlace(n)
		r2, c2 := household.KeyWordRow(n)
		if r1 != r2 || c1 != c2 {
			t.Fatalf("key word %d: CLI row %d word %d, household row %d word %d", n, r1, c1, r2, c2)
		}
	}
}

// TestCLIImports: the bwf binary links no internal package but localapi,
// version and, since M5b slice 2's offline "bwf recovery password",
// household with what it imports (contracts §19 import rules, §19.17
// item 24), and, for bwf doctor, bwfdlog, diskfree and restic (§28.7).
func TestCLIImports(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool:", err)
	}
	out, err := exec.Command(gobin, "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	// M5b slice 2: the offline `bwf recovery password` derives a set's
	// password from the sheet, so household (and what it needs: state for
	// SecretString, which brings pairing, tunnel and echo) is linked too.
	allowed := map[string]bool{
		"github.com/backupwithfriends/bwf/cmd/bwf":            true,
		"github.com/backupwithfriends/bwf/internal/localapi":  true,
		"github.com/backupwithfriends/bwf/internal/browser":   true, // bwf web open (contracts §26.8.4)
		"github.com/backupwithfriends/bwf/internal/version":   true,
		"github.com/backupwithfriends/bwf/internal/household": true,
		"github.com/backupwithfriends/bwf/internal/state":     true,
		"github.com/backupwithfriends/bwf/internal/pairing":   true,
		"github.com/backupwithfriends/bwf/internal/tunnel":    true,
		"github.com/backupwithfriends/bwf/internal/echo":      true,
		// tunnel's patched copy of wireguard-go's netstack (DECISIONS.md,
		// "WireGuard netstack shutdown race is patched in-tree").
		"github.com/backupwithfriends/bwf/internal/netstack": true,
		// bwf doctor (contracts §28.7.4) while bwfd does not answer.
		"github.com/backupwithfriends/bwf/internal/bwfdlog":  true,
		"github.com/backupwithfriends/bwf/internal/diskfree": true,
		"github.com/backupwithfriends/bwf/internal/restic":   true,
		// bwf service account (contracts §35.3): the LaunchDaemon's
		// property list (the standard library only).
		"github.com/backupwithfriends/bwf/internal/launchd": true,
		// The note on folders a restore renames (contracts §19.12.1): pure,
		// the standard library only.
		"github.com/backupwithfriends/bwf/internal/restoreplan": true,
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.HasPrefix(p, "github.com/backupwithfriends/bwf/") && !allowed[p] {
			t.Errorf("cmd/bwf links %s", p)
		}
	}
}

type promptAnswerer struct {
	keyWord func(int) string
	prompts strings.Builder
	pending []byte
	typed   []string
}

func (p *promptAnswerer) Write(b []byte) (int, error) {
	p.prompts.Write(b)
	s := string(b)
	if i := strings.Index(s, "Word "); i >= 0 {
		var n int
		if _, err := fmt.Sscanf(s[i:], "Word %d", &n); err == nil {
			w := p.keyWord(n)
			p.typed = append(p.typed, w)
			p.pending = append(p.pending, []byte(w+"\n")...)
		}
	}
	return len(b), nil
}

func (p *promptAnswerer) Read(b []byte) (int, error) {
	if len(p.pending) == 0 {
		return 0, io.EOF
	}
	n := copy(b, p.pending)
	p.pending = p.pending[n:]
	return n, nil
}

// TestPartnerSetEntries: bwf partner names my sets by label and says
// "not there yet" and "no longer sent there"; a partner's sets by id.
func TestPartnerSetEntries(t *testing.T) {
	var out strings.Builder
	c := &cli{out: &out}
	id1, id2, id3 := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	c.printDataView("My data", localapi.DataView{FetchedAt: time.Now(), Repositories: []localapi.RepoStatus{
		{ID: "default", Initialized: true},
		{ID: id1, Label: "Photos", Initialized: true, RepoURL: "rest:http://127.0.0.1:8431/sets/" + id1 + "/"},
		{ID: id2, Label: "Docs", Missing: true},
		{ID: id3, Orphan: true, Initialized: true},
	}}, true)
	c.printDataView("Their data", localapi.DataView{Repositories: []localapi.RepoStatus{{ID: id1}}}, false)
	s := out.String()
	for _, want := range []string{
		"repository default", `backup set "Photos" (` + id1 + ")", "rest:http://127.0.0.1:8431/sets/" + id1 + "/",
		`backup set "Docs" (` + id2 + ")\n    not there yet", "backup set " + id3 + " (deleted on this server)\n    no longer sent there",
		"Their data:\n  backup set " + id1 + "\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}
