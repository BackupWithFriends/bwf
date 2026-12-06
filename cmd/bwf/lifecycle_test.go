package main

import (
	"strings"
	"testing"
	"time"

	"github.com/bwf/bwf/internal/localapi"
)

// TestLifecycleLine: the one-line lifecycle state of status and partner
// (contracts §22.12).
func TestLifecycleLine(t *testing.T) {
	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	del := at.Add(30 * 24 * time.Hour)
	cases := []struct {
		p    localapi.Partner
		want []string
	}{
		{localapi.Partner{Name: "Bob", Status: localapi.StatusActive}, nil},
		{localapi.Partner{Name: "Bob", Unpair: &localapi.UnpairView{At: at, By: "partner", TheirDataDeleteAt: &del}},
			[]string{"ended by Bob on", "Bob's data here deleted on"}},
		{localapi.Partner{Name: "Bob", Unpair: &localapi.UnpairView{At: at, By: "me", TheirDataFrozen: "here"}},
			[]string{"ended by you on", "kept while frozen"}},
		{localapi.Partner{Name: "Bob", Unpair: &localapi.UnpairView{At: at, By: "partner", Reason: "replaced", TheirDataDeleted: true, MyDataDeleted: true}},
			[]string{"Bob replaced this box on", "Bob's data here deleted;", "your data there is gone"}},
		{localapi.Partner{Name: "Bob", Replace: &localapi.ReplaceView{Candidate: &localapi.CandidateView{}}},
			[]string{"replacement waiting for your confirmation (bwf replace Bob --confirm)"}},
		{localapi.Partner{Name: "Bob", BlockedAt: at}, []string{"blocked since"}},
	}
	for i, tc := range cases {
		got := lifecycleLine(tc.p)
		if len(tc.want) == 0 && got != "" {
			t.Errorf("%d: %q, want nothing", i, got)
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%d: %q lacks %q", i, got, w)
			}
		}
	}
}

// TestLifecycleUsage: the lifecycle commands' usage errors (exit 2).
func TestLifecycleUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"unpair"}, "usage: bwf unpair"},
		{[]string{"unpair", "Bob", "--undo", "--forget"}, "give one of"},
		{[]string{"replace"}, "usage: bwf replace"},
		{[]string{"replace", "Bob", "--confirm", "--decline"}, "give one of"},
		{[]string{"block"}, "usage: bwf block"},
		{[]string{"set", "fetch", "Photos"}, "usage: bwf set fetch"},
		{[]string{"recovery", "adopt"}, "usage: bwf recovery adopt"},
		{[]string{"settings", "--unpair-grace", "x"}, "number of days"},
	} {
		code, _, errs := runCLI(t, map[string]string{"BWF_SOCKET": "/nonexistent/bwfd.sock"}, "", tc.args...)
		if code != 2 || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: %d %q", tc.args, code, errs)
		}
	}
}
