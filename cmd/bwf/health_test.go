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

	"github.com/bwf/bwf/internal/localapi"
)

// healthDaemon is a fake bwfd local API with the M5 health and alert
// answers.
type healthDaemon struct {
	socket string
	mu     sync.Mutex
	puts   []string // bodies of PUT /v1/settings
	tests  int
}

func newHealthDaemon(t *testing.T, testOK bool) *healthDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := &healthDaemon{socket: filepath.Join(dir, "bwfd.sock")}
	ln, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	snap := snapTime
	fetched := time.Now().Add(-time.Hour)
	mine := localapi.RepoStatus{ID: "default", RepoURL: "rest:http://127.0.0.1:8431/", UsedBytes: 95e9, QuotaBytes: 100e9,
		Files: 1200, MaxFiles: 1_000_000, Initialized: true, LastSnapshotAt: &snap, AppendOnly: true}
	theirs := localapi.RepoStatus{ID: "default", UsedBytes: 0, QuotaBytes: 200e9, MaxFiles: 1_000_000, AppendOnly: true}
	partners := []localapi.Partner{
		{
			ID: "p1", Name: "Alice's NAS", DisplayName: "Alice's NAS", Connection: localapi.Connected,
			RepoURL: "rest:http://127.0.0.1:8431/", QuotaReceivedBytes: 100e9, QuotaOfferedBytes: 200e9,
			LastLivenessReplyAt: time.Now(),
			MyData:              localapi.DataView{QuotaBytes: 100e9, UsedBytes: 95e9, Repositories: []localapi.RepoStatus{mine}, FetchedAt: fetched, Stale: true},
			TheirData:           localapi.DataView{QuotaBytes: 200e9, Repositories: []localapi.RepoStatus{theirs}, FetchedAt: time.Now()},
			Warnings: []localapi.Warning{
				{Code: localapi.WarnQuotaHigh, Side: localapi.SideMyData, Repository: "default", Message: "Your data on Alice's NAS's server uses 95% of its quota."},
				{Code: localapi.WarnNotInitialized, Side: localapi.SideTheirData, Repository: "default", Message: "Alice's NAS has not initialised its repository on this server yet."},
			},
			Alerts: []localapi.Alert{{PartnerID: "p1", Partner: "Alice's NAS", Condition: "quota_my_data", Repository: "default",
				Since: time.Now(), Message: "Your data on Alice's NAS's server uses 95% of its quota."}},
		},
		{
			ID: "p2", Name: "Carol", DisplayName: "Carol", Connection: localapi.Connecting, RepoURL: "rest:http://127.0.0.1:8432/",
			QuotaReceivedBytes: 50e9, QuotaOfferedBytes: 50e9,
			MyData:    localapi.DataView{QuotaBytes: 50e9, Repositories: []localapi.RepoStatus{}},
			TheirData: localapi.DataView{QuotaBytes: 50e9, Repositories: []localapi.RepoStatus{}},
			Warnings:  []localapi.Warning{}, Alerts: []localapi.Alert{},
		},
	}
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/status":
			reply(w, 200, localapi.Status{Box: localapi.BoxStatus{DisplayName: "Bob's Pi"}, Partners: partners})
		case "GET /v1/partners/p1":
			reply(w, 200, partners[0])
		case "PUT /v1/settings", "GET /v1/settings":
			if r.Method == "PUT" {
				h.mu.Lock()
				h.puts = append(h.puts, string(body))
				h.mu.Unlock()
			}
			host, port, user, from, to := "smtp.example.org", 587, "bwf", "bwf@example.org", "bob@example.org"
			u, q := int64(259200), 90
			reply(w, 200, localapi.Settings{Alerts: &localapi.AlertSettings{
				Webhook:           "https://*.example.org/…",
				SMTP:              &localapi.SMTPSettings{Host: &host, Port: &port, Username: &user, From: &from, To: &to, PasswordSet: true},
				UnreachableAfterS: &u, QuotaPercent: &q,
			}})
		case "GET /v1/alerts":
			reply(w, 200, localapi.AlertList{Active: partners[0].Alerts, Pending: 1, Destinations: []localapi.AlertDestination{
				{Kind: "webhook", Target: "https://*.example.org/…", Pending: 1, LastError: "webhook https://*.example.org/…: HTTP 500"},
			}})
		case "POST /v1/alerts/test":
			h.mu.Lock()
			h.tests++
			h.mu.Unlock()
			res := localapi.AlertTestDelivery{Kind: "webhook", Target: "https://*.example.org/…", OK: testOK}
			if !testOK {
				res.Error = "webhook https://*.example.org/…: HTTP 500"
			}
			reply(w, 200, localapi.AlertTestResult{Results: []localapi.AlertTestDelivery{res}})
		default:
			reply(w, 404, localapi.ErrorBody{Error: "unknown_api", Message: "unknown"})
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return h
}

