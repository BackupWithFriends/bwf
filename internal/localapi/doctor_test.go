package localapi

import (
	"strings"
	"testing"
	"time"
)

func TestDoctorHelpers(t *testing.T) {
	for st, w := range map[string]string{DoctorOK: "OK", DoctorTodo: "TODO", DoctorWarn: "WARN", DoctorFail: "FAIL", DoctorSkip: "SKIP"} {
		if got := DoctorWord(st); got != w {
			t.Errorf("DoctorWord(%q) = %q", st, got)
		}
	}
	if got := DoctorMissingText([]string{"/a", "/b", "/c"}); got != "Missing: /a, /b, /c" {
		t.Errorf("three: %q", got)
	}
	if got := DoctorMissingText([]string{"/a", "/b", "/c", "/d", "/e"}); got != "Missing: /a, /b, /c and 2 more" {
		t.Errorf("five: %q", got)
	}
	// A time follows a message when it is set, and for a box never seen.
	at := time.Now()
	for _, tc := range []struct {
		c    DoctorCheck
		want bool
	}{
		{DoctorCheck{ID: "last_backup", Status: "ok", At: at}, true},
		{DoctorCheck{ID: "last_backup", Status: "todo"}, false},
		{DoctorCheck{ID: "box", Status: "warn"}, true},
		{DoctorCheck{ID: "box", Status: "fail"}, true},
		{DoctorCheck{ID: "box", Status: "ok"}, false},
		{DoctorCheck{ID: "box", Status: "skip"}, false},
	} {
		if got := tc.c.ShowsTime(); got != tc.want {
			t.Errorf("%+v ShowsTime = %v", tc.c, got)
		}
	}
	ok := DoctorResticCheck(ResticStatus{Available: true, Version: "0.18.1", Source: "env", Path: "/x/restic"})
	if ok.Status != DoctorOK || ok.Message != "restic 0.18.1 (BWF_RESTIC) at /x/restic" {
		t.Errorf("restic ok: %+v", ok)
	}
	bad := DoctorResticCheck(ResticStatus{Error: "restic was not found."})
	if bad.Status != DoctorFail || !strings.Contains(bad.Fix, "BWF_RESTIC") {
		t.Errorf("restic missing: %+v", bad)
	}
}
