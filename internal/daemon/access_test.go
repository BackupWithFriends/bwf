package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// registeredRoutes lists every pattern apiRoutes registers.
func registeredRoutes() []string {
	var out []string
	(&Daemon{}).apiRoutes(func(p string, _ func(http.ResponseWriter, *http.Request) (any, error)) {
		out = append(out, p)
	})
	return out
}

// TestAPITiersComplete: every route registered on the local API has a
// tier in apiTiers, every entry of apiTiers is a registered route, and
// the status routes are exactly the two the tray polls (contracts
// §35.4). A new route fails here until its tier is chosen.
func TestAPITiersComplete(t *testing.T) {
	t.Parallel()
	routes := registeredRoutes()
	if len(routes) < 80 {
		t.Fatalf("only %d routes listed", len(routes))
	}
	for _, p := range routes {
		if _, ok := apiTiers[p]; !ok {
			t.Errorf("route %q has no tier in apiTiers (contracts §35.4): choose tierAdmin or tierStatus", p)
		}
	}
	var status []string
	for p, tier := range apiTiers {
		if !slices.Contains(routes, p) {
			t.Errorf("apiTiers names %q, which is not a registered route", p)
		}
		if tier == tierStatus {
			status = append(status, p)
		}
	}
	slices.Sort(status)
	if want := []string{"GET /v1/alerts", "GET /v1/status"}; !slices.Equal(status, want) {
		t.Errorf("status routes %v, want %v", status, want)
	}
}

// pathParam matches a pattern's wildcard.
var pathParam = regexp.MustCompile(`\{[a-z_]+\}`)

// TestAPITiersRefuse: in a system install a caller who is not an
// administrator (or whose identity is unknown) gets 403 admin_only on
// every route but the two status routes, before any handler runs, the
// other role's routes and unknown paths included.
func TestAPITiersRefuse(t *testing.T) {
	t.Parallel()
	d := &Daemon{cfg: Config{SystemInstall: true}, log: slog.New(slog.DiscardHandler)}
	h := d.roleGate(d.apiHandler())
	routes := append(registeredRoutes(), "GET /v1/no-such-route", "POST /v1/status/x")
	for _, ctxVal := range []any{nil, false} {
		for _, p := range routes {
			if apiTiers[p] == tierStatus {
				continue
			}
			method, path, _ := strings.Cut(p, " ")
			req := httptest.NewRequest(method, pathParam.ReplaceAllString(path, "x"), strings.NewReader("{}"))
			if ctxVal != nil {
				req = req.WithContext(context.WithValue(req.Context(), callerAdminKey{}, ctxVal))
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var body localapi.ErrorBody
			json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != http.StatusForbidden || body.Error != localapi.CodeAdminOnly || body.Message != localapi.AdminOnlyText {
				t.Errorf("%s (identity %v): %d %s", p, ctxVal, rec.Code, rec.Body)
			}
		}
	}
}

// TestRedactForStatus: every repo_url of a status answer is emptied for
// a caller limited to the status routes.
func TestRedactForStatus(t *testing.T) {
	t.Parallel()
	url := "rest:http://bwf:secret@127.0.0.1:8431/"
	s := localapi.Status{Partners: []localapi.Partner{{
		Name: "Bob", RepoURL: url,
		MyData:    localapi.DataView{Repositories: []localapi.RepoStatus{{ID: "default", RepoURL: url}, {ID: "s1", RepoURL: url + "sets/s1/"}}},
		TheirData: localapi.DataView{Repositories: []localapi.RepoStatus{{ID: "default", RepoURL: url}}},
	}}}
	b, _ := json.Marshal(redactForStatus(s))
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "rest:") || !strings.Contains(string(b), "Bob") {
		t.Errorf("redacted: %s", b)
	}
	// Other answers pass unchanged.
	if v := redactForStatus(localapi.AlertList{Pending: 3}); v.(localapi.AlertList).Pending != 3 {
		t.Errorf("alerts changed: %+v", v)
	}
}

// TestSystemInstallTiers runs a box as a system install with an
// injected caller check: an administrator uses every route; another
// caller gets status and alerts and 403 admin_only elsewhere, decided
// once per connection.
func TestSystemInstallTiers(t *testing.T) {
	t.Parallel()
	var admin atomic.Bool
	admin.Store(true) // newBox changes settings
	var checks atomic.Int32
	w := newTestWorld(t)
	b := w.newBox("Alice", func(c *Config) {
		c.SystemInstall = true
		c.PeerAdmin = func(net.Conn) bool { checks.Add(1); return admin.Load() }
	})
	ctx := context.Background()

	admin.Store(false)
	user := localapi.NewClient(b.cfg.SocketPath)
	if _, err := user.Status(ctx); err != nil {
		t.Fatalf("status as a standard user: %v", err)
	}
	if _, err := user.Alerts(ctx); err != nil {
		t.Fatalf("alerts as a standard user: %v", err)
	}
	for name, call := range map[string]func() error{
		"settings": func() error { _, err := user.Settings(ctx); return err },
		"web":      func() error { _, err := user.Web(ctx); return err },
		"device":   func() error { _, err := user.DeviceSelf(ctx); return err }, // the other role's: 403, not 409
		"shutdown": func() error { _, err := user.Shutdown(ctx); return err },
		"role":     func() error { _, err := user.SetRole(ctx, "device"); return err },
	} {
		var ae *localapi.APIError
		if err := call(); !errors.As(err, &ae) || ae.Status != 403 || ae.Code != localapi.CodeAdminOnly || ae.Message != localapi.AdminOnlyText {
			t.Errorf("%s as a standard user: %v", name, err)
		}
	}
	// The decision is the connection's: a change of the check's answer
	// does not reach an open connection.
	before := checks.Load()
	admin.Store(true)
	if _, err := user.Settings(ctx); err == nil {
		t.Error("an open connection changed its tier")
	}
	if checks.Load() != before {
		t.Errorf("the caller was checked again on an open connection")
	}

	adm := localapi.NewClient(b.cfg.SocketPath)
	if _, err := adm.Settings(ctx); err != nil {
		t.Errorf("settings as an administrator: %v", err)
	}
	var ae *localapi.APIError
	if _, err := adm.DeviceSelf(ctx); !errors.As(err, &ae) || ae.Code != localapi.CodeWrongRole {
		t.Errorf("the other role's route as an administrator: %v", err)
	}
}
