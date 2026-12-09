package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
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
			[]string{"Bob replaced this server on", "Bob's data here deleted;", "your data there is gone"}},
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

// TestReplaceConfirmAsks: bwf replace FRIEND --confirm shows the
// candidate and its six words and confirms only after the user's yes on
// stdin; with no (or nothing) it exits non-zero and confirms nothing.
func TestReplaceConfirmAsks(t *testing.T) {
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "bwfd.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	cand := &localapi.CandidateView{PublicKey: "Y2FuZGlkYXRlLWtleS1jYW5kaWRhdGUta2V5LTMyYj0=", DisplayName: "Alice's new server",
		VerificationPhrase: "tiger noodle tractor tennis cotton violin", Proof: "verified"}
	partner := localapi.Partner{ID: "p1", Name: "Alice", DisplayName: "Alice", Replace: &localapi.ReplaceView{Candidate: cand}}
	var mu sync.Mutex
	var confirms []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/partners/Alice":
			json.NewEncoder(w).Encode(partner)
		case r.Method == "POST" && r.URL.Path == "/v1/partners/p1/replace/confirm":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			confirms = append(confirms, strings.TrimSpace(string(b)))
			mu.Unlock()
			json.NewEncoder(w).Encode(partner)
		default:
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "unknown_api", Message: "unknown"})
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	env := map[string]string{"BWF_SOCKET": socket}

	for _, answer := range []string{"n\n", ""} {
		code, _, errs := runCLI(t, env, answer, "replace", "Alice", "--confirm")
		if code == 0 || !strings.Contains(errs, cand.VerificationPhrase) || !strings.Contains(errs, "not confirmed") {
			t.Errorf("answer %q: exit %d, %q", answer, code, errs)
		}
	}
	mu.Lock()
	if len(confirms) != 0 {
		t.Fatalf("confirmed without a yes: %v", confirms)
	}
	mu.Unlock()
	code, out, errs := runCLI(t, env, "y\n", "replace", "Alice", "--confirm")
	if code != 0 || !strings.Contains(out, "is replaced") {
		t.Fatalf("yes: exit %d, %q %q", code, out, errs)
	}
	mu.Lock()
	defer mu.Unlock()
	want := `{"public_key":"` + cand.PublicKey + `","words_match":true}`
	if len(confirms) != 1 || confirms[0] != want {
		t.Errorf("confirm requests %v, want [%s]", confirms, want)
	}
}

