package main

import (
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
			job := localapi.RestoreJob{ID: "r1", SetID: "s1", From: tc.from, Target: "/tmp/out", State: localapi.RestoreRunning}
			path, args := "POST /v1/sets/Photos/restore", []string{"restore", "Photos", "--target", "/tmp/out"}
			if tc.from == "box" {
				path, args = "POST /v1/device/restore", []string{"restore", "--target", "/tmp/out"}
			}
			f.Set(path, 200, job)
			code, out, errs := runCLI(t, env, "", args...)
			if code != 0 || !strings.Contains(out, "started from "+tc.want+" into /tmp/out") {
				t.Errorf("start: exit %d %q %q", code, out, errs)
			}
			job.State, job.Files = localapi.RestoreDone, 3
			f.Set(path, 200, job)
			code, out, errs = runCLI(t, env, "", append(args, "--wait")...)
			if code != 0 || !strings.Contains(out, "from "+tc.want+" into /tmp/out.") {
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
