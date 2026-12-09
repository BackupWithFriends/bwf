package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	devAddr      = netip.MustParseAddr("fd00::d")
	partnerAddr2 = netip.MustParseAddr("fd00::e")
)

const (
	devID          = "0123456789abcdef0123456789abcdef"
	setID          = "fedcba9876543210fedcba9876543210"
	sessID         = "11111111111111111111111111111111"
	snapHex        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	secretPassword = "correct horse battery staple set password"
)

// fakeBox is a set of device handlers recording what they were given.
type fakeBox struct {
	mu       sync.Mutex
	sessErr  error
	ended    []DeviceSessionEnd
	helloDev string
	renewErr error
}

func (f *fakeBox) config(cfg *ServerConfig) {
	cfg.DeviceConfig = func(id string) (DeviceConfig, error) {
		return DeviceConfig{DeviceID: id, Name: "laptop-a", BoxName: "Server A", SetID: setID, BackupOldDays: 7}, nil
	}
	cfg.DeviceStatus = func(id string) (DeviceStatus, error) {
		return DeviceStatus{SetID: setID, Snapshots: 3, SizeBytes: 100}, nil
	}
	cfg.DeviceSession = func(id string, req DeviceSessionRequest) (DeviceSession, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sessErr != nil {
			return DeviceSession{}, f.sessErr
		}
		return DeviceSession{ID: sessID, Kind: req.Kind, Password: secretPassword, Label: "laptop-a", SetID: setID,
			ExpiresAt: time.Now().Add(10 * time.Minute).UTC(), RenewS: 120}, nil
	}
	cfg.DeviceRenew = func(id, sid string) (DeviceRenewal, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.renewErr != nil {
			return DeviceRenewal{}, f.renewErr
		}
		return DeviceRenewal{ExpiresAt: time.Now().Add(10 * time.Minute)}, nil
	}
	cfg.DeviceEnd = func(id, sid string, e DeviceSessionEnd) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if sid != sessID {
			return ErrSessionNotFound
		}
		f.ended = append(f.ended, e)
		return nil
	}
	cfg.OnDeviceHello = func(id string, req HelloRequest, agreed int) {
		f.mu.Lock()
		f.helloDev = id
		f.mu.Unlock()
	}
}