func (h *healthDaemon) lastPut(t *testing.T) map[string]any {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.puts) == 0 {
		t.Fatal("no PUT /v1/settings")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(h.puts[len(h.puts)-1]), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

var snapTime = time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)

func TestStatusShowsBothDirections(t *testing.T) {
	h := newHealthDaemon(t, true)
	env := map[string]string{"BWF_SOCKET": h.socket}
	code, out, errs := runCLI(t, env, "", "status")
	if code != 0 {
		t.Fatalf("status: %d %q", code, errs)
	}
	for _, want := range []string{
		"NAME", "CONNECTION", "LAST SEEN", "MY DATA THERE", "THEIR DATA HERE", "REPOSITORY",
		"95 GB of 100 GB (stale)", "0 B of 200 GB", // Alice: stale report; Carol: no report yet
		"? of 50 GB", "never",
		"Alice's NAS: warning: Your data on Alice's NAS's server uses 95% of its quota.",
		"Alice's NAS: ALERT (quota_my_data, since ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	code, out, _ = runCLI(t, env, "", "friend", "p1")
	for _, want := range []string{
		"My data on Alice's NAS's server:", "(stale: reported ", "used               95 GB of 100 GB",
		"initialised        yes", "last snapshot      " + formatTime(snapTime), "Their data on this server:", "initialised        no",
		"Warnings:", "Active alerts:", "last reply",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("friend lacks %q:\n%s", want, out)
		}
	}
	if code != 0 {
		t.Fatalf("friend: %d", code)
	}
	code, out, _ = runCLI(t, env, "", "friend", "p1", "--json")
	var pj localapi.Partner
	if code != 0 || json.Unmarshal([]byte(out), &pj) != nil || len(pj.MyData.Repositories) != 1 {
		t.Fatalf("friend --json: %d %q", code, out)
	}
	code, out, _ = runCLI(t, env, "", "alerts")
	if code != 0 || !strings.Contains(out, "quota_my_data (default)") || !strings.Contains(out, "webhook https://*.example.org/…") ||
		!strings.Contains(out, "waiting          1 notification(s)") || !strings.Contains(out, "last error       webhook") {
		t.Fatalf("alerts: %d\n%s", code, out)
	}
	code, out, _ = runCLI(t, env, "", "alerts", "--json")
	var l localapi.AlertList
	if code != 0 || json.Unmarshal([]byte(out), &l) != nil || len(l.Active) != 1 {
		t.Fatalf("alerts --json: %d %q", code, out)
	}
}

