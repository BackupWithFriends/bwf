package control

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var lcT0 = time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

// lcState holds what the test's lifecycle handlers answer and saw.
type lcState struct {
	unpairErr   error
	cancelErr   error
	resumed     bool
	identityErr error
	gotPub      []byte
	calls       []string
}

// lifecycleServer serves the three M7 endpoints with answers chosen by
// the test through the returned *lcState.
func lifecycleServer(t *testing.T) (*lcState, *httptest.Server, *Client) {
	t.Helper()
	st := &lcState{resumed: true}
	del := lcT0.Add(30 * 24 * time.Hour)
	srv := newTestServer(t, ServerConfig{
		Unpair: func(id string) (UnpairReport, error) {
			st.calls = append(st.calls, "unpair "+id)
			return UnpairReport{At: lcT0, By: UnpairByOwner, Reason: ReasonUnpaired, DeleteAt: &del}, st.unpairErr
		},
		CancelUnpair: func(id string) (bool, error) {
			st.calls = append(st.calls, "cancel "+id)
			return st.resumed, st.cancelErr
		},
		RegisterIdentity: func(id string, pub []byte) (IdentityReport, error) {
			st.calls = append(st.calls, "identity "+id)
			st.gotPub = pub
			return IdentityReport{PublicKey: pub, RegisteredAt: lcT0}, st.identityErr
		},
	})
	return st, srv, clientFor(t, srv, nil)
}

func identityKey(b byte) []byte { return bytes.Repeat([]byte{b}, IdentityKeySize) }

func TestLifecycleClientServer(t *testing.T) {
	st, _, c := lifecycleServer(t)
	ctx := context.Background()
	rep, err := c.Unpair(ctx, partnerAddr, 1)
	if err != nil || rep.By != UnpairByOwner || rep.DeleteAt == nil || !rep.At.Equal(lcT0) {
		t.Fatalf("Unpair = %+v, %v", rep, err)
	}
	resumed, err := c.CancelUnpair(ctx, partnerAddr, 1)
	if err != nil || !resumed {
		t.Fatalf("CancelUnpair = %v, %v", resumed, err)
	}
	ir, err := c.RegisterIdentity(ctx, partnerAddr, 1, identityKey(7))
	if err != nil || !bytes.Equal(ir.PublicKey, identityKey(7)) || !bytes.Equal(st.gotPub, identityKey(7)) {
		t.Fatalf("RegisterIdentity = %+v, %v", ir, err)
	}
	if got := strings.Join(st.calls, ","); got != "unpair p1,cancel p1,identity p1" {
		t.Errorf("calls %s", got)
	}

	// The 409s and the 503.
	st.cancelErr = fmt.Errorf("%w: Bob ended the pairing too", ErrCannotResume)
	if _, err := c.CancelUnpair(ctx, partnerAddr, 1); Conflict(err) != "cannot_resume" {
		t.Errorf("cancel refused: %v", err)
	}
	st.identityErr = ErrIdentityConflict
	if _, err := c.RegisterIdentity(ctx, partnerAddr, 1, identityKey(8)); Conflict(err) != "identity_conflict" {
		t.Errorf("identity conflict: %v", err)
	}
	st.identityErr = ErrUnpaired
	if _, err := c.RegisterIdentity(ctx, partnerAddr, 1, identityKey(8)); Conflict(err) != "unpaired" {
		t.Errorf("identity unpaired: %v", err)
	}
	st.unpairErr = errors.New("disk full")
	var re *ResponseError
	if _, err := c.Unpair(ctx, partnerAddr, 1); !errors.As(err, &re) || re.Status != 503 || Unsupported(err) {
		t.Errorf("unpair 503: %v", err)
	}
	// The client refuses a key that cannot be an identity.
	for _, k := range [][]byte{nil, identityKey(0), identityKey(1)[:31]} {
		if _, err := c.RegisterIdentity(ctx, partnerAddr, 1, k); err == nil {
			t.Errorf("RegisterIdentity(%x) sent", k)
		}
	}
}

