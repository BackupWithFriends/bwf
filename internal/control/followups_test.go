package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests of the owner follow-ups after M7 (contracts §23.5, §23.2.5,
// §23.3.4).

// legacyClientFor is clientFor with ClientConfig.Legacy (an M7 client).
func legacyClientFor(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	addr := srv.Listener.Addr().String()
	return NewClient(ClientConfig{
		Software: "bwf/m7",
		Legacy:   true,
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
	})
}

func repoList(n int) []RepoStatus {
	rs := []RepoStatus{{ID: "default"}}
	for i := 1; i < n; i++ {
		rs = append(rs, RepoStatus{ID: fmt.Sprintf("%032x", i)})
	}
	return rs
}

// TestMaxRepositoriesQuery: the server clamps the query (absent or bad:
// 16; 16..1025) and cuts the listing to it, default first; a new client
// sends 1025, a legacy one nothing; LegacyStatus ignores the query.
func TestMaxRepositoriesQuery(t *testing.T) {
	var mu sync.Mutex
	var got []int
	cfg := ServerConfig{Status: func(_ string, max int) (StatusResponse, error) {
		mu.Lock()
		got = append(got, max)
		mu.Unlock()
		return StatusResponse{Repositories: repoList(1100)}, nil
	}}
	srv := newTestServer(t, cfg)
	for _, c := range []struct {
		query string
		want  int
	}{
		{"", 16}, {"?max_repositories=", 16}, {"?max_repositories=abc", 16}, {"?max_repositories=-5", 16},
		{"?max_repositories=3", 16}, {"?max_repositories=16", 16}, {"?max_repositories=100", 100},
		{"?max_repositories=1025", 1025}, {"?max_repositories=2000", 1025}, {"?max_repositories=99999999999999999999", 16},
	} {
		got = nil
		resp, err := http.Get(srv.URL + "/v1/status" + c.query)
		if err != nil {
			t.Fatal(err)
		}
		var sr StatusResponse
		json.NewDecoder(resp.Body).Decode(&sr)
		resp.Body.Close()
		if len(got) != 1 || got[0] != c.want || len(sr.Repositories) != c.want || sr.Repositories[0].ID != "default" {
			t.Errorf("%q: asked %v, listed %d", c.query, got, len(sr.Repositories))
		}
	}

	got = nil
	if sr, err := clientFor(t, srv, nil).Status(context.Background(), partnerAddr, 1); err != nil || len(sr.Repositories) != 1025 || got[0] != 1025 {
		t.Fatalf("new client: %v %v", got, err)
	}
	got = nil
	if sr, err := legacyClientFor(t, srv).Status(context.Background(), partnerAddr, 1); err != nil || len(sr.Repositories) != 16 || got[0] != 16 {
		t.Fatalf("legacy client: %v %v", got, err)
	}

	cfg.LegacyStatus = true
	old := newTestServer(t, cfg)
	got = nil
	if sr, err := clientFor(t, old, nil).Status(context.Background(), partnerAddr, 1); err != nil || len(sr.Repositories) != 16 || got[0] != 16 {
		t.Fatalf("legacy server: %v %v", got, err)
	}
}

// worstEntry is a repository entry with every field at its largest.
func worstEntry(id string) RepoStatus {
	t := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("x", -12*3600))
	var names []string
	for i := range MaxCorruptObjects {
		names = append(names, fmt.Sprintf("data/%064x", i))
	}
	big := int64(math.MaxInt64)
	return RepoStatus{
		ID: id, UsedBytes: math.MaxUint64, QuotaBytes: math.MaxUint64, Files: big, MaxFiles: big,
		Initialized: true, LastSnapshotAt: &t, AppendOnly: true, PruneWindowUntil: &t, GraceUntil: &t,
		Scrub:     &ScrubStatus{LastPassAt: t, CheckedFiles: math.MaxInt, CorruptFiles: math.MaxInt, CorruptObjects: names},
		HeldBytes: big, HeldFiles: big, MovedBytes: big, MovedSnapshots: big, MovedKeys: big, SnapshotFiles: big,
		WeekMovedBytes: big,
	}
}

