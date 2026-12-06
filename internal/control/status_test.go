package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// TestStatusRoutedByCaller: GET /v1/status reports the repositories of the
// pairing the caller's source address identifies, and nothing else.
func TestStatusRoutedByCaller(t *testing.T) {
	snap := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	var asked []string
	srv := newTestServer(t, ServerConfig{
		Status: func(id string, _ int) (StatusResponse, error) {
			asked = append(asked, id)
			return StatusResponse{Repositories: []RepoStatus{{
				ID: "default", UsedBytes: 8192, QuotaBytes: 1000000, Files: 2, MaxFiles: 100000,
				Initialized: true, LastSnapshotAt: &snap, AppendOnly: true,
			}}}, nil
		},
	})
	c := clientFor(t, srv, nil)
	sr, err := c.Status(context.Background(), partnerAddr, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "p1" {
		t.Fatalf("Status asked for %v, want [p1]", asked)
	}
	if len(sr.Repositories) != 1 {
		t.Fatalf("repositories = %+v", sr.Repositories)
	}
	r := sr.Repositories[0]
	if r.ID != "default" || r.UsedBytes != 8192 || r.QuotaBytes != 1000000 || r.Files != 2 || r.MaxFiles != 100000 ||
		!r.Initialized || r.LastSnapshotAt == nil || !r.LastSnapshotAt.Equal(snap) || !r.AppendOnly ||
		r.PruneWindowUntil != nil || r.GraceUntil != nil {
		t.Fatalf("repository = %+v", r)
	}
}

// TestStatusWireFormat pins the JSON names of contracts §18.1, including
// the nulls.
func TestStatusWireFormat(t *testing.T) {
	srv := newTestServer(t, ServerConfig{
		Status: func(string, int) (StatusResponse, error) {
			return StatusResponse{Repositories: []RepoStatus{{ID: "default", QuotaBytes: 5}}}, nil
		},
	})
	resp, err := http.Get(srv.URL + "/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"repositories":[{"id":"default","used_bytes":0,"quota_bytes":5,"files":0,"max_files":0,` +
		`"repo_initialized":false,"last_snapshot_at":null,"append_only":false,"prune_window_until":null,"grace_until":null,"scrub":null,"held_bytes":0,"held_files":0,"moved_bytes":0,"moved_snapshots":0,"moved_keys":0,"snapshot_files":0}]}`
	if got := strings.TrimSpace(string(raw)); got != want {
		t.Fatalf("body\n%s\nwant\n%s", got, want)
	}
}

// TestStatusUnavailable: without a report (repository not served yet) the
// answer is 503, which the client turns into a ResponseError that counts as
// an answer.
func TestStatusUnavailable(t *testing.T) {
	srv := newTestServer(t, ServerConfig{
		Status: func(string, int) (StatusResponse, error) { return StatusResponse{}, errors.New("walk running") },
	})
	c := clientFor(t, srv, nil)
	_, err := c.Status(context.Background(), partnerAddr, 1)
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != 503 || re.Code != "unavailable" || re.Op != "status" {
		t.Fatalf("err = %#v", err)
	}
	if !Answered(err) {
		t.Fatal("a 503 is an answer")
	}
	if want := "control status to fd00::1: HTTP 503 (unavailable)"; err.Error() != want {
		t.Fatalf("error %q, want %q", err, want)
	}
}

// TestStatusFromOlderPartner: an M4 box answers 501 for /v1/status.
func TestStatusFromOlderPartner(t *testing.T) {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotImplemented)
		w.Write([]byte(`{"error":"not_implemented","message":"status is not implemented yet (milestone M5)"}`))
	}))
	defer hs.Close()
	c := clientFor(t, hs, nil)
	_, err := c.Status(context.Background(), partnerAddr, 1)
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != 501 || re.Code != "not_implemented" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "milestone") {
		t.Fatalf("the partner's free text reached the error: %v", err)
	}
}