func TestSettingsAlertFlags(t *testing.T) {
	h := newHealthDaemon(t, true)
	env := map[string]string{"BWF_SOCKET": h.socket}

	// The password never comes from the command line.
	code, _, errs := runCLI(t, env, "", "settings", "--alert-smtp-password", "hunter2")
	if code != 2 || !strings.Contains(errs, "only read from standard input") || strings.Contains(errs, "hunter2") {
		t.Fatalf("password on the command line: %d %q", code, errs)
	}
	code, out, errs := runCLI(t, env, "hunter2\n", "settings", "--alert-smtp-host", "smtp.example.org",
		"--alert-smtp-port", "465", "--alert-smtp-user", "bwf", "--alert-smtp-password", "-",
		"--alert-smtp-from", "bwf@example.org", "--alert-smtp-to", "bob@example.org,carol@example.org",
		"--alert-unreachable", "3d", "--alert-snapshot-age", "36h", "--alert-quota-percent", "85")
	if code != 0 || strings.Contains(out, "hunter2") {
		t.Fatalf("settings: %d %q %q", code, out, errs)
	}
	a := h.lastPut(t)["alerts"].(map[string]any)
	smtp := a["smtp"].(map[string]any)
	if smtp["password"] != "hunter2" || smtp["host"] != "smtp.example.org" || smtp["port"] != 465.0 || smtp["to"] != "bob@example.org,carol@example.org" ||
		a["unreachable_after_s"] != 259200.0 || a["snapshot_max_age_s"] != 129600.0 || a["quota_percent"] != 85.0 {
		t.Fatalf("PUT body alerts = %v", a)
	}
	if _, ok := a["webhook_url"]; ok {
		t.Fatalf("webhook sent though not given: %v", a)
	}
	for _, want := range []string{"webhook          https://*.example.org/…", "email login      bwf (password set)", "unreachable      3d", "quota above      90%"} {
		if !strings.Contains(out, want) {
			t.Errorf("settings output lacks %q:\n%s", want, out)
		}
	}

	// The webhook from standard input; "0" turns an alert off.
	code, _, errs = runCLI(t, env, "https://hooks.example.org/T/B/X\n", "settings", "--alert-webhook", "-", "--alert-unreachable", "0")
	if code != 0 {
		t.Fatalf("webhook from stdin: %d %q", code, errs)
	}
	a = h.lastPut(t)["alerts"].(map[string]any)
	if a["webhook_url"] != "https://hooks.example.org/T/B/X" || a["unreachable_after_s"] != 0.0 || a["smtp"] != nil {
		t.Fatalf("PUT body alerts = %v", a)
	}
	// Both from standard input is ambiguous.
	if code, _, errs := runCLI(t, env, "x\ny\n", "settings", "--alert-webhook", "-", "--alert-smtp-password", "-"); code != 2 || !strings.Contains(errs, "only one of") {
		t.Fatalf("both from stdin: %d %q", code, errs)
	}
	if code, _, errs := runCLI(t, env, "", "settings", "--alert-smtp-password", "-"); code != 1 || !strings.Contains(errs, "nothing to read") {
		t.Fatalf("empty stdin: %d %q", code, errs)
	}
	if code, _, errs := runCLI(t, env, "", "settings", "--alert-unreachable", "soon"); code != 2 || !strings.Contains(errs, "invalid duration") {
		t.Fatalf("bad duration: %d %q", code, errs)
	}

	// --test-alert
	code, out, _ = runCLI(t, env, "", "settings", "--test-alert")
	if code != 0 || !strings.Contains(out, "test alert sent by webhook to https://*.example.org/…") {
		t.Fatalf("test alert: %d %q", code, out)
	}
	bad := newHealthDaemon(t, false)
	code, out, errs = runCLI(t, map[string]string{"BWF_SOCKET": bad.socket}, "", "settings", "--test-alert")
	if code != 1 || !strings.Contains(out, "FAILED: webhook") || !strings.Contains(errs, "could not be delivered") {
		t.Fatalf("failed test alert: %d %q %q", code, out, errs)
	}
}

func TestParseDays(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"0": 0, "3d": 72 * time.Hour, "1.5d": 36 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute,
	} {
		if got, err := parseDays(in); err != nil || got != want {
			t.Errorf("parseDays(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "x", "-1d", "-5h", "3w", "9999d"} {
		if _, err := parseDays(in); err == nil {
			t.Errorf("parseDays(%q) accepted", in)
		}
	}
	if formatSeconds(259200) != "3d" || formatSeconds(7200) != "2h" || formatSeconds(90) != "1m30s" || formatSeconds(0) != "off" {
		t.Error("formatSeconds")
	}
}