// deviceServer serves a box whose every caller is the device devID.
func deviceServer(t *testing.T, f *fakeBox, logBuf *bytes.Buffer) *httptest.Server {
	cfg := ServerConfig{
		Identify:       func(netip.Addr) (string, bool) { return "", false },
		IdentifyDevice: func(netip.Addr) (string, bool) { return devID, true },
		OnHello:        func(string, HelloRequest, int) { t.Error("OnHello called for a client") },
	}
	if logBuf != nil {
		cfg.Logger = slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	f.config(&cfg)
	return newTestServer(t, cfg)
}

func TestDeviceRoutes(t *testing.T) {
	f := &fakeBox{}
	var logBuf bytes.Buffer
	srv := deviceServer(t, f, &logBuf)
	c := clientFor(t, srv, nil)
	ctx := context.Background()

	if _, err := c.Hello(ctx, devAddr); err != nil {
		t.Fatal(err)
	}
	if f.helloDev != devID {
		t.Fatalf("OnDeviceHello got %q", f.helloDev)
	}
	cfg, err := c.DeviceConfig(ctx, devAddr)
	if err != nil || cfg.DeviceID != devID || cfg.BackupOldDays != 7 {
		t.Fatalf("config %+v %v", cfg, err)
	}
	st, err := c.DeviceStatus(ctx, devAddr)
	if err != nil || st.Snapshots != 3 || st.Copies == nil || st.Warnings == nil {
		t.Fatalf("status %+v %v", st, err)
	}
	sess, err := c.DeviceSession(ctx, devAddr, DeviceSessionRequest{Kind: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Password.Reveal() != secretPassword || sess.ID != sessID || sess.RenewS != 120 {
		t.Fatalf("session %+v", sess)
	}
	if _, err := c.DeviceRenew(ctx, devAddr, sessID); err != nil {
		t.Fatal(err)
	}
	end := DeviceSessionEnd{Result: "ok", Snapshot: snapHex, StartedAt: time.Now(), FilesNew: 3,
		Error: "line\x1b[31m one‮\nrest" + string([]byte{0xff}) + strings.Repeat("x", 3000)}
	if err := c.DeviceEnd(ctx, devAddr, sessID, end); err != nil {
		t.Fatal(err)
	}
	got := f.ended[0]
	if len(got.Error) > MaxDeviceText || strings.ContainsAny(got.Error, "\x1b‮\n\xff") || !strings.HasPrefix(got.Error, "line[31m one rest") {
		t.Fatalf("error not sanitized: %q", got.Error[:40])
	}
	// An unknown session: 404 not_found.
	if err := c.DeviceEnd(ctx, devAddr, "22222222222222222222222222222222", end); err == nil || Answered(err) && !strings.Contains(err.Error(), "not_found") {
		t.Fatalf("unknown session end: %v", err)
	}
	f.renewErr = ErrSessionNotFound
	if _, err := c.DeviceRenew(ctx, devAddr, sessID); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expired renew: %v", err)
	}
	// Busy, paused, unavailable.
	f.sessErr = &BusyError{RetryAfter: 90 * time.Second, Reason: "the server is tidying this computer's backups (retention)"}
	_, err = c.DeviceSession(ctx, devAddr, DeviceSessionRequest{Kind: "backup"})
	if DeviceRetryAfter(err) != 90*time.Second {
		t.Fatalf("busy: %v %v", err, DeviceRetryAfter(err))
	}
	f.sessErr = ErrDevicePaused
	_, err = c.DeviceSession(ctx, devAddr, DeviceSessionRequest{Kind: "read"})
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != 409 || re.Code != "paused" {
		t.Fatalf("paused: %v", err)
	}
	f.sessErr = ErrDeviceUnavailable
	_, err = c.DeviceSession(ctx, devAddr, DeviceSessionRequest{Kind: "read"})
	if !errors.As(err, &re) || re.Status != 503 {
		t.Fatalf("unavailable: %v", err)
	}
	// The password never reaches a log line.
	if strings.Contains(logBuf.String(), secretPassword) {
		t.Fatal("password logged")
	}
}

func TestDeviceRequestChecks(t *testing.T) {
	srv := deviceServer(t, &fakeBox{}, nil)
	post := func(path, body string) (int, string) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var eb errorBody
		json.NewDecoder(resp.Body).Decode(&eb)
		return resp.StatusCode, eb.Error
	}
	cases := []struct {
		path, body string
		code       int
	}{
		{"/v1/device/session", `{"kind":"delete"}`, 400},
		{"/v1/device/session", `[]`, 400},
		{"/v1/device/session", `{"kind":"backup","pad":"` + strings.Repeat("a", 9000) + `"}`, 413},
		{"/v1/device/session/" + sessID + "/end", `{"result":"ok","snapshot":"ABC"}`, 400},
		{"/v1/device/session/" + sessID + "/end", `{"result":"bad"}`, 400},
		{"/v1/device/session/" + sessID + "/end", `{"result":"ok","files_new":-1}`, 400},
		{"/v1/device/session/" + sessID + "/end", `{"result":"cancelled"}`, 204},
		{"/v1/device/session/../end", `{}`, 404},
		{"/v1/device/session/" + sessID + "/delete", `{}`, 404},
		{"/v1/device/nothing", `{}`, 404},
	}
	for _, c := range cases {
		if code, _ := post(c.path, c.body); code != c.code {
			t.Errorf("%s %s: %d, want %d", c.path, c.body[:min(len(c.body), 40)], code, c.code)
		}
	}
	resp, _ := http.Get(srv.URL + "/v1/device/session")
	if resp.StatusCode != 405 {
		t.Fatalf("GET session: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestDevicePartnerSeparation: partner routes answer a device 403
// unknown_peer, device routes answer a partner the same, and an address
// that is neither gets 403 everywhere.
func TestDevicePartnerSeparation(t *testing.T) {
	f := &fakeBox{}
	cfg := ServerConfig{
		Identify: func(a netip.Addr) (string, bool) { return "p1", a == partnerAddr2 },
		IdentifyDevice: func(a netip.Addr) (string, bool) {
			return devID, a == devAddr
		},
		Status:           func(string, int) (StatusResponse, error) { return StatusResponse{}, nil },
		Unpair:           func(string) (UnpairReport, error) { t.Error("client unpaired"); return UnpairReport{}, nil },
		Hold:             func(string, HoldRequest) (HoldReport, error) { t.Error("client hold"); return HoldReport{}, nil },
		Removal:          func(string, RemovalNotice) error { t.Error("client removal"); return nil },
		RegisterIdentity: func(string, []byte) (IdentityReport, error) { t.Error("client identity"); return IdentityReport{}, nil },
	}
	f.config(&cfg)
	h := NewServer(cfg)
	do := func(src netip.Addr, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = netip.AddrPortFrom(src, 4000).String()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var eb errorBody
		json.Unmarshal(w.Body.Bytes(), &eb)
		return w.Code, eb.Error
	}
	partnerRoutes := []struct{ m, p string }{
		{"GET", "/v1/status"}, {"POST", "/v1/hold"}, {"POST", "/v1/hold/put-back"}, {"POST", "/v1/unpair"},
		{"POST", "/v1/unpair/cancel"}, {"POST", "/v1/recovery-identity"}, {"POST", "/v1/removal"},
	}
	for _, r := range partnerRoutes {
		if code, e := do(devAddr, r.m, r.p, "{}"); code != 403 || e != "unknown_peer" {
			t.Errorf("client %s %s: %d %s", r.m, r.p, code, e)
		}
	}
	deviceRoutes := []struct{ m, p string }{
		{"GET", "/v1/device/config"}, {"GET", "/v1/device/status"}, {"POST", "/v1/device/session"},
		{"POST", "/v1/device/session/" + sessID + "/renew"}, {"POST", "/v1/device/session/" + sessID + "/end"},
	}
	for _, r := range deviceRoutes {
		if code, e := do(partnerAddr2, r.m, r.p, `{"kind":"backup","result":"ok"}`); code != 403 || e != "unknown_peer" {
			t.Errorf("friend %s %s: %d %s", r.m, r.p, code, e)
		}
		if code, e := do(netip.MustParseAddr("fd00::99"), r.m, r.p, `{}`); code != 403 || e != "unknown_peer" {
			t.Errorf("stranger %s %s: %d %s", r.m, r.p, code, e)
		}
	}
	if code, _ := do(devAddr, "GET", "/v1/device/config", ""); code != 200 {
		t.Fatalf("client config: %d", code)
	}
	if code, _ := do(partnerAddr2, "GET", "/v1/status", ""); code != 200 {
		t.Fatalf("friend status: %d", code)
	}
}

// TestDeviceUnsupportedBox: a box without device support (IdentifyDevice
// nil, or the handlers nil as daemon.Config.OldBoxWire sets them) answers
// 404 unknown_api, which the client reports as DeviceUnsupported.
func TestDeviceUnsupportedBox(t *testing.T) {
	srv := newTestServer(t, ServerConfig{Identify: func(netip.Addr) (string, bool) { return "", false }})
	c := clientFor(t, srv, nil)
	_, err := c.DeviceConfig(context.Background(), devAddr)
	if !DeviceUnsupported(err) {
		t.Fatalf("nil IdentifyDevice: %v", err)
	}
	srv2 := newTestServer(t, ServerConfig{
		Identify:       func(netip.Addr) (string, bool) { return "", false },
		IdentifyDevice: func(netip.Addr) (string, bool) { return devID, true },
	})
	c2 := clientFor(t, srv2, nil)
	if _, err := c2.Hello(context.Background(), devAddr); err != nil {
		t.Fatalf("hello on an old-wire server: %v", err)
	}
	if _, err := c2.DeviceSession(context.Background(), devAddr, DeviceSessionRequest{Kind: "backup"}); !DeviceUnsupported(err) {
		t.Fatalf("nil handlers: %v", err)
	}
}

func TestSecretStringRedacted(t *testing.T) {
	s := SecretString(secretPassword)
	for _, out := range []string{fmt.Sprint(s), fmt.Sprintf("%v %s %q %#v %+v", s, s, s, s, s), s.String()} {
		if strings.Contains(out, secretPassword) {
			t.Fatalf("leak: %s", out)
		}
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "pw", s, "sess", DeviceSession{Password: s})
	if strings.Contains(buf.String(), secretPassword) {
		t.Fatalf("slog leak: %s", buf.String())
	}
	b, _ := json.Marshal(struct{ P SecretString }{s})
	if strings.Contains(string(b), secretPassword) {
		t.Fatal("json leak outside DeviceSession")
	}
	b, _ = json.Marshal(DeviceSession{Password: s})
	if !strings.Contains(string(b), secretPassword) {
		t.Fatal("DeviceSession does not carry the password")
	}
	if strings.Contains(fmt.Sprintf("%+v", DeviceSession{Password: s}), secretPassword) {
		t.Fatal("printing a session leaks")
	}
}

// TestSecretStringOnlyInDeviceSession: no other exported type of this
// package holds a SecretString (only DeviceSession's MarshalJSON writes
// one).
func TestSecretStringOnlyInDeviceSession(t *testing.T) {
	types := []any{HelloRequest{}, HelloResponse{}, StatusResponse{}, RepoStatus{}, HoldRequest{}, HoldReport{},
		UnpairReport{}, IdentityReport{}, RemovalNotice{}, PutBackResult{}, DeviceConfig{}, DeviceStatus{}, DeviceCopy{},
		DeviceSessionRequest{}, DeviceRenewal{}, DeviceSessionEnd{}}
	sec := reflect.TypeOf(SecretString(""))
	var walk func(reflect.Type, string)
	seen := map[reflect.Type]bool{}
	walk = func(t reflect.Type, path string) {
		if seen[t] {
			return
		}
		seen[t] = true
		if t == sec {
			panic(path)
		}
		switch t.Kind() {
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				walk(t.Field(i).Type, path+"."+t.Field(i).Name)
			}
		case reflect.Slice, reflect.Array, reflect.Pointer, reflect.Map:
			walk(t.Elem(), path+"[]")
		}
	}
	for _, v := range types {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("SecretString in %v", p)
				}
			}()
			walk(reflect.TypeOf(v), reflect.TypeOf(v).Name())
		}()
	}
}