// TestLifecycleServerErrors: each refused request.
func TestLifecycleServerErrors(t *testing.T) {
	_, srv, _ := lifecycleServer(t)
	zero := `{"public_key":"` + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" + `"}`
	cases := []struct {
		name, method, path, body string
		status                   int
		code                     string
	}{
		{"unpair GET", "GET", "/v1/unpair", "", 405, "method_not_allowed"},
		{"unpair not an object", "POST", "/v1/unpair", `[]`, 400, "bad_request"},
		{"unpair empty", "POST", "/v1/unpair", ``, 400, "bad_request"},
		{"unpair too large", "POST", "/v1/unpair", `{"x":"` + strings.Repeat("x", 5000) + `"}`, 413, "too_large"},
		{"cancel GET", "GET", "/v1/unpair/cancel", "", 405, "method_not_allowed"},
		{"cancel malformed", "POST", "/v1/unpair/cancel", `{`, 400, "bad_request"},
		{"identity short", "POST", "/v1/recovery-identity", `{"public_key":"AAEC"}`, 400, "bad_request"},
		{"identity zero", "POST", "/v1/recovery-identity", zero, 400, "bad_request"},
		{"identity missing", "POST", "/v1/recovery-identity", `{}`, 400, "bad_request"},
		{"identity not base64", "POST", "/v1/recovery-identity", `{"public_key":"!!"}`, 400, "bad_request"},
	}
	for _, tc := range cases {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.status || !strings.Contains(string(body), `"error":"`+tc.code+`"`) {
			t.Errorf("%s: got %d %s, want %d %s", tc.name, resp.StatusCode, body, tc.status, tc.code)
		}
	}
	// Unknown fields are ignored.
	resp, err := http.Post(srv.URL+"/v1/unpair", "application/json", strings.NewReader(`{"future":1}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"by":"owner"`) {
		t.Errorf("unpair with unknown field: %d %s", resp.StatusCode, body)
	}
}

// TestLifecycleOlderBox: a box without the lifecycle handlers answers 501
// for unpair (as since M2) and 404 for the other two; the client reports
// both as Unsupported.
func TestLifecycleOlderBox(t *testing.T) {
	srv := newTestServer(t, ServerConfig{})
	c := clientFor(t, srv, nil)
	ctx := context.Background()
	_, err := c.Unpair(ctx, partnerAddr, 1)
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != 501 || !Unsupported(err) {
		t.Errorf("unpair: %v", err)
	}
	if _, err := c.CancelUnpair(ctx, partnerAddr, 1); !errors.As(err, &re) || re.Status != 404 || re.Code != "unknown_api" || !Unsupported(err) {
		t.Errorf("cancel: %v", err)
	}
	if _, err := c.RegisterIdentity(ctx, partnerAddr, 1, identityKey(3)); !Unsupported(err) {
		t.Errorf("identity: %v", err)
	}
	if Unsupported(errors.New("dial: timeout")) || Unsupported(nil) {
		t.Error("a transport error is not an answer")
	}
}

// TestLifecycleClientRefusesBadAnswers: an unknown by or reason, a
// missing unpair, a key that is not 32 bytes.
func TestLifecycleClientRefusesBadAnswers(t *testing.T) {
	answer := ""
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := clientFor(t, srv, nil)
	ctx := context.Background()
	for _, a := range []string{
		`{"unpair":{"at":"2027-01-01T10:00:00Z","by":"thief","reason":"unpaired"}}`,
		`{"unpair":{"at":"2027-01-01T10:00:00Z","by":"owner","reason":"bored"}}`,
		`{}`,
		`not json`,
	} {
		answer = a
		if _, err := c.Unpair(ctx, partnerAddr, 1); err == nil {
			t.Errorf("Unpair accepted %s", a)
		}
	}
	answer = `{"public_key":"AAEC","registered_at":"2027-01-01T10:00:00Z"}`
	if _, err := c.RegisterIdentity(ctx, partnerAddr, 1, identityKey(3)); err == nil {
		t.Error("RegisterIdentity accepted a short key")
	}
	// A status answer with a bad unpair or identity is refused too.
	for _, a := range []string{
		`{"repositories":[],"lifecycle":1,"unpair":{"at":"2027-01-01T10:00:00Z","by":"x","reason":"unpaired"}}`,
		`{"repositories":[],"lifecycle":1,"recovery_identity":{"public_key":"AAEC","registered_at":"2027-01-01T10:00:00Z"}}`,
	} {
		answer = a
		if _, err := c.Status(ctx, partnerAddr, 1); err == nil {
			t.Errorf("Status accepted %s", a)
		}
	}
	answer = `{"repositories":[],"lifecycle":1,"unpair":{"at":"2027-01-01T10:00:00Z","by":"storer","reason":"replaced",` +
		`"delete_at":null,"deleted":true,"frozen":false,"waiting_approval":false},` +
		`"recovery_identity":{"public_key":"` + "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=" + `","registered_at":"2027-01-01T10:00:00Z"}}`
	sr, err := c.Status(ctx, partnerAddr, 1)
	if err != nil || sr.Lifecycle != Lifecycle || sr.Unpair == nil || !sr.Unpair.Deleted || sr.Unpair.DeleteAt != nil ||
		sr.RecoveryIdentity == nil || !bytes.Equal(sr.RecoveryIdentity.PublicKey, identityKey(7)) {
		t.Errorf("Status = %+v, %v", sr, err)
	}
}