// TestDeleteNowTypedName: bwf unpair FRIEND --delete-now, on an active
// pairing (end and delete) and on a frozen ended one, prints the warnings
// of contracts §23.2.8 and calls the daemon only after the typed name;
// --yes is not enough; frozen without --override-freeze names it; and
// dismiss-removal calls its route (contracts §23.10).
func TestDeleteNowTypedName(t *testing.T) {
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "bwfd.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	asOf := time.Date(2026, 12, 5, 11, 30, 0, 0, time.UTC)
	active := localapi.Partner{ID: "p1", Name: "Bob", DisplayName: "Bob", Status: localapi.StatusActive, StorageUsedBytes: 12_300_000_000,
		Hold: localapi.HoldView{AsOf: asOf, BurstHere: true}}
	ended := localapi.Partner{ID: "p2", Name: "Carol", DisplayName: "Carol", Status: localapi.StatusUnpaired,
		Unpair:   &localapi.UnpairView{At: asOf.Add(-time.Hour), By: "me", CanDeleteNow: true},
		Hold:     localapi.HoldView{AsOf: asOf, Here: localapi.HoldArea{FrozenByStorer: true, FrozenByStorerAt: asOf.Add(-2 * time.Hour)}},
		Removals: []localapi.RemovalView{{ID: 1, Kind: "held", Files: 2, Bytes: 8192, Overrode: []string{}, Notified: localapi.RemovalNotifiedPending}}}
	sets := localapi.SetList{Sets: []localapi.Set{
		{ID: "s1", Label: "Photos", Destinations: []localapi.SetDestination{{PartnerID: "p1", Partner: "Bob"}}},
		{ID: "s2", Label: "Docs", Destinations: []localapi.SetDestination{{PartnerID: "p1", Partner: "Bob"}, {PartnerID: "p2", Partner: "Carol"}}},
	}}
	var mu sync.Mutex
	var got []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(b)))
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/partners/Bob":
			json.NewEncoder(w).Encode(active)
		case r.Method == "GET" && r.URL.Path == "/v1/partners/Carol":
			json.NewEncoder(w).Encode(ended)
		case r.Method == "GET" && r.URL.Path == "/v1/sets":
			json.NewEncoder(w).Encode(sets)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/unpair/delete"):
			json.NewEncoder(w).Encode(localapi.DeleteNowResult{DeletedBytes: 12_300_000_000, Partner: active})
		case r.Method == "POST" && r.URL.Path == "/v1/partners/Bob/removal/dismiss":
			json.NewEncoder(w).Encode(active)
		default:
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(localapi.ErrorBody{Error: "unknown_api", Message: "unknown"})
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	env := map[string]string{"BWF_SOCKET": socket}

	code, _, errs := runCLI(t, env, "", "unpair", "Bob", "--delete-now", "--yes")
	if code != 1 || !strings.Contains(errs, "not confirmed") || !strings.Contains(errs, "This also ends the pairing") ||
		!strings.Contains(errs, "(Photos, Docs)") || !strings.Contains(errs, "Left with no friend: Photos.") ||
		!strings.Contains(errs, "all of Bob's data on this server now (12.3 GB)") {
		t.Fatalf("--yes alone: %d %q", code, errs)
	}
	// While the burst alert is on, --confirm-name is refused: the name is
	// typed after the warning (contracts §23.10).
	code, _, errs = runCLI(t, env, "", "unpair", "Bob", "--delete-now", "--confirm-name", "Bob")
	if code != 1 || !strings.Contains(errs, "burst alert is on") || !strings.Contains(errs, "bwf unpair Bob --delete-now without --confirm-name") {
		t.Fatalf("--confirm-name during a burst: %d %q", code, errs)
	}
	code, out, errs := runCLI(t, env, " bob\n", "unpair", "Bob", "--delete-now")
	if code != 0 || !strings.Contains(out, "Deleted 12.3 GB of Bob's data") || !strings.Contains(errs, "Warning: Bob deleted much") {
		t.Fatalf("end and delete: %d %q %q", code, out, errs)
	}
	code, _, errs = runCLI(t, env, "Carol\n", "unpair", "Carol", "--delete-now")
	if code != 1 || !strings.Contains(errs, "delete anyway with --override-freeze") {
		t.Fatalf("frozen without the override: %d %q", code, errs)
	}
	code, _, errs = runCLI(t, env, "", "unpair", "Carol", "--delete-now", "--override-freeze", "--confirm-name", "Carl")
	if code != 1 || !strings.Contains(errs, "You froze Carol's data on this server") || !strings.Contains(errs, "not confirmed") {
		t.Fatalf("wrong --confirm-name: %d %q", code, errs)
	}
	if code, _, errs = runCLI(t, env, "", "unpair", "Carol", "--delete-now", "--override-freeze", "--confirm-name", "carol"); code != 0 {
		t.Fatalf("override: %d %q", code, errs)
	}
	// Forget with a removal not told yet asks first.
	if code, _, errs = runCLI(t, env, "n\n", "unpair", "Carol", "--forget"); code != 1 || !strings.Contains(errs, "has not been told yet") {
		t.Fatalf("forget: %d %q", code, errs)
	}
	if code, out, _ = runCLI(t, env, "", "friend", "Bob", "dismiss-removal"); code != 0 || !strings.Contains(out, "Dismissed") {
		t.Fatalf("dismiss-removal: %d %q", code, out)
	}
	want := []string{
		"GET /v1/partners/Bob", "GET /v1/sets",
		"GET /v1/partners/Bob", "GET /v1/sets",
		"GET /v1/partners/Bob", "GET /v1/sets",
		`POST /v1/partners/p1/unpair/delete {"through":"2026-12-05T11:30:00Z","confirm_burst":true}`,
		"GET /v1/partners/Carol",
		"GET /v1/partners/Carol",
		"GET /v1/partners/Carol",
		`POST /v1/partners/p2/unpair/delete {"through":"2026-12-05T11:30:00Z","confirm_burst":false,"override_freeze":true}`,
		"GET /v1/partners/Carol",
		"POST /v1/partners/Bob/removal/dismiss {}",
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
