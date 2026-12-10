package daemon

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/alert"
	"github.com/backupwithfriends/bwf/internal/control"
	"github.com/backupwithfriends/bwf/internal/household"
	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/state"
	"github.com/backupwithfriends/bwf/internal/storage"
)

// M5b slice 1: backup sets, the household key and the recovery sheet,
// multi-set status and alerts (contracts §19).

func ptr[T any](v T) *T { return &v }

// apiCode returns the local API status and error code of err.
func apiCode(err error) (int, string) {
	var ae *localapi.APIError
	if errors.As(err, &ae) {
		return ae.Status, ae.Code
	}
	return 0, ""
}

// rawCall sends a raw JSON body to the box's local API and returns the
// status code and body.
func (b *testBox) rawCall(method, path, body string) (int, string) {
	b.t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", b.cfg.SocketPath)
	}}}
	req, _ := http.NewRequest(method, "http://bwfd"+path, strings.NewReader(body))
	resp, err := c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestSetCRUD(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	b := w.newBox("Bob", nil)
	c := w.newBox("Carol", nil)
	pairBoxes(t, a, b)
	pairBoxes(t, a, c)
	ctx := context.Background()
	st := a.status()
	if len(st.Sets) != 0 || st.Recovery.Initialized || st.Recovery.Warning != "" {
		t.Fatalf("before any set: sets %v, recovery %+v", st.Sets, st.Recovery)
	}
	var bob, carol localapi.Partner
	for _, p := range st.Partners {
		switch p.DisplayName {
		case "Bob":
			bob = p
		case "Carol":
			carol = p
		}
	}
	// An alias for Carol, to name her by it.
	if err := a.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(carol.ID)
		p.Alias = "caz"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	photos, err := a.api.CreateSet(ctx, localapi.SetRequest{
		Label: ptr("  Photos "), Sources: &[]string{src + "/"}, Destinations: &[]string{"bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if photos.Label != "Photos" || !slices.Equal(photos.Sources, []string{src}) || len(photos.Excludes) != 0 ||
		photos.Excludes == nil || photos.AllFriends || photos.Paused || len(photos.ID) != 32 {
		t.Fatalf("created %+v", photos)
	}
	if len(photos.Destinations) != 1 || photos.Destinations[0].PartnerID != bob.ID || photos.Destinations[0].Partner != "Bob" {
		t.Fatalf("destinations %+v", photos.Destinations)
	}
	sc := photos.Schedule
	if sc.IntervalS != 86400 || sc.JitterS != 1800 || sc.At < "01:00" || sc.At > "04:59" || !state.ValidScheduleAt(sc.At) {
		t.Fatalf("default schedule %+v", sc)
	}
	if photos.Retention != (localapi.SetRetention{KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 12, KeepYearly: 3}) {
		t.Fatalf("default retention %+v", photos.Retention)
	}
	if photos.LocalRepo != filepath.Join(a.cfg.DataDir, "sets", photos.ID, "repo") {
		t.Fatalf("local repo %s", photos.LocalRepo)
	}
	// The first set made the household key: one event, and the warning.
	rs, err := a.api.Recovery(ctx)
	if err != nil || !rs.Initialized || rs.Confirmed || rs.Warning == "" || rs.CreatedAt.IsZero() {
		t.Fatalf("recovery after the first set: %+v %v", rs, err)
	}
	if n := len(eventsOf(t, a, evRecovery)); n != 1 {
		t.Fatalf("%d recovery events", n)
	}
	docs, err := a.api.CreateSet(ctx, localapi.SetRequest{
		Label: ptr("Docs"), Sources: &[]string{src}, AllFriends: ptr(true), Excludes: &[]string{"*.tmp"},
		Schedule:  &localapi.SetScheduleRequest{IntervalS: ptr(int64(6 * 3600)), At: ptr("00:30"), JitterS: ptr(int64(60))},
		Retention: &localapi.SetRetentionRequest{KeepDaily: ptr(3), KeepYearly: ptr(0)}, Paused: ptr(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !docs.AllFriends || len(docs.Destinations) != 2 || docs.Schedule != (localapi.SetSchedule{IntervalS: 21600, At: "00:30", JitterS: 60}) ||
		docs.Retention != (localapi.SetRetention{KeepDaily: 3, KeepWeekly: 4, KeepMonthly: 12}) || !docs.Paused ||
		!slices.Equal(docs.Excludes, []string{"*.tmp"}) {
		t.Fatalf("docs %+v", docs)
	}
	if n := len(eventsOf(t, a, evRecovery)); n != 1 {
		t.Fatalf("a second household key? %d recovery events", n)
	}
	if n := len(eventsOf(t, a, evSets)); n != 2 {
		t.Fatalf("%d sets events", n)
	}

	// Errors, each with its code; none changes anything.
	dataDir := a.cfg.DataDir
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dataDir, link); err != nil {
		t.Fatal(err)
	}
	missingSrc := filepath.Join(t.TempDir(), "foto-does-not-exist")
	cases := []struct {
		name string
		req  localapi.SetRequest
		code int
		msg  string
	}{
		{"no label", localapi.SetRequest{Sources: &[]string{src}}, 400, "label"},
		{"no sources", localapi.SetRequest{Label: ptr("X")}, 400, "sources"},
		{"empty sources", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{}}, 400, "sources"},
		{"relative source", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{"photos"}}, 400, "absolute"},
		{"missing source", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{missingSrc}}, 400, missingSrc + " does not exist on this server"},
		{"data dir", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{dataDir}}, 400, "data directory"},
		{"inside data dir", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{filepath.Join(dataDir, "repos")}}, 400, "data directory"},
		{"symlink to data dir", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{link}}, 400, "data directory"},
		{"duplicate source", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src, src + "/"}}, 400, "twice"},
		{"dup label", localapi.SetRequest{Label: ptr("PHOTOS"), Sources: &[]string{src}}, 409, "already called"},
		{"bad label", localapi.SetRequest{Label: ptr("a\nb"), Sources: &[]string{src}}, 400, "label"},
		{"long label", localapi.SetRequest{Label: ptr(strings.Repeat("x", 65)), Sources: &[]string{src}}, 400, "label"},
		{"unknown friend", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Destinations: &[]string{"Dave"}}, 400, "destinations"},
		{"friend twice", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Destinations: &[]string{"Bob", bob.ID}}, 400, "twice"},
		{"list and all", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Destinations: &[]string{"Bob"}, AllFriends: ptr(true)}, 400, "not both"},
		{"bad interval", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Schedule: &localapi.SetScheduleRequest{IntervalS: ptr(int64(5 * 3600))}}, 400, "schedule"},
		{"bad at", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Schedule: &localapi.SetScheduleRequest{At: ptr("25:00")}}, 400, "schedule"},
		{"jitter too big", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Schedule: &localapi.SetScheduleRequest{JitterS: ptr(int64(7200))}}, 400, "jitter"},
		{"no retention", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Retention: &localapi.SetRetentionRequest{KeepDaily: ptr(0), KeepWeekly: ptr(0), KeepMonthly: ptr(0), KeepYearly: ptr(0)}}, 400, "retention"},
		{"bad exclude", localapi.SetRequest{Label: ptr("X"), Sources: &[]string{src}, Excludes: &[]string{"a\nb"}}, 400, "excludes"},
	}
	for _, tc := range cases {
		_, err := a.api.CreateSet(ctx, tc.req)
		code, _ := apiCode(err)
		if code != tc.code || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: %d %v, want %d containing %q", tc.name, code, err, tc.code, tc.msg)
		}
	}
	// Unknown keys are refused, also inside schedule.
	for _, body := range []string{
		`{"label":"X","sources":[` + jsonString(src) + `],"destinatons":["Bob"]}`,
		`{"label":"X","sources":[` + jsonString(src) + `],"schedule":{"every":3600}}`,
	} {
		if code, out := a.rawCall("POST", "/v1/sets", body); code != 400 || !strings.Contains(out, "unknown field") {
			t.Errorf("unknown key: %d %s", code, out)
		}
	}
	if sets, _ := a.api.Sets(ctx); len(sets.Sets) != 2 {
		t.Fatalf("the failed requests changed the sets: %d", len(sets.Sets))
	}

	// References: id, prefix, label in any case.
	for _, ref := range []string{photos.ID, photos.ID[:6], "photos", "PHOTOS"} {
		if got, err := a.api.Set(ctx, ref); err != nil || got.ID != photos.ID {
			t.Errorf("ref %q: %v", ref, err)
		}
	}
	if _, err := a.api.Set(ctx, "nope"); !hasCode(err, 404) {
		t.Errorf("unknown ref: %v", err)
	}

	// Edit: destinations by alias keep the added_at of friends kept.
	time.Sleep(10 * time.Millisecond)
	ed, err := a.api.UpdateSet(ctx, "Photos", localapi.SetRequest{Destinations: &[]string{"caz", "Bob"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ed.Destinations) != 2 {
		t.Fatalf("after edit %+v", ed.Destinations)
	}
	for _, d := range ed.Destinations {
		if d.PartnerID == bob.ID && !d.AddedAt.Equal(photos.Destinations[0].AddedAt) {
			t.Errorf("Bob's added_at changed: %v -> %v", photos.Destinations[0].AddedAt, d.AddedAt)
		}
		if d.PartnerID == carol.ID && (d.Partner != "caz" || !d.AddedAt.After(photos.CreatedAt)) {
			t.Errorf("Carol: %+v", d)
		}
	}
	// all_friends on clears the list; a list turns it off again.
	ed, err = a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{AllFriends: ptr(true), Label: ptr("Pictures")})
	if err != nil || !ed.AllFriends || ed.Label != "Pictures" || len(ed.Destinations) != 2 {
		t.Fatalf("all friends: %+v %v", ed, err)
	}
	s := a.d.store.Get()
	if b, _ := s.BackupSet(photos.ID); len(b.Destinations) != 0 || b.AllFriendsSince.IsZero() {
		t.Fatalf("stored %+v", b)
	}
	ed, err = a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{Destinations: &[]string{}})
	if err != nil || ed.AllFriends || len(ed.Destinations) != 0 {
		t.Fatalf("home only: %+v %v", ed, err)
	}
	ed, err = a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{
		Schedule: &localapi.SetScheduleRequest{JitterS: ptr(int64(0))}, Paused: ptr(true),
		Retention: &localapi.SetRetentionRequest{KeepWeekly: ptr(9)},
	})
	if err != nil || ed.Schedule.JitterS != 0 || ed.Schedule.IntervalS != 86400 || !ed.Paused || ed.Retention.KeepWeekly != 9 || ed.Retention.KeepDaily != 7 {
		t.Fatalf("partial edit: %+v %v", ed, err)
	}
	// A request that fails late changes nothing (the label comes first).
	if _, err := a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{Label: ptr("Renamed"),
		Retention: &localapi.SetRetentionRequest{KeepDaily: ptr(0), KeepWeekly: ptr(0), KeepMonthly: ptr(0), KeepYearly: ptr(0)}}); !hasCode(err, 400) {
		t.Errorf("bad retention: %v", err)
	}
	if got, _ := a.api.Set(ctx, photos.ID); got.Label != "Pictures" || got.Retention.KeepWeekly != 9 {
		t.Errorf("a failed PUT changed the set: %+v", got)
	}
	if _, err := a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{Label: ptr("docs")}); !hasCode(err, 409) {
		t.Errorf("rename to another set's label: %v", err)
	}
	if _, err := a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{Sources: &[]string{"/nope/nope"}}); !hasCode(err, 400) {
		t.Errorf("edit to a missing source: %v", err)
	}
	if code, out := a.rawCall("PUT", "/v1/sets/"+photos.ID, `{"all_friend":true}`); code != 400 {
		t.Errorf("unknown key in PUT: %d %s", code, out)
	}

	// Delete removes the definition only and says so.
	gone, err := a.api.DeleteSet(ctx, "Docs")
	if err != nil || gone.ID != docs.ID {
		t.Fatalf("delete: %+v %v", gone, err)
	}
	if _, err := a.api.Set(ctx, docs.ID); !hasCode(err, 404) {
		t.Errorf("deleted set still there: %v", err)
	}
	evs := eventsOf(t, a, evSets)
	if last := evs[len(evs)-1].Message; !strings.Contains(last, "data was kept") {
		t.Errorf("delete event %q", last)
	}

	// The household key is in no answer (only the sheet has it, as words).
	key, err := household.ParseKey(a.d.store.Get().Recovery.HouseholdKey)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := household.Sheet(key)
	for _, path := range []string{"/v1/status", "/v1/sets", "/v1/sets/" + photos.ID, "/v1/recovery", "/v1/events", "/v1/partners/Bob", "/v1/settings", "/v1/alerts"} {
		_, out := a.rawCall("GET", path, "")
		if strings.Contains(out, key.Secret().Reveal()) {
			t.Errorf("%s shows the household key", path)
		}
		for _, r := range rows {
			if strings.Contains(out, strings.Join(r[:4], " ")) {
				t.Errorf("%s shows sheet words", path)
			}
		}
	}

	// Removing a pairing strips it from every set (State.RemovePairing),
	// and the daemon starts again.
	if _, err := a.api.UpdateSet(ctx, photos.ID, localapi.SetRequest{Destinations: &[]string{"Bob", "Carol"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.d.removePairing(carol.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.api.Set(ctx, photos.ID); len(got.Destinations) != 1 || got.Destinations[0].PartnerID != bob.ID {
		t.Fatalf("after removing Carol: %+v", got.Destinations)
	}
	a.stop()
	a.start()
	if got, err := a.api.Set(ctx, photos.ID); err != nil || got.Label != "Pictures" {
		t.Fatalf("after a restart: %+v %v", got, err)
	}
}

func hasCode(err error, code int) bool {
	c, _ := apiCode(err)
	return c == code
}

// TestFindSet: refs by id, prefix and label; an ambiguous one is 409.
func TestFindSet(t *testing.T) {
	t.Parallel()
	s := &state.State{Sets: []state.BackupSet{
		{ID: "abcd" + strings.Repeat("0", 28), Label: "One"},
		{ID: "abcd" + strings.Repeat("1", 28), Label: "abcd"},
		{ID: "ef01" + strings.Repeat("2", 28), Label: "Two"},
	}}
	for ref, want := range map[string]string{"one": "One", "ef01": "Two", "abcd0": "One", s.Sets[1].ID: "abcd"} {
		b, err := findSet(s, ref)
		if err != nil || b.Label != want {
			t.Errorf("%q: %v %v", ref, b, err)
		}
	}
	_, err := findSet(s, "abcd")
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != 409 || !strings.Contains(ae.msg, "One") {
		t.Errorf("ambiguous: %v", err)
	}
	if _, err := findSet(s, "abc"); !errors.As(err, &ae) || ae.status != 404 {
		t.Errorf("3 hex characters: %v", err)
	}
}

// TestPerFriendCap: a friend gets at most its own limit of this box's
// sets (contracts §23.5.4): from its report's max_sets, else the last one
// persisted (partner_max_sets), else 15. For a friend named as a
// destination, the sets it already holds (its last report, deleted ones
// included) count too; an all_friends set is not checked (advisory).
func TestPerFriendCap(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	b := w.newBox("Bob", nil)
	pairBoxes(t, a, b)
	ctx := context.Background()
	src := t.TempDir()
	bob := a.status().Partners[0]
	m := a.d.managerFor(bob.ID)
	setReport := func(r *control.StatusResponse) {
		m.mu.Lock()
		m.report, m.reportAt = r, time.Now()
		m.mu.Unlock()
	}
	const limit = 3
	setReport(&control.StatusResponse{MaxSets: limit, Repositories: []control.RepoStatus{{ID: "default"}}})
	for i := range limit {
		if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr(fmt.Sprint("set ", i)), Sources: &[]string{src}, Destinations: &[]string{"Bob"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("fourth"), Sources: &[]string{src}, Destinations: &[]string{"Bob"}})
	if !hasCode(err, 409) || !strings.Contains(err.Error(), "Bob accepts at most 3 of your backup sets and already holds 3") {
		t.Fatalf("4th set to Bob: %v", err)
	}
	home, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("home"), Sources: &[]string{src}})
	if err != nil {
		t.Fatal(err)
	}
	// all_friends is advisory: accepted although Bob is full (Bob's own
	// 403 is the final word for Bob).
	if _, err := a.api.UpdateSet(ctx, home.ID, localapi.SetRequest{AllFriends: ptr(true)}); err != nil {
		t.Fatalf("all friends over Bob's limit: %v", err)
	}
	if _, err := a.api.UpdateSet(ctx, home.ID, localapi.SetRequest{AllFriends: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	// Delete one: Bob's last report still lists it (its data stays there),
	// so the slot is not free.
	sets, _ := a.api.Sets(ctx)
	var mine []string
	for _, s := range sets.Sets {
		if s.ID != home.ID {
			mine = append(mine, s.ID)
		}
	}
	if _, err := a.api.DeleteSet(ctx, mine[0]); err != nil {
		t.Fatal(err)
	}
	report := &control.StatusResponse{MaxSets: limit, Repositories: []control.RepoStatus{{ID: "default"}}}
	for _, id := range mine {
		report.Repositories = append(report.Repositories, control.RepoStatus{ID: id})
	}
	setReport(report)
	if _, err := a.api.UpdateSet(ctx, home.ID, localapi.SetRequest{Destinations: &[]string{"Bob"}}); !hasCode(err, 409) || !strings.Contains(err.Error(), "a deleted set counts until its copy there is purged") {
		t.Fatalf("a deleted set's slot was reused: %v", err)
	}
	// Without the report, the persisted partner_max_sets applies: only
	// the sets defined here count (2), so a third fits and a fourth not.
	setReport(nil)
	if err := a.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(bob.ID)
		p.PartnerMaxSets = limit
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.UpdateSet(ctx, home.ID, localapi.SetRequest{Destinations: &[]string{"Bob"}}); err != nil {
		t.Fatalf("without a report: %v", err)
	}
	if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("over"), Sources: &[]string{src}, Destinations: &[]string{"Bob"}}); !hasCode(err, 409) || !strings.Contains(err.Error(), "at most 3") {
		t.Fatalf("partner_max_sets not applied: %v", err)
	}
	// Nothing known: 15.
	if err := a.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(bob.ID)
		p.PartnerMaxSets = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := (friendCaps{}).limit(*mustPairing(t, a, bob.ID)); got != state.LegacySetsPerFriend {
		t.Fatalf("limit with nothing known = %d, want 15", got)
	}
}

// mustPairing returns box x's pairing id.
func mustPairing(t *testing.T, x *testBox, id string) *state.Pairing {
	t.Helper()
	p, ok := x.d.store.Get().Pairing(id)
	if !ok {
		t.Fatalf("no pairing %s", id)
	}
	return p
}

// TestRecoveryFlow: init, the sheet (the only answer with the key),
// challenge and confirm (wrong positions, 5 attempts, expiry, restart),
// and the warning. The key, created here by recovery init, appears in no
// log line, and a failed confirmation's event names no word or position.
func TestRecoveryFlow(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	logs := &syncBuffer{}
	a := w.newBox("Alice", func(c *Config) {
		c.Now = clock
		c.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ctx := context.Background()

	if _, err := a.api.RecoverySheet(ctx); !hasCode(err, 409) {
		t.Fatalf("sheet without a key: %v", err)
	}
	if _, err := a.api.RecoveryChallenge(ctx); !hasCode(err, 409) {
		t.Fatalf("challenge without a key: %v", err)
	}
	if code, _ := a.rawCall("GET", "/v1/recovery/sheet", ""); code != 404 && code != 405 {
		t.Fatalf("GET of the sheet: %d", code)
	}
	rs, err := a.api.RecoveryInit(ctx)
	if err != nil || !rs.Initialized || rs.Warning != "" {
		t.Fatalf("init: %+v %v", rs, err)
	}
	if _, err := a.api.RecoveryInit(ctx); !hasCode(err, 409) {
		t.Fatalf("second init: %v", err)
	}
	sheet, err := a.api.RecoverySheet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sheet.Format != 1 || len(sheet.Rows) != 8 || len(sheet.Final) != 2 || sheet.Box != "Alice" || sheet.Rendezvous == "" {
		t.Fatalf("sheet %+v", sheet)
	}
	var words []string
	for _, r := range sheet.Rows {
		if len(r) != 5 {
			t.Fatalf("row %v", r)
		}
		words = append(words, r...)
	}
	words = append(words, sheet.Final...)
	key, miscopied, err := household.ParseSheet(words)
	if err != nil || len(miscopied) != 0 {
		t.Fatal(miscopied, err)
	}
	stored, _ := household.ParseKey(a.d.store.Get().Recovery.HouseholdKey)
	if key != stored {
		t.Fatal("the sheet is not the stored key")
	}
	for _, want := range []string{"bwf household recovery sheet (format 1)", "Alice", "1  " + strings.Join(sheet.Rows[0][:4], " ") + " | " + sheet.Rows[0][4],
		sheet.Final[0] + " " + sheet.Final[1], "NOT with a friend", "bwf recovery import"} {
		if !strings.Contains(sheet.Text, want) {
			t.Errorf("sheet text lacks %q:\n%s", want, sheet.Text)
		}
	}
	if rs, _ := a.api.Recovery(ctx); rs.SheetShownAt.IsZero() || rs.Confirmed {
		t.Fatalf("after showing: %+v", rs)
	}

	keyWord := func(pos int) string { r, c := household.KeyWordRow(pos); return sheet.Rows[r-1][c-1] }
	wrongWord := func(pos int) string { return keyWord(pos%32+1) + "x" }
	ch, err := a.api.RecoveryChallenge(ctx)
	if err != nil || len(ch.ID) != 32 || len(ch.Positions) != 4 || !slices.IsSorted(ch.Positions) {
		t.Fatalf("challenge %+v %v", ch, err)
	}
	for i, p := range ch.Positions {
		if p < 1 || p > 32 || (i > 0 && p == ch.Positions[i-1]) {
			t.Fatalf("positions %v", ch.Positions)
		}
	}
	right := make([]string, 4)
	for i, p := range ch.Positions {
		right[i] = keyWord(p)
	}
	if _, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: right[:3]}); !hasCode(err, 400) {
		t.Fatalf("3 words: %v", err)
	}
	typed := slices.Clone(right)
	typed[1] = wrongWord(ch.Positions[1])
	typed[3] = strings.ToUpper(typed[3]) // case does not matter
	res, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: typed})
	if err != nil || res.Confirmed || !slices.Equal(res.Wrong, []int{ch.Positions[1]}) {
		t.Fatalf("one wrong word: %+v %v", res, err)
	}
	// A wrong id is no challenge.
	if _, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: strings.Repeat("0", 32), Words: right}); !hasCode(err, 409) {
		t.Fatalf("wrong id: %v", err)
	}
	// Four more failures void it (five in all).
	for range 4 {
		if res, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: typed}); err != nil || res.Confirmed {
			t.Fatalf("failure: %+v %v", res, err)
		}
	}
	if _, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: right}); !hasCode(err, 409) {
		t.Fatalf("after 5 failures: %v", err)
	}
	// The five failures each recorded an event that gives only how many
	// words were wrong: no word (three of the four typed were right key
	// words) and no position (contracts §19.2.4). Events live in memory,
	// so this is checked before the restart below.
	failed := 0
	for _, e := range eventsOf(t, a, evRecovery) {
		if strings.Contains(e.Message, "confirmation failed") {
			failed++
			if want := "A recovery sheet confirmation failed (1 of 4 words wrong)."; e.Message != want {
				t.Errorf("failed confirmation event %q, want exactly %q", e.Message, want)
			}
		}
	}
	if failed != 5 {
		t.Fatalf("%d failed confirmation events, want 5", failed)
	}
	// Expiry after 30 minutes.
	ch, _ = a.api.RecoveryChallenge(ctx)
	advance(31 * time.Minute)
	if _, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: wordsFor(ch, keyWord)}); !hasCode(err, 409) {
		t.Fatalf("expired: %v", err)
	}
	// A restart forgets the challenge.
	ch, _ = a.api.RecoveryChallenge(ctx)
	a.stop()
	a.start()
	if _, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: wordsFor(ch, keyWord)}); !hasCode(err, 409) {
		t.Fatalf("after a restart: %v", err)
	}

	// A set before confirmation: allowed, with the warning.
	if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Photos"), Sources: &[]string{t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if s := a.status(); s.Recovery.Warning == "" || !strings.Contains(s.Recovery.Warning, "bwf recovery confirm") {
		t.Fatalf("no warning: %+v", s.Recovery)
	}
	ch, _ = a.api.RecoveryChallenge(ctx)
	res, err = a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: wordsFor(ch, keyWord)})
	if err != nil || !res.Confirmed || len(res.Wrong) != 0 || res.Wrong == nil || !res.Recovery.Confirmed || res.Recovery.Warning != "" {
		t.Fatalf("confirm: %+v %v", res, err)
	}
	if _, err := a.api.RecoveryConfirm(ctx, localapi.RecoveryConfirmRequest{ChallengeID: ch.ID, Words: wordsFor(ch, keyWord)}); !hasCode(err, 409) {
		t.Fatalf("a used challenge: %v", err)
	}
	// Showing the sheet again keeps the confirmation.
	if _, err := a.api.RecoverySheet(ctx); err != nil {
		t.Fatal(err)
	}
	if rs, _ := a.api.Recovery(ctx); !rs.Confirmed {
		t.Fatal("showing the sheet cleared the confirmation")
	}
	// (Events are kept in memory: these are since the restart.)
	if n := len(eventsOf(t, a, evRecovery)); n < 2 {
		t.Fatalf("%d recovery events", n)
	}
	for _, e := range eventsOf(t, a, evRecovery) {
		for _, wd := range words {
			if len(wd) > 3 && strings.Contains(e.Message, " "+wd+" ") {
				t.Errorf("event shows a sheet word: %q", e.Message)
			}
		}
	}
	// No log line, from the key's creation by recovery init to here,
	// holds the key in any encoding or a row of its words.
	text := logs.String()
	if !strings.Contains(text, "household key created") {
		t.Fatal("the logs were not captured")
	}
	forms := []string{
		stored.Secret().Reveal(),
		base64.RawURLEncoding.EncodeToString(stored[:]),
		base64.RawStdEncoding.EncodeToString(stored[:]),
		hex.EncodeToString(stored[:]),
		fmt.Sprintf("%v", stored[:]),
		fmt.Sprintf("%x", stored[:16]),
	}
	for _, r := range sheet.Rows {
		forms = append(forms, strings.Join(r[:household.WordsPerRow], " "))
	}
	for _, f := range forms {
		if strings.Contains(text, f) {
			t.Errorf("the logs contain the household key as %q", f)
		}
	}
}

