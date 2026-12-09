package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// fixDaemon is a fake bwfd whose checklist offers two fixes: the first
// backup of a set and a retry of a stuck copy.
func fixDaemon(t *testing.T, role string, checks ...localapi.DoctorCheck) (env map[string]string, posts func() []string) {
	t.Helper()
	f := localapitest.New(t)
	f.Set("GET /v1/doctor", 200, localapi.Doctor{Role: role, DataDir: "/data", Checks: checks})
	f.Set("GET /v1/web", 200, localapi.WebStatus{})
	f.Set("POST /v1/sets/set1/run", 200, localapi.Set{ID: "set1", Label: "Photos"})
	f.Set("POST /v1/sets/set1/copy/retry", 200, localapi.Set{ID: "set1", Label: "Photos"})
	f.Set("POST /v1/device/run", 200, localapi.DeviceRunInfo{})
	f.Set("POST /v1/sets/set2/run", 409, localapi.ErrorBody{Error: "conflict", Message: "a backup of \"Docs\" is already running"})
	return map[string]string{"BWF_SOCKET": f.Socket}, func() []string {
		var out []string
		for _, c := range f.Calls() {
			if c.Method == "POST" {
				out = append(out, c.Path)
			}
		}
		return out
	}
}

func runWithStdin(t *testing.T, env map[string]string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb strings.Builder
	c := &cli{getenv: func(k string) string { return env[k] }, stdin: strings.NewReader(stdin), out: &out, errw: &errb}
	code := c.exec(args)
	return code, out.String(), errb.String()
}

var (
	neverRun = localapi.DoctorCheck{ID: "last_backup", Status: "todo", Message: "No backup of Photos yet", Fix: `bwf set run "Photos"`,
		Fixes: []localapi.DoctorFix{{Action: localapi.DoctorFixFirstBackup, SetID: "set1", Question: "Start the first backup of Photos now?"}}}
	stuckCopy = localapi.DoctorCheck{ID: "copies", Status: "warn", Message: "The copy of Photos to Server B is stuck: no route", Fix: `bwf set run "Photos"`,
		Fixes: []localapi.DoctorFix{{Action: localapi.DoctorFixRetryCopy, SetID: "set1", Question: "Retry the copy of Photos to Server B now?"}}}
)

// TestDoctorFix (contracts §28.12): at a terminal bwf asks about each
// fix; --yes makes them without asking; with no terminal and no --yes it
// only lists them; without --fix nothing is made.
func TestDoctorFix(t *testing.T) {
	// Without --fix: nothing is made and the output has no question.
	env, posts := fixDaemon(t, "box", neverRun)
	if code, out, _ := runWithStdin(t, env, "", "doctor"); code != 0 || strings.Contains(out, "fix") && strings.Contains(out, "available") || len(posts()) != 0 {
		t.Errorf("no --fix: %d %q %v", code, out, posts())
	}

	// No terminal, no --yes: listed only, no call.
	withTerminal(t, false)
	env, posts = fixDaemon(t, "box", neverRun, stuckCopy)
	code, out, _ := runWithStdin(t, env, "y\ny\n", "doctor", "--fix")
	if code != 0 || len(posts()) != 0 ||
		!strings.Contains(out, "Start the first backup of Photos now?") || !strings.Contains(out, "doctor --fix --yes") {
		t.Errorf("no terminal: %d %v\n%s", code, posts(), out)
	}

	// --yes without a terminal: made, once per set and action.
	env, posts = fixDaemon(t, "box", neverRun, stuckCopy, stuckCopy)
	code, out, _ = runWithStdin(t, env, "", "doctor", "--fix", "--yes")
	if code != 0 || strings.Join(posts(), " ") != "/v1/sets/set1/run /v1/sets/set1/copy/retry" ||
		!strings.Contains(out, "Started the first backup of Photos.") || !strings.Contains(out, "another try of the copy") {
		t.Errorf("--yes: %d %v\n%s", code, posts(), out)
	}

	// At a terminal: asked, and only the "y" is made.
	withTerminal(t, true)
	env, posts = fixDaemon(t, "box", neverRun, stuckCopy)
	code, out, _ = runWithStdin(t, env, "n\ny\n", "doctor", "--fix")
	if code != 0 || strings.Join(posts(), " ") != "/v1/sets/set1/copy/retry" || !strings.Contains(out, "another try of the copy") || strings.Contains(out, "Started the first backup") {
		t.Errorf("terminal: %d %v\n%s", code, posts(), out)
	}

	// A client's first backup uses the client's route.
	env, posts = fixDaemon(t, "device", localapi.DoctorCheck{ID: "last_backup", Status: "todo", Message: "No backup yet", Fix: "bwf backup now",
		Fixes: []localapi.DoctorFix{{Action: localapi.DoctorFixFirstBackup, Question: "Start the first backup now?"}}})
	if code, out, _ = runWithStdin(t, env, "", "doctor", "--fix", "--yes"); code != 0 || strings.Join(posts(), " ") != "/v1/device/run" {
		t.Errorf("client: %d %v\n%s", code, posts(), out)
	}

	// A refused fix is reported and the exit status is 1.
	env, _ = fixDaemon(t, "box", localapi.DoctorCheck{ID: "last_backup", Status: "todo", Message: "x",
		Fixes: []localapi.DoctorFix{{Action: localapi.DoctorFixFirstBackup, SetID: "set2", Question: "Start the first backup of Docs now?"}}})
	if code, out, _ = runWithStdin(t, env, "", "doctor", "--fix", "--yes"); code != 1 || !strings.Contains(out, "already running") {
		t.Errorf("refused: %d\n%s", code, out)
	}

	// Nothing to fix; --yes alone is a usage error.
	env, _ = fixDaemon(t, "box", localapi.DoctorCheck{ID: "folders", Status: "ok", Message: "1 folder"})
	if code, out, _ = runWithStdin(t, env, "", "doctor", "--fix"); code != 0 || !strings.Contains(out, "Nothing for --fix to do.") {
		t.Errorf("none: %d\n%s", code, out)
	}
	if code, _, errs := runWithStdin(t, env, "", "doctor", "--yes"); code != 2 || !strings.Contains(errs, "--fix") {
		t.Errorf("--yes alone: %d %q", code, errs)
	}
}

// TestDoctorFixJSON: --json never asks; the fixes are made only with
// --yes and are in "fixed"; the checks carry their "fixes".
func TestDoctorFixJSON(t *testing.T) {
	withTerminal(t, true)
	env, posts := fixDaemon(t, "box", neverRun)
	code, out, _ := runWithStdin(t, env, "y\n", "doctor", "--fix", "--json")
	if code != 0 || len(posts()) != 0 || !strings.Contains(out, `"fixes"`) || strings.Contains(out, `"fixed"`) {
		t.Errorf("json without --yes: %d %v\n%s", code, posts(), out)
	}
	env, posts = fixDaemon(t, "box", neverRun)
	code, out, _ = runWithStdin(t, env, "", "doctor", "--fix", "--yes", "--json")
	var rep localapi.DoctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil || code != 0 || len(posts()) != 1 ||
		len(rep.Fixed) != 1 || !rep.Fixed[0].Done || rep.Fixed[0].SetID != "set1" {
		t.Errorf("json --yes: %d %v %v\n%s", code, err, posts(), out)
	}
}
