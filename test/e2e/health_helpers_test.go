package e2e

// Helpers for the M5 health, version and alert tests (plan §10, §16,
// §17 M5).
//
// The tests read the new status fields from raw JSON rather than Go types,
// so that they check the wire names of contracts §18.4 (a renamed field
// fails here, not silently). Schema, per partner in GET /v1/status:
//   - last_liveness_reply_at: time of the last answered control call;
//   - my_data / their_data: {quota_bytes, used_bytes, repositories:[repo],
//     fetched_at, stale, error};
//   - repo = {id, used_bytes, quota_bytes, repo_initialized,
//     last_snapshot_at, append_only, ...}.
// Alert webhook body (contracts §18.5): {event, partner, condition,
// state:"started"|"cleared", time, message, ...}.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// fastHealthTiming returns FastTiming with the M5 intervals shortened
// (contracts §18.8): a 2 s liveness ping with a 1 s timeout (3 misses), a
// 3 s status poll (stale after 15 s) and alert timers in seconds.
func fastHealthTiming(t *testing.T) daemon.Timing {
	t.Helper()
	tm := daemon.FastTiming()
	tm.LivenessInterval = 2 * time.Second
	tm.LivenessTimeout = time.Second
	tm.LivenessMisses = 3
	tm.StatusPoll = 3 * time.Second
	tm.StatusStale = 15 * time.Second
	tm.AlertCheck = time.Second
	tm.AlertRetry = time.Second
	tm.AlertRetryMax = 4 * time.Second
	return tm
}

// startHealthBox is startStorageBox with the M5 fast timers.
func (w *world) startHealthBox(name string, n int) *box {
	w.t.Helper()
	b := w.startBox(name, func(c *daemon.Config) {
		tm := fastHealthTiming(w.t)
		c.Timing = &tm
	})
	bind := w.loopbackAddr(n)
	b.putSettings(map[string]any{"forwarder_bind": bind})
	b.setManualEndpoint()
	return b
}

// restart stops and starts the box on the same UDP port and waits until its
// partner is connected again.
func (b *box) restart(partner string) {
	b.w.t.Helper()
	port := b.status().Box.UDPPort
	b.stop()
	at := time.Now()
	b.cfg.UDPPort = &port
	b.start()
	b.waitPartner(partner, 60*time.Second, at)
}