func wordsFor(ch localapi.RecoveryChallenge, keyWord func(int) string) []string {
	out := make([]string, len(ch.Positions))
	for i, p := range ch.Positions {
		out[i] = keyWord(p)
	}
	return out
}

// testSetState is a state with one pairing (Bob, connected 10 days ago)
// and the given sets, for the observation tests.
func testSetState(now time.Time, sets ...state.BackupSet) (*state.State, state.Pairing) {
	p := state.Pairing{ID: strings.Repeat("b", 32), PartnerDisplayName: "Bob", QuotaReceivedBytes: 1000, Status: state.StatusActive,
		CreatedAt: now.Add(-20 * 24 * time.Hour), FirstConnectedAt: now.Add(-10 * 24 * time.Hour)}
	st := &state.State{Settings: state.Settings{Alerts: state.DefaultAlertSettings()}, Pairings: []state.Pairing{p}, Sets: sets}
	return st, p
}

func testSet(n int, label string, added time.Time, dests ...string) state.BackupSet {
	b := state.BackupSet{ID: fmt.Sprintf("%032x", 0x5e7000+n), Label: label, CreatedAt: added}
	for _, d := range dests {
		b.Destinations = append(b.Destinations, state.SetDestination{PairingID: d, AddedAt: added})
	}
	return b
}

