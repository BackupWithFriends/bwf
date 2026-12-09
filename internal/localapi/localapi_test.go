package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseQuota(t *testing.T) {
	good := []struct {
		in   string
		want uint64
	}{
		{"500G", 500_000_000_000},
		{"500 GB", 500_000_000_000},
		{"500gb", 500_000_000_000},
		{" 500 g ", 500_000_000_000},
		{"1.5T", 1_500_000_000_000},
		{"1.5 tb", 1_500_000_000_000},
		{"2TiB", 2 << 40},
		{"200GiB", 200 << 30},
		{"200gib", 200 << 30},
		{"1KiB", 1024},
		{"0", 0},
		{"0G", 0},
		{"1b", 1},
		{"1", 1},
		{"12345", 12345},
		{"1.0005K", 1000}, // rounded down
		{"0.5KiB", 512},
		{"1.9999B", 1}, // rounded down to whole bytes
		{"9007199254740991", MaxQuota},
		{"9.007199254740991P", MaxQuota},
		{"1M", 1_000_000},
		{"1P", 1e15},
	}
	for _, tc := range good {
		got, err := ParseQuota(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseQuota(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	bad := []string{
		"", "-1", "+1", "5X", "1e3", "1E3", ".5G", "5.G", "1.2.3G", "G",
		"9007199254740992", // 2^53
		"10P", "99999999999999999999999999T",
		"500  G", // two spaces
		"5 0G", "0x10", "1,5T", "1_000",
	}
	for _, in := range bad {
		if got, err := ParseQuota(in); err == nil {
			t.Errorf("ParseQuota(%q) = %d, want an error", in, got)
		}
	}
}

func TestFormatQuota(t *testing.T) {
	cases := []struct {
		in   uint64
		want string
	}{
		{0, "0 B"},
		{999, "999 B"},
		{1000, "1 KB"},
		{1500, "1.5 KB"},
		{500_000_000_000, "500 GB"},
		{1_500_000_000_000, "1.5 TB"},
		{1_999_999_999_999, "1.9 TB"}, // rounded down
		{2 << 40, "2.1 TB"},
		{MaxQuota, "9 PB"},
	}
	for _, tc := range cases {
		if got := FormatQuota(tc.in); got != tc.want {
			t.Errorf("FormatQuota(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Round trip for values with at most one decimal.
	for _, s := range []string{"500 GB", "1.5 TB", "0 B", "7 MB"} {
		n, err := ParseQuota(s)
		if err != nil || FormatQuota(n) != s {
			t.Errorf("round trip %q: %d %v -> %q", s, n, err, FormatQuota(n))
		}
	}
}

// TestQuotaField: a form field's text reads back as the exact value
// (FormatQuota would lower 1 GiB to "1 GB"), in the shortest of a decimal
// unit, a whole binary unit and bytes.
func TestQuotaField(t *testing.T) {
	for _, tc := range []struct {
		in   uint64
		want string
	}{
		{0, "0"},
		{999, "999 B"},
		{500_000_000_000, "500 GB"},
		{1_500_000_000_000, "1.5 TB"},
		{1_250_000_000_000, "1.25 TB"},
		{1_990_000_000_000, "1.99 TB"},
		{214_700_000_000, "214.7 GB"},
		{1 << 30, "1 GiB"},
		{200 << 30, "200 GiB"},
		{3 << 29, "1536 MiB"},
		{1<<30 + 1, "1073741825 B"},
		{MaxQuota, "9007199254740991 B"},
	} {
		if got := QuotaField(tc.in); got != tc.want {
			t.Errorf("QuotaField(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Exact for any value: powers, their neighbours and a spread.
	vals := []uint64{1, 7, 1000, 1024, 999_999, MaxQuota - 1}
	for i := uint(0); i < 53; i++ {
		vals = append(vals, 1<<i, 1<<i+1, 1<<i-1)
	}
	for v := uint64(12345); v < MaxQuota/3; v = v*7 + 13 {
		vals = append(vals, v)
	}
	for _, v := range vals {
		if v == 0 || v > MaxQuota {
			continue
		}
		if n, err := ParseQuota(QuotaField(v)); err != nil || n != v {
			t.Errorf("QuotaField(%d) = %q reads back as %d, %v", v, QuotaField(v), n, err)
		}
	}
}

// fakeDaemon serves h on a unix socket in a short temporary directory.
func fakeDaemon(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

func TestClientMethods(t *testing.T) {
	type call struct{ method, path, body string }
	var calls []call
	mux := http.NewServeMux()
	record := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, call{r.Method, r.URL.EscapedPath(), strings.TrimSpace(string(b))})
	}
	reply := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			record(w, r)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(v)
		}
	}
	mux.Handle("GET /v1/status", reply(Status{Box: BoxStatus{DisplayName: "box"}}))
	mux.Handle("POST /v1/invites", reply(InviteInfo{ID: "i1", Invite: "bwf1:x@y"}))
	mux.Handle("GET /v1/invites/{id}", reply(InviteInfo{ID: "i1", State: InviteWaiting}))
	mux.HandleFunc("DELETE /v1/invites/{id}", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("POST /v1/accept", reply(Partner{ID: "p1", Name: "Alice"}))
	mux.Handle("GET /v1/partners/{ref}", reply(Partner{ID: "p1"}))
	mux.HandleFunc("POST /v1/partners/{ref}/{action}", func(w http.ResponseWriter, r *http.Request) {
		record(w, r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotImplemented)
		io.WriteString(w, `{"error":"not_implemented","message":"not implemented yet (milestone M7)"}`)
	})
	name := "n"
	mux.Handle("GET /v1/settings", reply(Settings{DisplayName: &name}))
	mux.Handle("PUT /v1/settings", reply(Settings{DisplayName: &name}))
	mux.Handle("GET /v1/diagnose", reply(Diagnosis{Summary: "ok"}))
	mux.Handle("GET /v1/events", reply(EventList{Events: []Event{{Kind: "connected", Message: "m"}}}))

	c := NewClient(fakeDaemon(t, mux))
	ctx := context.Background()

	if s, err := c.Status(ctx); err != nil || s.Box.DisplayName != "box" {
		t.Fatalf("Status = %+v, %v", s, err)
	}
	if ii, err := c.CreateInvite(ctx, 5); err != nil || ii.Invite != "bwf1:x@y" {
		t.Fatalf("CreateInvite = %+v, %v", ii, err)
	}
	if ii, err := c.Invite(ctx, "i1"); err != nil || ii.State != InviteWaiting {
		t.Fatalf("Invite = %+v, %v", ii, err)
	}
	if err := c.CancelInvite(ctx, "i1"); err != nil {
		t.Fatal(err)
	}
	if p, err := c.Accept(ctx, "bwf1:secret@host", 7); err != nil || p.Name != "Alice" {
		t.Fatalf("Accept = %+v, %v", p, err)
	}
	if _, err := c.Partner(ctx, "Bob's Pi"); err != nil {
		t.Fatal(err)
	}
	_, err := c.PartnerAction(ctx, "p1", "unpair", nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 501 || ae.Code != CodeNotImplemented ||
		ae.Error() != "not implemented yet (milestone M7)" {
		t.Fatalf("PartnerAction error = %#v", err)
	}
	if s, err := c.Settings(ctx); err != nil || *s.DisplayName != "n" {
		t.Fatalf("Settings = %+v, %v", s, err)
	}
	ep := "1.2.3.4:5"
	if _, err := c.UpdateSettings(ctx, Settings{ManualEndpoint: &ep}); err != nil {
		t.Fatal(err)
	}
	if d, err := c.Diagnose(ctx); err != nil || d.Summary != "ok" {
		t.Fatalf("Diagnose = %+v, %v", d, err)
	}
	if l, err := c.Events(ctx); err != nil || len(l.Events) != 1 || l.Events[0].Kind != "connected" {
		t.Fatalf("Events = %+v, %v", l, err)
	}

	want := []call{
		{"GET", "/v1/status", ""},
		{"POST", "/v1/invites", `{"quota_bytes":5}`},
		{"GET", "/v1/invites/i1", ""},
		{"DELETE", "/v1/invites/i1", ""},
		{"POST", "/v1/accept", `{"invite":"bwf1:secret@host","quota_bytes":7}`},
		{"GET", "/v1/partners/Bob%27s%20Pi", ""},
		{"POST", "/v1/partners/p1/unpair", `{}`},
		{"GET", "/v1/settings", ""},
		{"PUT", "/v1/settings", `{"manual_endpoint":"1.2.3.4:5"}`},
		{"GET", "/v1/diagnose", ""},
		{"GET", "/v1/events", ""},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, calls[i], want[i])
		}
	}
}

func TestClientNotRunning(t *testing.T) {
	dir := t.TempDir()
	c := NewClient(filepath.Join(dir, "missing.sock"))
	_, err := c.Status(context.Background())
	var nr *NotRunningError
	if !errors.As(err, &nr) || !strings.Contains(err.Error(), "bwfd is not running (no socket at ") {
		t.Fatalf("error = %v", err)
	}
}

// TestClientLargeAnswer: an answer above slice 1's 1 MiB bound, as GET
// /v1/status gives on a box near the 1024 device sets of contracts §25.4,
// is read whole; one above maxResponse is refused with a clear error, not
// "malformed JSON".
func TestClientLargeAnswer(t *testing.T) {
	const label = "Old client with a fairly long label for its set"
	n := 0 // sets to answer with
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"role":"box","sets":[`)
		for i := range n {
			if i > 0 {
				io.WriteString(w, ",")
			}
			io.WriteString(w, `{"label":"`+label+`","warnings":[{"code":"restic_unavailable","message":"`+strings.Repeat("x", 1000)+`"}]}`)
		}
		io.WriteString(w, `]}`)
	})
	c := NewClient(fakeDaemon(t, mux))

	n = 2 * 1024 // about 2.3 MB
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatalf("a 2 MB answer: %v", err)
	}
	if len(st.Sets) != n || st.Sets[n-1].Label != label {
		t.Fatalf("read %d sets, want %d", len(st.Sets), n)
	}

	n = maxResponse/1000 + 1 // above maxResponse
	_, err = c.Status(context.Background())
	if err == nil || !strings.Contains(err.Error(), "larger than 64 MiB") {
		t.Fatalf("an answer above maxResponse: %v", err)
	}
}

func TestDefaultPaths(t *testing.T) {
	d, err := DefaultDataDir()
	if err != nil {
		t.Skip(err)
	}
	if filepath.Base(d) != "bwf" || !filepath.IsAbs(d) {
		t.Fatalf("DefaultDataDir = %q", d)
	}
	if got := DefaultSocketPath(d); got != filepath.Join(d, "bwfd.sock") {
		t.Fatalf("DefaultSocketPath = %q", got)
	}
}
