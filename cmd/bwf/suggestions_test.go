package main

import (
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// suggestFake is a device in the given link state with the given saved
// folders, whose computer suggests two folders.
func suggestFake(t *testing.T, link string, sources, excludes []string) (*localapitest.Server, map[string]string) {
	t.Helper()
	f := localapitest.New(t)
	self := localapi.DeviceSelf{Link: localapi.DeviceEnrolment{State: link, BoxName: "Home"}, Box: localapi.DeviceBox{Name: "Home", Connection: "connected"},
		Sources: sources, Excludes: excludes, Run: localapi.DeviceRunInfo{State: "idle"}, Warnings: []localapi.Warning{}}
	f.Set("GET /v1/device", 200, self)
	f.Set("PUT /v1/device", 200, self)
	f.Set("GET /v1/status", 200, localapi.Status{Role: "device", Device: &self})
	f.Set("GET /v1/device/suggestions", 200, localapi.FolderSuggestion{Sources: []string{"/home/u/Documents", "/home/u/Desktop"},
		Excludes: []string{"/home/u/.cache", "/home/u/.trash"}})
	f.Set("POST /v1/device/run", 200, localapi.DeviceRunInfo{State: localapi.DeviceRunRunning})
	return f, map[string]string{"BWF_SOCKET": f.Socket}
}

func callsTo(f *localapitest.Server, method, path string) []string {
	var out []string
	for _, c := range f.Calls() {
		if c.Method == method && c.Path == path {
			out = append(out, c.Body)
		}
	}
	return out
}

const wantSuggested = "No folders are backed up yet. Suggested for this computer:\n  /home/u/Documents\n  /home/u/Desktop\n" +
	"leaving out caches and the trash (/home/u/.cache, /home/u/.trash).\n" +
	"To back these up, run: bwf backup edit --suggested\n" +
	"To choose others: bwf backup edit --source FOLDER [--source FOLDER]...\n"

func TestBackupShowSuggests(t *testing.T) {
	f, env := suggestFake(t, "active", []string{}, []string{})
	code, out, errs := runCLI(t, env, "", "backup")
	if code != 0 || !strings.HasSuffix(out, wantSuggested) {
		t.Fatalf("backup: %d %q %q", code, out, errs)
	}
	if n := len(callsTo(f, "PUT", "/v1/device")) + len(callsTo(f, "POST", "/v1/device/run")); n != 0 {
		t.Error("showing the suggestions changed something")
	}
	// --json is unchanged.
	if code, out, _ = runCLI(t, env, "", "backup", "--json"); code != 0 || strings.Contains(out, "Suggested") || strings.Contains(out, "Documents") {
		t.Errorf("json: %d %q", code, out)
	}
	// Nothing to suggest.
	f.Set("GET /v1/device/suggestions", 200, localapi.FolderSuggestion{Sources: []string{}, Excludes: []string{}})
	if _, out, _ = runCLI(t, env, "", "backup"); !strings.HasSuffix(out, "No folders are backed up yet. Choose them with: bwf backup edit --source FOLDER\n") {
		t.Errorf("no suggestion: %q", out)
	}
	// Not connected.
	_, env = suggestFake(t, "none", []string{}, []string{})
	if _, out, _ = runCLI(t, env, "", "backup"); !strings.HasSuffix(out, "Connect this computer to a server first: bwf connect CODE (ask your server for a connection code)\n") {
		t.Errorf("not connected: %q", out)
	}
	// With folders saved: no suggestion.
	_, env = suggestFake(t, "active", []string{"/data"}, []string{})
	if _, out, _ = runCLI(t, env, "", "backup"); strings.Contains(out, "Suggested") || strings.Contains(out, "No folders") {
		t.Errorf("with folders: %q", out)
	}
}

func TestStatusSuggests(t *testing.T) {
	_, env := suggestFake(t, "active", []string{}, []string{})
	code, out, errs := runCLI(t, env, "", "status")
	if code != 0 || !strings.HasSuffix(out, wantSuggested) {
		t.Fatalf("status: %d %q %q", code, out, errs)
	}
}

func TestBackupEditSuggested(t *testing.T) {
	// No folders before: the sources and the merged excludes are saved, and
	// the first backup starts.
	f, env := suggestFake(t, "active", []string{}, []string{"*.tmp", "/home/u/.cache"})
	code, out, errs := runCLI(t, env, "", "backup", "edit", "--suggested")
	want := "Backing up: /home/u/Documents, /home/u/Desktop (leaving out caches and the trash).\nBackup started.\n"
	if code != 0 || out != want {
		t.Fatalf("edit --suggested: %d %q %q", code, out, errs)
	}
	puts := callsTo(f, "PUT", "/v1/device")
	if len(puts) != 1 || !strings.Contains(puts[0], `"sources":["/home/u/Documents","/home/u/Desktop"]`) ||
		!strings.Contains(puts[0], `"excludes":["*.tmp","/home/u/.cache","/home/u/.trash"]`) {
		t.Errorf("saved %q", puts)
	}
	if n := len(callsTo(f, "POST", "/v1/device/run")); n != 1 {
		t.Errorf("runs started: %d", n)
	}

	// Folders before: saved, but no run is started.
	f, env = suggestFake(t, "active", []string{"/data"}, []string{})
	if code, out, errs = runCLI(t, env, "", "backup", "edit", "--suggested"); code != 0 || strings.Contains(out, "Backup started") {
		t.Errorf("with folders: %d %q %q", code, out, errs)
	}
	if n := len(callsTo(f, "POST", "/v1/device/run")); n != 0 {
		t.Errorf("a run started over existing folders: %d", n)
	}

	// Refusals change nothing.
	f, env = suggestFake(t, "active", []string{}, []string{})
	for args, msg := range map[string]string{
		"--source /x":    "use either --suggested or --source",
		"--no-excludes":  "use either --suggested or --no-excludes",
		"--exclude *.go": "use either --suggested or --exclude",
	} {
		code, _, errs := runCLI(t, env, "", append([]string{"backup", "edit", "--suggested"}, strings.Fields(args)...)...)
		if code != 2 || !strings.Contains(errs, msg) {
			t.Errorf("%s: %d %q", args, code, errs)
		}
	}
	if n := len(callsTo(f, "PUT", "/v1/device")); n != 0 {
		t.Errorf("a refused command saved: %d", n)
	}

	// Nothing to suggest.
	f.Set("GET /v1/device/suggestions", 200, localapi.FolderSuggestion{Sources: []string{}, Excludes: []string{}})
	code, _, errs = runCLI(t, env, "", "backup", "edit", "--suggested")
	if code != 1 || !strings.Contains(errs, "There is no folder to suggest on this computer; choose them with --source FOLDER") {
		t.Errorf("none: %d %q", code, errs)
	}
	if n := len(callsTo(f, "PUT", "/v1/device")); n != 0 {
		t.Errorf("saved with nothing to suggest: %d", n)
	}
}
