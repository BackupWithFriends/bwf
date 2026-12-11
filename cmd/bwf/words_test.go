package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// The API keeps its values (contracts §30.2); people read words. These
// tests go through the CLI over a fake local API.

// oldOrRaw matches what a person must not read: an old word, or an enum
// value written with an underscore.
var oldOrRaw = regexp.MustCompile(`\b(box|device|partner|enrol\w*|rendezvous|local)\b|\w_\w`)

func TestConnectStatusWords(t *testing.T) {
	states := []string{localapi.LinkNone, localapi.LinkConfirmNeeded, localapi.LinkWaitingBox, localapi.LinkActive, localapi.LinkRevoked}
	for _, st := range states {
		t.Run(st, func(t *testing.T) {
			f := localapitest.New(t)
			f.Set("GET /v1/enrol", 200, localapi.DeviceEnrolment{State: st, BoxName: "Home", DeviceName: "Alex's laptop"})
			code, out, errs := runCLI(t, map[string]string{"BWF_SOCKET": f.Socket}, "", "connect", "status")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			first, _, _ := strings.Cut(out, "\n")
			if want := "Connection: " + linkWords(st); first != want {
				t.Errorf("first line %q, want %q", first, want)
			}
			w := linkWords(st)
			if w == st || oldOrRaw.MatchString(w) || strings.HasPrefix(w, "unknown") {
				t.Errorf("state %q reads %q", st, w)
			}
		})
	}
	if w := linkWords("later_state"); !strings.HasPrefix(w, "unknown (") {
		t.Errorf("an unknown state reads %q", w)
	}
}

func TestEnrolStateWords(t *testing.T) {
	for _, st := range []string{localapi.EnrolWaiting, localapi.EnrolConfirmNeeded, localapi.EnrolDone, localapi.EnrolExpired,
		localapi.EnrolCancelled, localapi.EnrolDeclined, localapi.EnrolFailed} {
		if w := enrolWords(st); oldOrRaw.MatchString(w) || strings.HasPrefix(w, "unknown") {
			t.Errorf("state %q reads %q", st, w)
		}
	}
}

func TestRestoreFromWords(t *testing.T) {
	cases := []struct{ from, want string }{
		{"local", "this server"},
		{"box", "the server"},
		{"Bob", "Bob"},
	}
	for _, tc := range cases {
		t.Run(tc.from, func(t *testing.T) {
			f := localapitest.New(t)
			env := map[string]string{"BWF_SOCKET": f.Socket}
			job := localapi.RestoreJob{ID: "r1", SetID: "s1", From: tc.from, Target: "/tmp/out", State: localapi.RestoreRunning,
				Folders: []localapi.RestoreFolder{{From: "/srv/photos", To: "/tmp/out/photos"}}}
			path, args := "POST /v1/sets/Photos/restore", []string{"restore", "Photos", "--target", "/tmp/out"}
			if tc.from == "box" {
				path, args = "POST /v1/device/restore", []string{"restore", "--target", "/tmp/out"}
			}
			f.Set(path, 200, job)
			code, out, errs := runCLI(t, env, "", args...)
			if code != 0 || !strings.Contains(out, "started from "+tc.want+" (") || !strings.Contains(out, "/srv/photos  ->  /tmp/out/photos") {
				t.Errorf("start: exit %d %q %q", code, out, errs)
			}
			job.State, job.Files = localapi.RestoreDone, 3
			f.Set(path, 200, job)
			code, out, errs = runCLI(t, env, "", append(args, "--wait")...)
			if code != 0 || !strings.Contains(out, "Restored 3 files (0 B) from "+tc.want+".") || !strings.Contains(out, "/srv/photos  ->  /tmp/out/photos") {
				t.Errorf("wait: exit %d %q %q", code, out, errs)
			}
			if tc.from != "Bob" && strings.Contains(out, " "+tc.from+" ") {
				t.Errorf("the raw source shows: %q", out)
			}
		})
	}
}

func TestCopyAndConnWords(t *testing.T) {
	for _, st := range []string{localapi.MirrorIdle, localapi.MirrorCopying, localapi.MirrorWaiting, localapi.MirrorError,
		localapi.MirrorQuotaFull, localapi.MirrorSetLimit, localapi.MirrorUnsupported, localapi.MirrorDamaged} {
		if w := copyWords(st); oldOrRaw.MatchString(w) {
			t.Errorf("copy state %q reads %q", st, w)
		}
	}
	for _, st := range []string{localapi.DeviceConnected, localapi.DeviceOffline, localapi.DeviceNeverConnected} {
		if w := connWords(st); oldOrRaw.MatchString(w) {
			t.Errorf("connection %q reads %q", st, w)
		}
	}
}

// TestRestoreDestinationsAndPlan: --to FOLDER=DEST and --plan reach the
// API; a plan prints where each folder would go.
func TestRestoreDestinationsAndPlan(t *testing.T) {
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	f.Set("POST /v1/sets/Photos/restore", 200, localapi.RestoreJob{From: "local", Snapshot: "0123456789abcdef", State: localapi.RestorePlanned,
		Folders: []localapi.RestoreFolder{{From: "/srv/photos", To: "/mnt/back"}, {From: "/srv/music", To: "/tmp/out/music"}}})
	code, out, errs := runCLI(t, env, "", "restore", "Photos", "--target", "/tmp/out", "--to", "/srv/photos=/mnt/back", "--to", "/srv/old=", "--plan")
	if code != 0 || !strings.Contains(out, "Restoring snapshot 01234567 from this server would put:") ||
		!strings.Contains(out, "/srv/photos  ->  /mnt/back") || !strings.Contains(out, "/srv/music   ->  /tmp/out/music") {
		t.Fatalf("plan: %d %q %q", code, out, errs)
	}
	calls := f.Calls()
	var req localapi.RestoreRequest
	if len(calls) == 0 || json.Unmarshal([]byte(calls[len(calls)-1].Body), &req) != nil {
		t.Fatalf("calls %+v", calls)
	}
	if !req.Plan || req.Target != "/tmp/out" || len(req.Destinations) != 2 || req.Destinations["/srv/photos"] != "/mnt/back" || req.Destinations["/srv/old"] != "" {
		t.Errorf("request %+v", req)
	}
	if code, _, errs := runCLI(t, env, "", "restore", "Photos", "--to", "nodest"); code == 0 || !strings.Contains(errs, "FOLDER=DEST") {
		t.Errorf("--to without =: %d %q", code, errs)
	}
}