// rawAPI calls the local API and decodes the JSON answer generically.
func (b *box) rawAPI(method, path string, body any) (int, map[string]any) {
	b.w.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	hc := &http.Client{Timeout: time.Minute, Transport: &http.Transport{
		DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(c, "unix", b.socket)
		}}}
	req, err := http.NewRequest(method, "http://bwf"+path, rd)
	if err != nil {
		b.w.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		b.w.t.Fatalf("%s: %s %s: %v", b.name, method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m
}

// putSettings sends PUT /v1/settings and fails the test unless it is accepted.
func (b *box) putSettings(m map[string]any) {
	b.w.t.Helper()
	if code, out := b.rawAPI(http.MethodPut, "/v1/settings", m); code/100 != 2 {
		b.w.t.Fatalf("%s: PUT /v1/settings %v = %d %v", b.name, redactKeys(m), code, out)
	}
}

// redactKeys is m for log lines, without secrets.
func redactKeys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// rawPartner returns the generic JSON of the named partner in GET /v1/status.
func (b *box) rawPartner(name string) map[string]any {
	b.w.t.Helper()
	_, st := b.rawAPI(http.MethodGet, "/v1/status", nil)
	list, _ := st["partners"].([]any)
	for _, e := range list {
		if m, ok := e.(map[string]any); ok && m["display_name"] == name {
			return m
		}
	}
	b.w.t.Fatalf("%s: no friend %q in %v", b.name, name, st)
	return nil
}

// repoView is one repository of a data view.
type repoView struct {
	Used, Quota  uint64
	Initialized  bool
	LastSnapshot time.Time
	AppendOnly   bool
}

// dataView is "my data on their server" or "their data on my server" of a partner.
type dataView struct {
	Used, Quota uint64 // the view's totals, as bwf status prints them
	Repos       []repoView
	FetchedAt   time.Time
	Stale       bool
	Raw         any
}

func asTime(v any) time.Time {
	s, _ := v.(string)
	tm, _ := time.Parse(time.RFC3339Nano, s)
	return tm
}

func asUint(v any) uint64 {
	f, _ := v.(float64)
	return uint64(f)
}

func parseRepo(m map[string]any) repoView {
	r := repoView{Used: asUint(m["used_bytes"]), Quota: asUint(m["quota_bytes"])}
	r.Initialized, _ = m["repo_initialized"].(bool)
	r.LastSnapshot = asTime(m["last_snapshot_at"])
	r.AppendOnly, _ = m["append_only"].(bool)
	return r
}

// view reads a data view of a raw partner: key "my_data" or "their_data".
func view(p map[string]any, key string) dataView {
	v := p[key]
	m, _ := v.(map[string]any)
	dv := dataView{Raw: v}
	if m == nil {
		return dv
	}
	dv.Used, dv.Quota = asUint(m["used_bytes"]), asUint(m["quota_bytes"])
	dv.FetchedAt = asTime(m["fetched_at"])
	dv.Stale, _ = m["stale"].(bool)
	list, _ := m["repositories"].([]any)
	for _, e := range list {
		if rm, ok := e.(map[string]any); ok {
			dv.Repos = append(dv.Repos, parseRepo(rm))
		}
	}
	return dv
}

// waitFor polls cond every 250 ms until it returns "" (done) or the budget
// ends, then fails with the last reason.
func waitFor(t *testing.T, budget time.Duration, what string, cond func() string) {
	t.Helper()
	deadline := time.Now().Add(budget)
	var why string
	for {
		if why = cond(); why == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v: %s", what, budget, why)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// --- webhook receiver ---

// alertMsg is the documented webhook body (plan §10).
type alertMsg struct {
	Event     string `json:"event"`
	Partner   string `json:"partner"`
	Condition string `json:"condition"`
	State     string `json:"state"`
	Time      string `json:"time"`
	Message   string `json:"message"`
}

// webhook is a local HTTP receiver of alert deliveries.
type webhook struct {
	URL  string
	mu   sync.Mutex
	msgs []alertMsg
	fail int // answer 500 to this many next requests
}

func newWebhook(t *testing.T) *webhook {
	wh := &webhook{}
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var m alertMsg
		if err := json.Unmarshal(raw, &m); err != nil || r.Method != http.MethodPost {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		wh.mu.Lock()
		defer wh.mu.Unlock()
		if wh.fail > 0 {
			wh.fail--
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		wh.msgs = append(wh.msgs, m)
		rw.WriteHeader(http.StatusOK)
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	wh.URL = "http://" + ln.Addr().String() + "/alert"
	return wh
}

// count returns how many deliveries have exactly this condition and state.
func (wh *webhook) count(condition, state string) int {
	wh.mu.Lock()
	defer wh.mu.Unlock()
	n := 0
	for _, m := range wh.msgs {
		if m.Condition == condition && m.State == state {
			n++
		}
	}
	return n
}

// sequence is the deliveries as "condition state" strings, in order.
func (wh *webhook) sequence() []string {
	var out []string
	for _, m := range wh.all() {
		out = append(out, m.Condition+" "+m.State)
	}
	return out
}

func (wh *webhook) all() []alertMsg {
	wh.mu.Lock()
	defer wh.mu.Unlock()
	return append([]alertMsg(nil), wh.msgs...)
}

// alertSettings is the body of PUT /v1/settings that turns alerts on with
// short thresholds (contracts §18.4). The delivery back-off comes from
// fastHealthTiming (Timing.AlertRetry), not from the settings.
func alertSettings(webhookURL string, extra map[string]any) map[string]any {
	a := map[string]any{
		"webhook_url":         webhookURL,
		"unreachable_after_s": 8,
		"snapshot_max_age_s":  0, // off: no snapshot in these tests
		"quota_percent":       90,
	}
	for k, v := range extra {
		a[k] = v
	}
	return map[string]any{"alerts": a}
}

// --- fake SMTP server (insecure localhost mode only) ---

type smtpMail struct{ From, To, Data string }

type fakeSMTP struct {
	Host string
	Port int
	mu   sync.Mutex
	mail []smtpMail
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSMTP{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

// serve speaks just enough SMTP for net/smtp: no STARTTLS, no AUTH
// extension offered (net/smtp refuses plain AUTH on a non-TLS, non-localhost
// link but allows it to 127.0.0.1; if the daemon authenticates, AUTH
// PLAIN is accepted below).
func (s *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	tp := textproto.NewConn(c)
	tp.PrintfLine("220 fake ESMTP")
	var m smtpMail
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			tp.PrintfLine("250-fake")
			tp.PrintfLine("250 AUTH PLAIN")
		case strings.HasPrefix(up, "HELO"):
			tp.PrintfLine("250 fake")
		case strings.HasPrefix(up, "AUTH"):
			tp.PrintfLine("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			m.From = strings.Trim(line[len("MAIL FROM:"):], " <>")
			tp.PrintfLine("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			m.To = strings.Trim(line[len("RCPT TO:"):], " <>")
			tp.PrintfLine("250 ok")
		case up == "DATA":
			tp.PrintfLine("354 go")
			d, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			m.Data = string(d)
			s.mu.Lock()
			s.mail = append(s.mail, m)
			s.mu.Unlock()
			m = smtpMail{}
			tp.PrintfLine("250 queued")
		case up == "QUIT":
			tp.PrintfLine("221 bye")
			return
		default:
			tp.PrintfLine("250 ok")
		}
	}
}

func (s *fakeSMTP) mails() []smtpMail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]smtpMail(nil), s.mail...)
}

// dump is v as JSON, for failure messages.
func dump(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