// TestStatusToleratesUnknownFields: a newer partner may add fields; the
// client ignores them. A repository id with odd characters is refused.
func TestStatusToleratesUnknownFields(t *testing.T) {
	body := `{"repositories":[{"id":"laptop-1","used_bytes":1,"quota_bytes":2,"future":{"x":1}}],"also_new":true}`
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/status" {
			http.Error(w, "wrong path "+r.URL.Path, 404)
			return
		}
		w.Write([]byte(body))
	}))
	defer hs.Close()
	c := clientFor(t, hs, nil)
	sr, err := c.Status(context.Background(), partnerAddr, 3)
	if err != nil || len(sr.Repositories) != 1 || sr.Repositories[0].ID != "laptop-1" || sr.Repositories[0].UsedBytes != 1 {
		t.Fatalf("%+v, %v", sr, err)
	}
	body = `{"repositories":[{"id":"../x"}]}`
	if _, err := c.Status(context.Background(), partnerAddr, 3); err == nil || !Answered(err) {
		t.Fatalf("bad id accepted: %v", err)
	}
	body = `{"repositories":[{"id":"default","used_bytes":"lots"}]}`
	if _, err := c.Status(context.Background(), partnerAddr, 3); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("malformed accepted: %v", err)
	}
}

// TestAnswered: answers (any HTTP status, a version mismatch, a malformed
// body) are told apart from transport failures, which the liveness ping
// counts as misses.
func TestAnswered(t *testing.T) {
	// A server that answers 500 to hello.
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	c := clientFor(t, hs, nil)
	_, err := c.Hello(context.Background(), partnerAddr)
	if err == nil || !Answered(err) {
		t.Fatalf("500: err = %v, answered = %v", err, Answered(err))
	}
	if want := "control hello to fd00::1: HTTP 500"; err.Error() != want {
		t.Fatalf("error %q, want %q", err, want)
	}
	hs.Close()

	// Nothing listens any more: not an answer.
	_, err = c.Hello(context.Background(), partnerAddr)
	if err == nil || Answered(err) {
		t.Fatalf("refused: err = %v, answered = %v", err, Answered(err))
	}

	// A server that never answers: a timeout is not an answer.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close() // hold it open, say nothing
		}
	}()
	silent := NewClient(ClientConfig{Software: "bwf/c", Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = silent.Hello(ctx, partnerAddr)
	if err == nil || Answered(err) {
		t.Fatalf("silent: err = %v, answered = %v", err, Answered(err))
	}

	if !Answered(nil) || !Answered(fmt.Errorf("wrapped: %w", &VersionError{Protocol: "control API"})) {
		t.Fatal("nil and a version error are answers")
	}
}

// TestStatusRefusesBadLists: a partner's report with an id twice (which
// would make the alerts start and clear on every evaluation) or with more
// than MaxRepositoriesCeiling entries (which would grow the state without
// bound) is refused as a whole (contracts §23.5.5).
func TestStatusRefusesBadLists(t *testing.T) {
	var body string
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer hs.Close()
	c := clientFor(t, hs, nil)

	body = `{"repositories":[{"id":"default","used_bytes":100,"quota_bytes":100},{"id":"default","used_bytes":0,"quota_bytes":100}]}`
	if _, err := c.Status(context.Background(), partnerAddr, 1); err == nil || !strings.Contains(err.Error(), "duplicate repository id") || !Answered(err) {
		t.Fatalf("duplicate ids: %v", err)
	}

	list := func(n int) string {
		var parts []string
		for i := range n {
			parts = append(parts, fmt.Sprintf(`{"id":"r%d"}`, i))
		}
		return `{"repositories":[` + strings.Join(parts, ",") + `]}`
	}
	body = list(MaxRepositoriesCeiling)
	if sr, err := c.Status(context.Background(), partnerAddr, 1); err != nil || len(sr.Repositories) != MaxRepositoriesCeiling {
		t.Fatalf("%d repositories: %d, %v", MaxRepositoriesCeiling, len(sr.Repositories), err)
	}
	body = list(MaxRepositoriesCeiling + 1)
	if _, err := c.Status(context.Background(), partnerAddr, 1); err == nil || !strings.Contains(err.Error(), "more than 1025 repositories") {
		t.Fatalf("%d repositories: %v", MaxRepositoriesCeiling+1, err)
	}
	// A legacy (M7) client accepts 16 and refuses 17.
	legacy := legacyClientFor(t, hs)
	body = list(LegacyMaxRepositories)
	if _, err := legacy.Status(context.Background(), partnerAddr, 1); err != nil {
		t.Fatalf("legacy, 16: %v", err)
	}
	body = list(LegacyMaxRepositories + 1)
	if _, err := legacy.Status(context.Background(), partnerAddr, 1); err == nil || !strings.Contains(err.Error(), "more than 16 repositories") {
		t.Fatalf("legacy, 17: %v", err)
	}
}

// TestStatusTotalsWireFormat pins the M5b additions (contracts §19.6):
// "total" and "max_sets" before the list, set ids in the entries, and the
// pairing's quota repeated in every entry.
func TestStatusTotalsWireFormat(t *testing.T) {
	set := strings.Repeat("0d", 16)
	srv := newTestServer(t, ServerConfig{
		Status: func(string, int) (StatusResponse, error) {
			return StatusResponse{
				Total:   &StatusTotal{UsedBytes: 12288, QuotaBytes: 5, Files: 3, MaxFiles: 7},
				MaxSets: 15,
				Repositories: []RepoStatus{
					{ID: "default", UsedBytes: 4096, Files: 1, QuotaBytes: 5, MaxFiles: 7},
					{ID: set, UsedBytes: 8192, Files: 2, QuotaBytes: 5, MaxFiles: 7},
				},
			}, nil
		},
	})
	resp, err := http.Get(srv.URL + "/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	want := `{"total":{"used_bytes":12288,"quota_bytes":5,"files":3,"max_files":7},"max_sets":15,"repositories":[` +
		`{"id":"default","used_bytes":4096,"quota_bytes":5,"files":1,"max_files":7,"repo_initialized":false,"last_snapshot_at":null,"append_only":false,"prune_window_until":null,"grace_until":null,"scrub":null,"held_bytes":0,"held_files":0,"moved_bytes":0,"moved_snapshots":0,"moved_keys":0,"snapshot_files":0},` +
		`{"id":"` + set + `","used_bytes":8192,"quota_bytes":5,"files":2,"max_files":7,"repo_initialized":false,"last_snapshot_at":null,"append_only":false,"prune_window_until":null,"grace_until":null,"scrub":null,"held_bytes":0,"held_files":0,"moved_bytes":0,"moved_snapshots":0,"moved_keys":0,"snapshot_files":0}]}`
	if got := strings.TrimSpace(string(raw)); got != want {
		t.Fatalf("body\n%s\nwant\n%s", got, want)
	}
	c := clientFor(t, srv, nil)
	sr, err := c.Status(context.Background(), partnerAddr, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sr.MaxSets != 15 || sr.Total == nil || sr.Totals() != *sr.Total || len(sr.Repositories) != 2 {
		t.Fatalf("decoded %+v", sr)
	}
}

// TestTotalsOfOlderPartner: an M5 partner sends no "total": Totals sums
// the entries' usage and takes the first entry's quota, never the sum of
// the quotas; "max_sets" reads 0.
func TestTotalsOfOlderPartner(t *testing.T) {
	var sr StatusResponse
	m5 := `{"repositories":[{"id":"default","used_bytes":8192,"quota_bytes":1000,"files":2,"max_files":100000},` +
		`{"id":"other","used_bytes":4096,"quota_bytes":1000,"files":1,"max_files":100000}]}`
	if err := json.Unmarshal([]byte(m5), &sr); err != nil {
		t.Fatal(err)
	}
	if sr.MaxSets != 0 || sr.Total != nil {
		t.Fatalf("M5 answer decoded as %+v", sr)
	}
	want := StatusTotal{UsedBytes: 12288, QuotaBytes: 1000, Files: 3, MaxFiles: 100000}
	if got := sr.Totals(); got != want {
		t.Fatalf("Totals = %+v, want %+v", got, want)
	}
	if (StatusResponse{}).Totals() != (StatusTotal{}) {
		t.Fatal("Totals of an empty answer")
	}
}
