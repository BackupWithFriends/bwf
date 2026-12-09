package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// holdDaemon is a fake bwfd for the hold commands.
func holdDaemon(t *testing.T, view localapi.HoldView) (socket string, reqs func() []string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "bwfd.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	var mu sync.Mutex
	var got []string
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	partner := localapi.Partner{ID: "p1", Name: "Bob", DisplayName: "Bob", Hold: view, Warnings: []localapi.Warning{}, Alerts: []localapi.Alert{}}
	putBacks := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(string(body))))
		if strings.HasSuffix(r.URL.Path, "/put-back") {
			putBacks++
		}
		n := putBacks
		mu.Unlock()
		// The partner answers to its id as well as to its name.
		r.URL.Path = strings.Replace(r.URL.Path, "/v1/partners/p1", "/v1/partners/Bob", 1)
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/hold":
			reply(w, 200, localapi.HoldList{Partners: []localapi.HoldPartner{{PartnerID: "p1", Partner: "Bob", Hold: view}}})
		case r.Method == "GET" && r.URL.Path == "/v1/partners/Bob":
			reply(w, 200, partner)
		case r.Method == "PUT" && r.URL.Path == "/v1/partners/Bob/hold":
			v := view
			eff := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
			v.Mine.Pending = &localapi.HoldPending{Value: localapi.HoldValue{Days: 7}, EffectiveAt: &eff}
			reply(w, 200, v)
		case r.Method == "POST" && r.URL.Path == "/v1/partners/Bob/hold/approve":
			reply(w, 200, localapi.HoldActionResult{Released: 3, Message: "Approved: 3 held files deleted now.", Hold: view})
		case r.Method == "POST" && r.URL.Path == "/v1/partners/Bob/hold/put-back":
			// Two calls: the first leaves some for the second.
			rem := int64(0)
			if n%2 == 1 {
				rem = 5
			}
			reply(w, 200, localapi.PutBackResult{PutBack: 2, Remaining: rem, Message: "Put back.", Hold: view})
		case r.Method == "POST" && (r.URL.Path == "/v1/partners/Bob/hold/freeze" || r.URL.Path == "/v1/partners/Bob/hold/unfreeze"):
			v := view
			v.Here.FrozenByOwner = true // Bob froze it: only Bob can unfreeze
			v.Here.FrozenByOwnerAt = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
			reply(w, 200, v)
		case r.Method == "POST" && r.URL.Path == "/v1/partners/Bob/allow-prune":
			reply(w, 400, localapi.ErrorBody{Error: "bad_request", Message: localapi.AllowPruneReplaced})
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/sets/Photos"):
			reply(w, 200, localapi.SetDeleteResult{Set: localapi.Set{ID: strings.Repeat("a", 32), Label: "Photos", LocalRepo: "/data/sets/x/repo"},
				Purges: []localapi.SetPurge{{SetID: strings.Repeat("a", 32), Partner: "Bob", State: localapi.PurgeDeleting}}})
		case r.URL.Path == "/v1/set-purges" || strings.HasPrefix(r.URL.Path, "/v1/set-purges/"):
			reply(w, 200, localapi.SetPurgeList{Purges: []localapi.SetPurge{{SetID: strings.Repeat("a", 32), Partner: "Bob", State: localapi.PurgeHeld, HeldBytes: 4096}}})
		default:
			reply(w, 404, localapi.ErrorBody{Error: "unknown_api", Message: "unknown"})
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func TestCLIHold(t *testing.T) {
	view := localapi.HoldView{
		Mine:   localapi.HoldSetting{Known: true, Value: localapi.HoldValue{Days: 30}},
		Theirs: localapi.HoldSetting{Known: false, Value: localapi.HoldValue{Days: 30}},
		Here: localapi.HoldArea{Supported: true, Effective: localapi.HoldValue{UntilApproved: true}, HeldFiles: 3, HeldBytes: 12288,
			WaitingApproval: true},
		There: localapi.HoldArea{Supported: false},
		AsOf:  time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC),
	}
	socket, reqs := holdDaemon(t, view)
	env := map[string]string{"BWF_SOCKET": socket}

	code, out, errs := runCLI(t, env, "", "hold")
	if code != 0 || !strings.Contains(out, "Bob") || !strings.Contains(out, "waiting for approval") ||
		!strings.Contains(out, "cannot delete yet") || !strings.Contains(out, "not sent yet") {
		t.Fatalf("hold: %d %q %q", code, out, errs)
	}
	code, out, _ = runCLI(t, env, "", "hold", "Bob", "set", "7d")
	if code != 0 || !strings.Contains(out, "becomes 7 days on") {
		t.Fatalf("hold set: %d %q", code, out)
	}
	if code, _, errs := runCLI(t, env, "", "hold", "Bob", "set", "6"); code != 2 || !strings.Contains(errs, "7 to 365") {
		t.Fatalf("hold set 6: %d %q", code, errs)
	}
	// approve warns on stderr and reads the friend's typed name from
	// stdin (contracts §23.2.8): a wrong name, and --yes alone, are not
	// enough; --confirm-name is, trimmed and ignoring case.
	code, _, errs = runCLI(t, env, "Alice\n", "hold", "Bob", "approve")
	if code != 1 || !strings.Contains(errs, "This deletes 3 held files") || !strings.Contains(errs, "Type Bob's name to confirm:") || !strings.Contains(errs, "not confirmed") {
		t.Fatalf("approve, wrong name: %d %q", code, errs)
	}
	if code, _, errs := runCLI(t, env, "", "hold", "Bob", "approve", "--yes"); code != 1 || !strings.Contains(errs, "not confirmed") {
		t.Fatalf("approve --yes without the name: %d %q", code, errs)
	}
	code, out, _ = runCLI(t, env, "", "hold", "Bob", "approve", "--confirm-name", " bob ")
	if code != 0 || !strings.Contains(out, "Approved: 3") {
		t.Fatalf("approve --confirm-name: %d %q", code, out)
	}
	// put-back here repeats until nothing is left.
	code, out, errs = runCLI(t, env, "", "hold", "Bob", "put-back", "--set", strings.Repeat("b", 32))
	if code != 0 || !strings.Contains(errs, "5 left") || !strings.Contains(out, "Put back.") {
		t.Fatalf("put-back: %d %q %q", code, out, errs)
	}
	// Given by id, the friend is still named by its name.
	code, out, _ = runCLI(t, env, "", "unfreeze", "p1", "--here")
	if code != 0 || !strings.Contains(out, "only Bob can unfreeze it") || strings.Contains(out, "p1") {
		t.Fatalf("unfreeze: %d %q", code, out)
	}
	if code, _, _ := runCLI(t, env, "", "freeze", "Bob", "--here", "--there"); code != 2 {
		t.Fatalf("freeze --here --there: %d", code)
	}
	code, _, errs = runCLI(t, env, "", "friend", "Bob", "allow-prune")
	if code != 1 || !strings.Contains(errs, "replaced by the delete hold") {
		t.Fatalf("allow-prune: %d %q", code, errs)
	}
	code, out, _ = runCLI(t, env, "", "set", "delete", "Photos", "--purge-friends")
	if code != 0 || !strings.Contains(out, "Bob: its copy is deleted there") {
		t.Fatalf("set delete --purge-friends: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "set", "purges")
	if code != 0 || !strings.Contains(out, "held (gone there") {
		t.Fatalf("set purges: %d %q", code, out)
	}
	if code, _, _ := runCLI(t, env, "", "set", "purge", strings.Repeat("a", 32), "--cancel", "--from", "Bob"); code != 0 {
		t.Fatalf("set purge --cancel: %d", code)
	}

	a32, b32 := strings.Repeat("a", 32), strings.Repeat("b", 32)
	want := []string{
		"GET /v1/hold",
		`PUT /v1/partners/Bob/hold {"days":7}`,
		"GET /v1/partners/Bob",
		"GET /v1/partners/Bob",
		"GET /v1/partners/Bob",
		`POST /v1/partners/Bob/hold/approve {"through":"2026-12-05T10:00:00Z"}`,
		`POST /v1/partners/Bob/hold/put-back {"where":"here","repositories":["` + b32 + `"]}`,
		`POST /v1/partners/Bob/hold/put-back {"where":"here","repositories":["` + b32 + `"]}`,
		`POST /v1/partners/p1/hold/unfreeze {"where":"here"}`,
		"GET /v1/partners/p1",
		"POST /v1/partners/Bob/allow-prune {}",
		"DELETE /v1/sets/Photos?purge_friends=true",
		"GET /v1/set-purges",
		"DELETE /v1/set-purges/" + a32 + "?partner=Bob",
	}
	if got := reqs(); !slices.Equal(got, want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestCLIApproveBound: the approval sends the as_of of the view it showed
// (later deletes stay held); with the burst alert on, the prompt warns and
// the answer confirms it, and --yes and --confirm-name refuse; pending shortenings that the
// approval lets take effect are named (review finding: the approval was
// not bound to what the user saw).
func TestCLIApproveBound(t *testing.T) {
	asOf := time.Date(2026, 12, 5, 11, 30, 0, 0, time.UTC)
	view := localapi.HoldView{
		Mine: localapi.HoldSetting{Known: true, Value: localapi.HoldValue{UntilApproved: true},
			Pending: &localapi.HoldPending{Value: localapi.HoldValue{Days: 7}}},
		Theirs: localapi.HoldSetting{Known: true, Value: localapi.HoldValue{UntilApproved: true},
			Pending: &localapi.HoldPending{Value: localapi.HoldValue{Days: 14}}},
		Here: localapi.HoldArea{Supported: true, Effective: localapi.HoldValue{UntilApproved: true}, HeldFiles: 1, HeldBytes: 4096,
			WaitingApproval: true},
		AsOf:      asOf,
		BurstHere: true,
	}
	socket, reqs := holdDaemon(t, view)
	env := map[string]string{"BWF_SOCKET": socket}
	code, _, errs := runCLI(t, env, "", "hold", "Bob", "approve", "--yes")
	if code != 1 || !strings.Contains(errs, "burst alert is on") || !strings.Contains(errs, "not confirmed") {
		t.Fatalf("approve --yes during a burst: %d %q", code, errs)
	}
	// --confirm-name does not pass the burst warning unseen (as --yes
	// did not in M7).
	code, _, errs = runCLI(t, env, "", "hold", "Bob", "approve", "--confirm-name", "Bob")
	if code != 1 || !strings.Contains(errs, "burst alert is on") || !strings.Contains(errs, "without --confirm-name") {
		t.Fatalf("approve --confirm-name during a burst: %d %q", code, errs)
	}
	code, out, errs := runCLI(t, env, "Bob\n", "hold", "Bob", "approve")
	if code != 0 || !strings.Contains(out, "Approved") {
		t.Fatalf("approve: %d %q %q", code, out, errs)
	}
	for _, want := range []string{"Warning: Bob deleted much", "bwf freeze Bob --here",
		"Bob's shorter delete hold (14 days) take effect", "your shorter delete hold for Bob (7 days) take effect", "This deletes 1 held files"} {
		if !strings.Contains(errs, want) {
			t.Errorf("the prompt lacks %q: %q", want, errs)
		}
	}
	want := []string{
		"GET /v1/partners/Bob",
		"GET /v1/partners/Bob",
		"GET /v1/partners/Bob",
		`POST /v1/partners/Bob/hold/approve {"through":"2026-12-05T11:30:00Z","confirm_burst":true}`,
	}
	if got := reqs(); !slices.Equal(got, want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestCLIApproveFrozen: while frozen, approve needs --override-freeze
// (and names it), and then sends override_freeze with the typed name
// checked first (contracts §23.2.2, §23.10).
func TestCLIApproveFrozen(t *testing.T) {
	asOf := time.Date(2026, 12, 5, 11, 30, 0, 0, time.UTC)
	view := localapi.HoldView{
		Here: localapi.HoldArea{Supported: true, Effective: localapi.HoldValue{Days: 30}, HeldFiles: 2, HeldBytes: 8192,
			FrozenByOwner: true, FrozenByOwnerAt: asOf.Add(-time.Hour)},
		AsOf: asOf,
	}
	socket, reqs := holdDaemon(t, view)
	env := map[string]string{"BWF_SOCKET": socket}
	code, _, errs := runCLI(t, env, "Bob\n", "hold", "Bob", "approve")
	if code != 1 || !strings.Contains(errs, "bwf hold Bob approve --override-freeze") {
		t.Fatalf("approve while frozen: %d %q", code, errs)
	}
	code, _, errs = runCLI(t, env, "Bobby\n", "hold", "Bob", "approve", "--override-freeze")
	if code != 1 || !strings.Contains(errs, "Bob froze their data on this server") || !strings.Contains(errs, "not confirmed") {
		t.Fatalf("override, wrong name: %d %q", code, errs)
	}
	code, out, errs := runCLI(t, env, "BOB\n", "hold", "Bob", "approve", "--override-freeze")
	if code != 0 || !strings.Contains(out, "Approved") {
		t.Fatalf("override: %d %q %q", code, out, errs)
	}
	want := []string{
		"GET /v1/partners/Bob",
		"GET /v1/partners/Bob",
		"GET /v1/partners/Bob",
		`POST /v1/partners/Bob/hold/approve {"through":"2026-12-05T11:30:00Z","override_freeze":true}`,
	}
	if got := reqs(); !slices.Equal(got, want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestParseHoldValue(t *testing.T) {
	for in, want := range map[string]localapi.HoldValue{"7": {Days: 7}, "30d": {Days: 30}, "365": {Days: 365}, "until-approved": {UntilApproved: true}} {
		if got, err := parseHoldValue(in); err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	for _, in := range []string{"6", "366", "0", "x", "-7", ""} {
		if _, err := parseHoldValue(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestHoldLine(t *testing.T) {
	when := time.Date(2027, 1, 4, 12, 0, 0, 0, time.Local)
	h := localapi.HoldView{
		Here:  localapi.HoldArea{HeldFiles: 2, HeldBytes: 1_200_000_000, NextPurgeAt: when},
		There: localapi.HoldArea{HeldFiles: 1, HeldBytes: 4096, FrozenByStorer: true},
	}
	if got, want := holdLine("Bob", h), "1.2 GB held here until 2027-01-04; 4 KB held there; frozen by Bob"; got != want {
		t.Errorf("holdLine = %q, want %q", got, want)
	}
	h.Here.FrozenByStorer = true
	if got := holdLine("Bob", h); !strings.HasSuffix(got, "frozen by Bob and you") || strings.Contains(got, "until") {
		t.Errorf("holdLine = %q", got)
	}
	if got := holdLine("Bob", localapi.HoldView{}); got != "" {
		t.Errorf("nothing held: %q", got)
	}
}