func readings(obs []alert.Observation) map[alert.Key]alert.Observation {
	m := map[alert.Key]alert.Observation{}
	for _, o := range obs {
		m[o.Key] = o
	}
	return m
}

// TestSetObservations: alerts over every repository (contracts §19.7).
func TestSetObservations(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	bobID := strings.Repeat("b", 32)
	old := testSet(1, "Photos", now.Add(-8*24*time.Hour), bobID)
	young := testSet(2, "Docs", now.Add(-2*24*time.Hour), bobID)
	st, p := testSetState(now, old, young)
	recent := now.Add(-time.Hour)

	// Two sets each at 50 % of the pairing's quota: the pairing-wide
	// quota alert is on; the entries' quotas are never added up.
	report := &control.StatusResponse{
		Total: &control.StatusTotal{UsedBytes: 1000, QuotaBytes: 1000, Files: 4, MaxFiles: 100000}, MaxSets: 15,
		Repositories: []control.RepoStatus{
			{ID: "default", QuotaBytes: 1000},
			{ID: old.ID, UsedBytes: 500, QuotaBytes: 1000, Initialized: true, LastSnapshotAt: &recent},
			{ID: young.ID, UsedBytes: 500, QuotaBytes: 1000, Initialized: true},
		},
	}
	obs, seen := myDataObservations(st.Settings.Alerts, st, p, report, now)
	r := readings(obs)
	if o := r[alert.Key{Condition: alert.QuotaMyData}]; o.Reading != alert.On {
		t.Errorf("pairing-wide quota: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.SnapshotOld, Repository: old.ID}]; o.Reading != alert.Off {
		t.Errorf("Photos has a fresh snapshot: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.SnapshotOld, Repository: young.ID}]; o.Reading != alert.Off {
		t.Errorf("Docs went there 2 days ago: %+v", o)
	}
	// "default" is not used (sets go there and it was never initialised):
	// no snapshot_old for it, however long ago the pairing connected.
	if o := r[alert.Key{Condition: alert.SnapshotOld, Repository: "default"}]; o.Reading != alert.Off {
		t.Errorf("default suppressed: %+v", o)
	}
	if !slices.Equal(seen, []string{"my_data/" + old.ID, "my_data/" + young.ID}) {
		t.Errorf("seen %v", seen)
	}

	// The partner leaves Photos out of its report: worst case. It was
	// seen initialised, so not_initialized turns on; and with no snapshot
	// for 8 days since it was added, snapshot_old turns on, naming the
	// label.
	p.Health.InitializedSeen = []string{"my_data/" + old.ID}
	report.Repositories = report.Repositories[:1]
	obs, _ = myDataObservations(st.Settings.Alerts, st, p, report, now)
	r = readings(obs)
	if o := r[alert.Key{Condition: alert.NotInitializedMyData, Repository: old.ID}]; o.Reading != alert.On {
		t.Errorf("a set left out of the report: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.SnapshotOld, Repository: old.ID}]; o.Reading != alert.On || !strings.Contains(o.Message, `"Photos"`) {
		t.Errorf("snapshot_old from added_at: %+v", o)
	}
	if o := r[alert.Key{Condition: alert.SnapshotOld, Repository: young.ID}]; o.Reading != alert.Off {
		t.Errorf("young set: %+v", o)
	}
	// With default seen initialised once, its alerts are on again.
	p.Health.InitializedSeen = append(p.Health.InitializedSeen, "my_data/default")
	obs, _ = myDataObservations(st.Settings.Alerts, st, p, report, now)
	if o := readings(obs)[alert.Key{Condition: alert.SnapshotOld, Repository: "default"}]; o.Reading != alert.On {
		t.Errorf("default after it was used: %+v", o)
	}
	// An all-friends set counts from the later of all_friends_since and
	// the pairing's creation; before the first connection it is unknown.
	all := testSet(3, "All", now.Add(-30*24*time.Hour))
	all.AllFriends, all.AllFriendsSince = true, now.Add(-30*24*time.Hour)
	st2, p2 := testSetState(now, all)
	p2.CreatedAt = now.Add(-3 * 24 * time.Hour)
	p2.FirstConnectedAt = now.Add(-3 * 24 * time.Hour)
	obs, _ = myDataObservations(st2.Settings.Alerts, st2, p2, &control.StatusResponse{}, now)
	if o := readings(obs)[alert.Key{Condition: alert.SnapshotOld, Repository: all.ID}]; o.Reading != alert.Off {
		t.Errorf("all friends, pairing 3 days old: %+v", o)
	}
	p2.FirstConnectedAt = time.Time{}
	obs, _ = myDataObservations(st2.Settings.Alerts, st2, p2, &control.StatusResponse{}, now)
	if o := readings(obs)[alert.Key{Condition: alert.SnapshotOld, Repository: all.ID}]; o.Reading != alert.Unknown {
		t.Errorf("never connected: %+v", o)
	}

	// Junk ids in a report: no observation and nothing seen for them.
	junk := &control.StatusResponse{MaxSets: 15}
	for i := range 16 {
		junk.Repositories = append(junk.Repositories, control.RepoStatus{ID: fmt.Sprintf("%032x", i), Initialized: true})
	}
	obs, seen = myDataObservations(st.Settings.Alerts, st, p, junk, now)
	for _, o := range obs {
		if k := o.Key.Repository; k != "" && k != "default" && k != old.ID && k != young.ID {
			t.Errorf("observation for a reported junk id: %+v", o)
		}
	}
	if len(seen) != 0 {
		t.Errorf("junk seen: %v", seen)
	}
}

// TestGoneSetAlertsClear: deleting a set, or no longer sending it to a
// friend, clears its active alerts once, with a message that says why,
// and forgets its initialized_seen entries, in one evaluation; the same
// for a partner's set no longer on this box.
func TestGoneSetAlertsClear(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	b := w.newBox("Bob", nil)
	pairBoxes(t, a, b)
	ctx := context.Background()
	src := t.TempDir()
	mk := func(label string) localapi.Set {
		s, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr(label), Sources: &[]string{src}, Destinations: &[]string{"Bob"}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	kept, moved, deleted := mk("Kept"), mk("Moved"), mk("Deleted")
	bob := a.onlyPartner()
	theirs := fmt.Sprintf("%032x", 0x7e1)
	now := time.Now().UTC()
	err := a.d.store.Update(func(s *state.State) error {
		p, _ := s.Pairing(bob.ID)
		p.Health.InitializedSeen = []string{"my_data/default", "my_data/" + kept.ID, "my_data/" + moved.ID,
			"my_data/" + deleted.ID, "their_data/" + theirs, "bogus/x"}
		p.Health.ActiveAlerts = nil
		for _, id := range []string{kept.ID, moved.ID, deleted.ID} {
			p.Health.ActiveAlerts = append(p.Health.ActiveAlerts,
				state.ActiveAlert{Condition: alert.SnapshotOld, Repository: id, Since: now, Message: "old " + id[:8]})
		}
		p.Health.ActiveAlerts = append(p.Health.ActiveAlerts,
			state.ActiveAlert{Condition: alert.NotInitializedTheirData, Repository: theirs, Since: now, Message: "theirs"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.UpdateSet(ctx, "Moved", localapi.SetRequest{Destinations: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.DeleteSet(ctx, "Deleted"); err != nil {
		t.Fatal(err)
	}
	a.d.evaluateAlerts()
	a.d.evaluateAlerts()
	st := a.d.store.Get()
	p, _ := st.Pairing(bob.ID)
	if !slices.Equal(p.Health.InitializedSeen, []string{"my_data/default", "my_data/" + kept.ID}) {
		t.Errorf("initialized_seen %v", p.Health.InitializedSeen)
	}
	// Kept's alert stays: Bob has not reported, nothing is known.
	if len(p.Health.ActiveAlerts) != 1 || p.Health.ActiveAlerts[0].Repository != kept.ID {
		t.Errorf("active %+v", p.Health.ActiveAlerts)
	}
	var cleared []string
	for _, e := range eventsOf(t, a, evAlert) {
		cleared = append(cleared, e.Message)
	}
	want := []string{
		"Alert cleared (snapshot_old/" + moved.ID + "): Resolved: Moved is no longer sent to Bob.",
		"Alert cleared (snapshot_old/" + deleted.ID + "): Resolved: your backup set " + deleted.ID[:8] + " was deleted on this server; it is no longer sent to Bob.",
		"Alert cleared (not_initialized_their_data/" + theirs + "): Resolved: Bob's backup set " + theirs[:8] + " is no longer on this server.",
	}
	for _, w := range want {
		if n := slices.Index(cleared, w); n < 0 {
			t.Errorf("no event %q in %q", w, cleared)
		}
	}
	if len(cleared) != len(want) {
		t.Errorf("%d alert events, want %d (once each): %q", len(cleared), len(want), cleared)
	}
}

// TestSetStatusAggregation: two boxes with sets both ways. My data shows
// each of my sets with its label, missing ones, orphans, set repo URLs
// and the pairing's totals (never the quotas added up, so no false
// quota_mismatch); their data lists the partner's sets by id only; the
// control status carries total and max_sets.
func TestSetStatusAggregation(t *testing.T) {
	t.Parallel()
	w := newEchoWorld(t)
	a := w.newBox("Alice", m5Config(nil))
	b := w.newBox("Bob", m5Config(nil))
	inv, err := a.api.CreateInvite(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 100_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	ctx := context.Background()
	src := t.TempDir()
	s1, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Photos"), Sources: &[]string{src}, Destinations: &[]string{"Bob"}})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("Docs"), Sources: &[]string{src}, AllFriends: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	var pa localapi.Partner
	pollUntil(t, 15*time.Second, "Alice's report from Bob", func() bool {
		pa = a.onlyPartner()
		return !pa.MyData.FetchedAt.IsZero()
	})
	byID := func(v localapi.DataView) map[string]localapi.RepoStatus {
		m := map[string]localapi.RepoStatus{}
		for _, r := range v.Repositories {
			m[r.ID] = r
		}
		return m
	}
	mine := byID(pa.MyData)
	if len(mine) != 3 || !mine[s1.ID].Missing || mine[s1.ID].Label != "Photos" || !mine[s2.ID].Missing || mine[s2.ID].Label != "Docs" ||
		mine[s1.ID].RepoURL != "rest:http://"+a.bind+":8431/sets/"+s1.ID+"/" || pa.MyData.MaxSets != 64 {
		t.Fatalf("my data before the sets exist there: %+v", pa.MyData)
	}
	// A set not in the report yet still carries its copy state (M6 review).
	if mine[s1.ID].Mirror == nil || mine[s2.ID].Mirror == nil {
		t.Errorf("a set missing from the report has no copy state: %+v", pa.MyData)
	}
	for _, wn := range pa.Warnings {
		if wn.Code == localapi.WarnNotInitialized && wn.Side == localapi.SideMyData {
			t.Errorf("not_initialized with only sets going there: %+v", wn)
		}
	}

	// Alice creates both sets on Bob's box through her forwarder (as
	// restic init and the mirror's uploads would), and a data file.
	fwd := pa.Forwarder
	for _, id := range []string{s1.ID, s2.ID} {
		if code, st := call(t, fwd, "POST", "/sets/"+id+"/?create=true", nil); code != 200 {
			t.Fatalf("create %s: %s", id, st)
		}
		if code, st := call(t, fwd, "POST", "/sets/"+id+"/config", []byte("config "+id)); code != 200 {
			t.Fatalf("config: %s", st)
		}
	}
	data, name := blob("photos", 30_000)
	if code, st := call(t, fwd, "POST", "/sets/"+s1.ID+"/data/"+name, data); code != 200 {
		t.Fatalf("data: %s", st)
	}
	pollUntil(t, 15*time.Second, "Alice sees her sets on Bob's server", func() bool {
		pa = a.onlyPartner()
		m := byID(pa.MyData)
		// The config files alone make UsedBytes > 0; wait for the data
		// file as well (three files in all).
		return m[s1.ID].Initialized && m[s2.ID].Initialized && pa.MyData.Files == 3
	})
	mine = byID(pa.MyData)
	wantTotal := mine["default"].UsedBytes + mine[s1.ID].UsedBytes + mine[s2.ID].UsedBytes
	if pa.MyData.QuotaBytes != 100_000 || pa.MyData.UsedBytes != wantTotal || mine[s1.ID].Missing || mine[s1.ID].QuotaBytes != 100_000 ||
		pa.MyData.Files != 3 || pa.MyData.MaxFiles != storage.MaxFiles(100_000) {
		t.Fatalf("my data totals: %+v", pa.MyData)
	}
	for _, wn := range pa.Warnings {
		if wn.Code == localapi.WarnQuotaMismatch {
			t.Errorf("false quota mismatch: %+v", wn)
		}
	}
	// Bob's view: Alice's sets by id only, no label.
	pb := b.onlyPartner()
	theirs := byID(pb.TheirData)
	if len(theirs) != 3 || theirs[s1.ID].Label != "" || !theirs[s1.ID].Initialized || pb.TheirData.UsedBytes != pa.MyData.UsedBytes {
		t.Fatalf("Bob's view %+v", pb.TheirData)
	}
	raw, _ := json.Marshal(pb)
	if strings.Contains(string(raw), "Photos") || strings.Contains(string(raw), "Docs") {
		t.Fatalf("Bob's friend view shows a label: %s", raw)
	}

	// Deleting Docs on Alice: its copy stays on Bob's box, an orphan.
	if _, err := a.api.DeleteSet(ctx, "Docs"); err != nil {
		t.Fatal(err)
	}
	pa = a.onlyPartner()
	if r := byID(pa.MyData)[s2.ID]; !r.Orphan || r.Label != "" || r.Missing {
		t.Fatalf("deleted set: %+v", r)
	}

	// A partner whose report has no max_sets (an older bwf) gets the
	// sets_unsupported warning.
	m := a.d.managerFor(pa.ID)
	m.mu.Lock()
	r2 := *m.report
	r2.MaxSets, r2.Total = 0, nil
	m.report = &r2
	m.mu.Unlock()
	pa = a.onlyPartner()
	if !slices.ContainsFunc(pa.Warnings, func(w localapi.Warning) bool { return w.Code == localapi.WarnSetsUnsupported }) {
		t.Fatalf("no sets_unsupported warning: %+v", pa.Warnings)
	}
}

// TestSetLabelPrivacy: a set label appears nowhere in what box A sends on
// any tunnel connection, on B's disk, in B's logs or in B's local API
// answers (contracts §19.8; the end-to-end test repeats this with restic).
func TestSetLabelPrivacy(t *testing.T) {
	t.Parallel()
	marker := "bwf-canary-0123456789abcdef"
	var mu sync.Mutex
	var sent []byte
	hook := func(_ netip.AddrPort, c net.Conn, _ bool) net.Conn { return &recordConn{Conn: c, mu: &mu, out: &sent} }
	var logsB syncBuffer
	w := newEchoWorld(t)
	a := w.newBox("Alice", func(c *Config) { m5Config(nil)(c); c.TunnelConnHook = hook })
	b := w.newBox("Bob", m5Config(&logsB))
	inv, err := a.api.CreateInvite(context.Background(), 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.api.Accept(context.Background(), inv.Invite, 1_000_000); err != nil {
		t.Fatal(err)
	}
	a.waitConnected(30 * time.Second)
	b.waitConnected(30 * time.Second)
	ctx := context.Background()
	s1, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr(marker), Sources: &[]string{t.TempDir()}, Destinations: &[]string{"Bob"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr(marker + " all"), Sources: &[]string{t.TempDir()}, AllFriends: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	fwd := a.onlyPartner().Forwarder
	// m5Config's 300 ms liveness timeout can call the tunnel down for a
	// moment on a loaded machine (-race on CI); the forwarder then answers
	// 503. This test is about the label, so wait such a moment out.
	for _, c := range []struct{ name, path, body string }{
		{"create", "/sets/" + s1.ID + "/?create=true", ""},
		{"config", "/sets/" + s1.ID + "/config", "cfg"},
	} {
		pollUntil(t, 15*time.Second, c.name+" through the forwarder", func() bool {
			var body []byte
			if c.body != "" {
				body = []byte(c.body)
			}
			code, st := call(t, fwd, "POST", c.path, body)
			if code == 503 {
				return false
			}
			if code != 200 {
				t.Fatalf("%s: %s", c.name, st)
			}
			return true
		})
	}
	// Let status polls run both ways.
	pollUntil(t, 15*time.Second, "Alice sees the set on Bob's server", func() bool {
		for _, r := range a.onlyPartner().MyData.Repositories {
			if r.ID == s1.ID && r.Initialized {
				return true
			}
		}
		return false
	})
	time.Sleep(time.Second)
	forms := privacyForms(marker)
	mu.Lock()
	wire := string(sent)
	mu.Unlock()
	if !strings.Contains(wire, s1.ID) {
		t.Fatal("the hook recorded nothing useful (no set id on the wire)")
	}
	check := func(where, text string) {
		t.Helper()
		for _, f := range forms {
			if strings.Contains(strings.ToLower(text), strings.ToLower(f)) {
				t.Errorf("the label (as %q) appears in %s", f, where)
			}
		}
	}
	// The check itself works: Alice's own answers do show the label.
	if _, out := a.rawCall("GET", "/v1/sets", ""); !strings.Contains(out, marker) {
		t.Fatal("Alice's own set list lacks the label")
	}
	check("what Alice sent through the tunnel", wire)
	filepath.Walk(b.cfg.DataDir, func(path string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			check("Bob's file "+path, string(data))
		}
		return nil
	})
	check("Bob's logs", logsB.String())
	for _, path := range []string{"/v1/status", "/v1/partners/Alice", "/v1/events", "/v1/alerts"} {
		_, out := b.rawCall("GET", path, "")
		check("Bob's "+path, out)
	}
}

// recordConn records what is written to a connection.
type recordConn struct {
	net.Conn
	mu  *sync.Mutex
	out *[]byte
}

func (c *recordConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	*c.out = append(*c.out, p...)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

// privacyForms returns the forms a leaked label could take: as is, and
// hex, base64 (standard and URL) and percent-encoded.
func privacyForms(label string) []string {
	return []string{
		label,
		hex.EncodeToString([]byte(label)),
		base64.StdEncoding.EncodeToString([]byte(label))[:len(label)*4/3-2],
		base64.RawURLEncoding.EncodeToString([]byte(label))[:len(label)*4/3-2],
		url.QueryEscape(label),
	}
}

// TestSetCapsAgree pins the copied constants of contracts §23.5.1 to
// their sources: the ceiling of sets a friend's area serves, plus
// "default", is the most repositories a control client accepts, and the
// M7 limits agree in the same way.
func TestSetCapsAgree(t *testing.T) {
	t.Parallel()
	if storage.MaxSetsCeiling+1 != control.MaxRepositoriesCeiling {
		t.Errorf("storage.MaxSetsCeiling (%d) + default != control.MaxRepositoriesCeiling (%d)", storage.MaxSetsCeiling, control.MaxRepositoriesCeiling)
	}
	if state.MaxSetsPerFriendCeiling != storage.MaxSetsCeiling {
		t.Errorf("state.MaxSetsPerFriendCeiling (%d) != storage.MaxSetsCeiling (%d)", state.MaxSetsPerFriendCeiling, storage.MaxSetsCeiling)
	}
	if state.LegacySetsPerFriend != storage.LegacyMaxSets || storage.LegacyMaxSets+1 != control.LegacyMaxRepositories {
		t.Errorf("legacy limits disagree: state %d, storage %d, control %d", state.LegacySetsPerFriend, storage.LegacyMaxSets, control.LegacyMaxRepositories)
	}
	if control.MaxRemovals != state.MaxRemovalRecords || control.MaxRemovalID != state.MaxRemovalID {
		t.Errorf("removal bounds disagree")
	}
}

// TestAllFriendsNotCapped: the M5b rule "at most 15 all_friends sets" is
// gone (contracts §23.5.4): all_friends sets are bounded by state.MaxSets
// only, also on a box with no partner yet.
func TestAllFriendsNotCapped(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	ctx := context.Background()
	src := t.TempDir()
	for i := range state.LegacySetsPerFriend + 2 {
		if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr(fmt.Sprintf("All %d", i)), Sources: &[]string{src}, AllFriends: ptr(true)}); err != nil {
			t.Fatalf("all_friends set %d: %v", i, err)
		}
	}
	if n := len(a.status().Sets); n != state.LegacySetsPerFriend+2 {
		t.Fatalf("%d sets, want %d", n, state.LegacySetsPerFriend+2)
	}
}

// TestMaxSetsPerBox: the local API refuses a set beyond state.MaxSets
// with 409 and creates nothing (contracts §19.4.1).
func TestMaxSetsPerBox(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t)
	a := w.newBox("Alice", nil)
	ctx := context.Background()
	src := t.TempDir()
	for i := range state.MaxSets {
		if _, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr(fmt.Sprintf("Set %d", i)), Sources: &[]string{src}}); err != nil {
			t.Fatalf("set %d: %v", i, err)
		}
	}
	_, err := a.api.CreateSet(ctx, localapi.SetRequest{Label: ptr("One too many"), Sources: &[]string{src}})
	if status, code := apiCode(err); status != http.StatusConflict || code != "conflict" {
		t.Fatalf("set %d: %d %q (%v), want 409 conflict", state.MaxSets+1, status, code, err)
	}
	if n := len(a.status().Sets); n != state.MaxSets {
		t.Fatalf("%d sets after the refused one, want %d", n, state.MaxSets)
	}
}