// worstAnswer is the largest status answer with n entries.
func worstAnswer(n int) StatusResponse {
	t := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("x", -12*3600))
	big := int64(math.MaxInt64)
	setting := HoldSetting{Known: true, Value: HoldValue{Days: 365}, Since: t, Pending: &HoldPending{Value: HoldValue{Days: 365}, RecordedAt: t, EffectiveAt: &t}}
	sr := StatusResponse{
		Total:   &StatusTotal{UsedBytes: math.MaxUint64, QuotaBytes: math.MaxUint64, Files: big, MaxFiles: big},
		MaxSets: 1024,
		Hold: &HoldReport{Storer: setting, Owner: setting, Effective: HoldValue{Days: 365}, FrozenByOwner: true,
			FrozenByOwnerAt: &t, FrozenByStorer: true, FrozenByStorerAt: &t, ApprovedThrough: &t, HeldBytes: big, HeldFiles: big,
			OldestHeldAt: &t, NextPurgeAt: &t, WindowS: big, MovedBytes: big, MovedSnapshots: big, WeekWindowS: big, WeekMovedBytes: big},
		Lifecycle:        1,
		Unpair:           &UnpairReport{At: t, By: UnpairByStorer, Reason: ReasonReplaced, DeleteAt: &t, Deleted: true, Frozen: true, WaitingApproval: true},
		RecoveryIdentity: &IdentityReport{PublicKey: make([]byte, 32), RegisteredAt: t},
	}
	for i := range n {
		id := "default"
		if i > 0 {
			id = fmt.Sprintf("%032x", i)
		}
		sr.Repositories = append(sr.Repositories, worstEntry(id))
	}
	for i := range MaxRemovals {
		sr.Removals = append(sr.Removals, RemovalNotice{ID: MaxRemovalID - int64(i), At: t, Kind: RemovalArea,
			Files: big, Bytes: big, Overrode: slices.Clone(overrodeOrder), PairingEnded: true})
	}
	return sr
}

// TestWorstCaseStatusFits: the largest 1025-entry answer fits the new
// client's 4 MiB, and the largest 16-entry answer (what an M7 client is
// sent) fits M7's 64 KiB (contracts §23.5.2).
func TestWorstCaseStatusFits(t *testing.T) {
	for _, c := range []struct {
		n, limit int
	}{{MaxRepositoriesCeiling, maxStatusBody}, {LegacyMaxRepositories, legacyMaxStatusBody}} {
		b, err := json.Marshal(worstAnswer(c.n))
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > c.limit {
			t.Errorf("%d entries: %d bytes, more than %d", c.n, len(b), c.limit)
		}
		t.Logf("%d entries: %d bytes (limit %d)", c.n, len(b), c.limit)
	}
	// And the client takes it.
	body, _ := json.Marshal(worstAnswer(MaxRepositoriesCeiling))
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	defer hs.Close()
	sr, err := clientFor(t, hs, nil).Status(context.Background(), partnerAddr, 1)
	if err != nil || len(sr.Repositories) != MaxRepositoriesCeiling || len(sr.Removals) != MaxRemovals {
		t.Fatalf("%v", err)
	}
}

// TestStatusBodyLimit: the client accepts 4 MiB, not one byte more; a
// legacy client 64 KiB.
func TestStatusBodyLimit(t *testing.T) {
	var body []byte
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	defer hs.Close()
	pad := func(n int) []byte {
		b := []byte(`{"repositories":[]}`)
		return append(b, bytes.Repeat([]byte(" "), n-len(b))...)
	}
	c, legacy := clientFor(t, hs, nil), legacyClientFor(t, hs)
	for _, x := range []struct {
		c     *Client
		n     int
		valid bool
	}{
		{c, maxStatusBody, true}, {c, maxStatusBody + 1, false},
		{legacy, legacyMaxStatusBody, true}, {legacy, legacyMaxStatusBody + 1, false},
	} {
		body = pad(x.n)
		_, err := x.c.Status(context.Background(), partnerAddr, 1)
		if (err == nil) != x.valid {
			t.Errorf("%d bytes: %v", x.n, err)
		}
	}
}

// TestStatusRemovals: more than 8 removals, a bad id or a negative count
// refuse the answer; unknown kinds and overrode values are dropped; a
// legacy client ignores removals; the week fields are checked.
func TestStatusRemovals(t *testing.T) {
	var body string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
	defer hs.Close()
	c, legacy := clientFor(t, hs, nil), legacyClientFor(t, hs)
	rm := func(s ...string) string {
		return `{"repositories":[],"removals":[` + strings.Join(s, ",") + `]}`
	}
	one := func(id int64, kind string) string {
		return fmt.Sprintf(`{"id":%d,"at":"2027-01-01T00:00:00Z","kind":%q,"files":1,"bytes":2,"overrode":["hold","x","owner_freeze"],"pairing_ended":false}`, id, kind)
	}
	var nine []string
	for i := range 9 {
		nine = append(nine, one(int64(i+1), "held"))
	}
	body = rm(nine...)
	if _, err := c.Status(context.Background(), partnerAddr, 1); err == nil || !strings.Contains(err.Error(), "more than 8 removals") {
		t.Fatalf("nine: %v", err)
	}
	if sr, err := legacy.Status(context.Background(), partnerAddr, 1); err != nil || sr.Removals != nil {
		t.Fatalf("legacy, nine: %v %v", sr.Removals, err)
	}
	body = rm(nine[:8]...)
	if sr, err := c.Status(context.Background(), partnerAddr, 1); err != nil || len(sr.Removals) != 8 {
		t.Fatalf("eight: %v", err)
	}
	for _, bad := range []string{one(0, "held"), one(MaxRemovalID+1, "held"),
		`{"id":1,"kind":"held","files":-1,"bytes":0}`, `{"id":1,"kind":"held","files":0,"bytes":-1}`} {
		body = rm(bad)
		if _, err := c.Status(context.Background(), partnerAddr, 1); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	body = rm(one(3, "held"), one(4, "set"), one(5, "area"))
	sr, err := c.Status(context.Background(), partnerAddr, 1)
	if err != nil || len(sr.Removals) != 2 || sr.Removals[0].ID != 3 || sr.Removals[1].ID != 5 ||
		!slices.Equal(sr.Removals[0].Overrode, []string{"owner_freeze", "hold"}) {
		t.Fatalf("drops: %+v %v", sr.Removals, err)
	}

	// The week fields: omitted while 0, refused when negative.
	b, _ := json.Marshal(StatusResponse{Repositories: []RepoStatus{{ID: "default"}}, Hold: &HoldReport{Effective: HoldValue{Days: 30},
		Storer: HoldSetting{Value: HoldValue{Days: 30}}, Owner: HoldSetting{Value: HoldValue{Days: 30}}}})
	if bytes.Contains(b, []byte("week_")) {
		t.Fatalf("week fields not omitted: %s", b)
	}
	b, _ = json.Marshal(StatusResponse{Repositories: []RepoStatus{{ID: "default", WeekMovedBytes: 7}}, Hold: &HoldReport{WeekWindowS: 604800, WeekMovedBytes: 9}})
	if !bytes.Contains(b, []byte(`"week_moved_bytes":7`)) || !bytes.Contains(b, []byte(`"week_window_s":604800,"week_moved_bytes":9`)) {
		t.Fatalf("week fields: %s", b)
	}
	for _, bad := range []string{
		`{"repositories":[{"id":"default","week_moved_bytes":-1}]}`,
		`{"repositories":[],"hold":{"storer":{"value":{"days":30}},"owner":{"value":{"days":30}},"effective":{"days":30},"week_window_s":-1}}`,
		`{"repositories":[],"hold":{"storer":{"value":{"days":30}},"owner":{"value":{"days":30}},"effective":{"days":30},"week_moved_bytes":-1}}`,
	} {
		body = bad
		if _, err := c.Status(context.Background(), partnerAddr, 1); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	// A legacy client drops the week fields.
	body = `{"repositories":[{"id":"default","week_moved_bytes":5}],"hold":{"storer":{"value":{"days":30}},"owner":{"value":{"days":30}},"effective":{"days":30},"week_window_s":60,"week_moved_bytes":5}}`
	if sr, err := legacy.Status(context.Background(), partnerAddr, 1); err != nil || sr.Hold.WeekWindowS != 0 || sr.Repositories[0].WeekMovedBytes != 0 {
		t.Fatalf("legacy week: %+v %v", sr, err)
	}
}

// TestRemovalEndpoint: POST /v1/removal's validation and answers.
func TestRemovalEndpoint(t *testing.T) {
	var got []RemovalNotice
	var fail error
	srv := newTestServer(t, ServerConfig{Removal: func(id string, n RemovalNotice) error {
		if id != "p1" {
			t.Errorf("pairing %s", id)
		}
		if fail != nil {
			return fail
		}
		got = append(got, n)
		return nil
	}})
	post := func(body string) (int, string) {
		resp, err := http.Post(srv.URL+"/v1/removal", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := post(`{"id":7,"at":"2027-01-01T00:00:00Z","kind":"held","files":3,"bytes":4,"overrode":["grace","bogus","owner_freeze","grace"],"pairing_ended":false}`)
	if code != 200 || strings.TrimSpace(body) != `{"id":7}` || len(got) != 1 || !slices.Equal(got[0].Overrode, []string{"owner_freeze", "grace"}) {
		t.Fatalf("push: %d %s %+v", code, body, got)
	}
	for _, bad := range []string{`{`, `{"id":0,"kind":"held"}`, `{"id":9007199254740992,"kind":"held"}`,
		`{"id":1,"kind":"set"}`, `{"id":1,"kind":"held","files":-1}`, `{"id":1,"kind":"area","bytes":-1}`} {
		if code, _ := post(bad); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if code, _ := post(`{"id":1,"kind":"held","pad":"` + strings.Repeat("x", 5000) + `"}`); code != 413 {
		t.Errorf("large body: %d", code)
	}
	fail = fmt.Errorf("wrapped: %w", ErrTooMany)
	if code, body := post(`{"id":8,"kind":"held"}`); code != 429 || !strings.Contains(body, "too_many") {
		t.Errorf("rate bound: %d %s", code, body)
	}
	fail = errors.New("disk")
	if code, _ := post(`{"id":8,"kind":"held"}`); code != 503 {
		t.Errorf("store error: %d", code)
	}
	fail = nil
	if resp, _ := http.Get(srv.URL + "/v1/removal"); resp.StatusCode != 405 {
		t.Errorf("GET: %d", resp.StatusCode)
	}

	// The client.
	c := clientFor(t, srv, nil)
	if err := c.Removal(context.Background(), partnerAddr, 1, RemovalNotice{ID: 9, Kind: RemovalArea, PairingEnded: true}); err != nil {
		t.Fatal(err)
	}
	if last := got[len(got)-1]; last.ID != 9 || !last.PairingEnded || last.Overrode == nil {
		t.Fatalf("client sent %+v", last)
	}
	// An older box: 404, which RemovalUnsupported recognises.
	old := newTestServer(t, ServerConfig{})
	err := clientFor(t, old, nil).Removal(context.Background(), partnerAddr, 1, RemovalNotice{ID: 1, Kind: RemovalHeld})
	if !RemovalUnsupported(err) || Conflict(err) != "" {
		t.Fatalf("older server: %v", err)
	}
	// An unknown peer: 403.
	stranger := newTestServer(t, ServerConfig{Identify: func(netip.Addr) (string, bool) { return "", false },
		Removal: func(string, RemovalNotice) error { t.Error("called for a stranger"); return nil }})
	resp, _ := http.Post(stranger.URL+"/v1/removal", "application/json", strings.NewReader(`{"id":1,"kind":"held"}`))
	if resp.StatusCode != 403 {
		t.Fatalf("stranger: %d", resp.StatusCode)
	}
	// A 429 or a 503 is not "unsupported".
	for _, st := range []int{429, 503, 400} {
		if RemovalUnsupported(&ResponseError{Status: st}) {
			t.Errorf("%d counted as unsupported", st)
		}
	}
	for _, st := range []int{404, 405, 501} {
		if !RemovalUnsupported(&ResponseError{Status: st}) {
			t.Errorf("%d not counted as unsupported", st)
		}
	}
}
