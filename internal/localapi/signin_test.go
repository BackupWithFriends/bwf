package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestWebSignInLinkHidden: the link's URL never shows through fmt or
// slog; only its JSON carries it (contracts §26.8.1).
func TestWebSignInLinkHidden(t *testing.T) {
	const secret = "http://127.0.0.1:8420/signin?token=SECRETSECRETSECRET"
	l := WebSignInLink{URL: secret, ExpiresAt: time.Now()}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		if got := fmt.Sprintf(verb, l); strings.Contains(got, "SECRET") || got != signInLinkHidden {
			t.Errorf("Sprintf(%s) = %q", verb, got)
		}
	}
	if got := fmt.Sprint(l, &l); strings.Contains(got, "SECRET") {
		t.Errorf("Sprint = %q", got)
	}
	if l.String() != signInLinkHidden {
		t.Errorf("String = %q", l.String())
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "link", l)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "link", l)
	if strings.Contains(buf.String(), "SECRET") || !strings.Contains(buf.String(), signInLinkHidden) {
		t.Errorf("slog: %s", buf.String())
	}
	b, _ := json.Marshal(l)
	if !strings.Contains(string(b), secret) {
		t.Errorf("JSON should carry the URL: %s", b)
	}
}

// TestClientWebSignInLink checks the path, the body and the decoding.
func TestClientWebSignInLink(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotPath, gotBody = r.Method, r.URL.Path, string(b)
		io.WriteString(w, `{"url":"http://127.0.0.1:1/signin?token=abc","expires_at":"2026-12-07T10:00:00Z"}`)
	})
	c := NewClient(fakeDaemon(t, mux))
	l, err := c.WebSignInLink(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/web/signin-link" || gotBody != "{}" {
		t.Errorf("request %s %s %q", gotMethod, gotPath, gotBody)
	}
	if l.URL != "http://127.0.0.1:1/signin?token=abc" || !l.ExpiresAt.Equal(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("decoded %#v / %s %s", l, l.URL, l.ExpiresAt)
	}
}

func TestWebPlainAddress(t *testing.T) {
	for _, tc := range []struct {
		ws   WebStatus
		want string
	}{
		{WebStatus{Scheme: "http", Addresses: []string{"127.0.0.1:8420"}, URLs: []string{"http://127.0.0.1:8420/"}}, "http://127.0.0.1:8420/"},
		{WebStatus{Addresses: []string{"[::]:8420"}, URLs: []string{"https://192.168.1.5:8420/"}}, "https://127.0.0.1:8420/"},
		{WebStatus{Scheme: "https", Addresses: []string{"0.0.0.0:8420"}}, "https://127.0.0.1:8420/"},
		{WebStatus{Scheme: "https", Addresses: []string{"[::1]:8420"}}, "https://[::1]:8420/"},
		{WebStatus{Scheme: "https", Addresses: []string{"192.168.1.5:8420"}, URLs: []string{"https://192.168.1.5:8420/"}}, "https://192.168.1.5:8420/"},
		{WebStatus{}, ""},
	} {
		if got := WebPlainAddress(tc.ws); got != tc.want {
			t.Errorf("WebPlainAddress(%v) = %q, want %q", tc.ws.Addresses, got, tc.want)
		}
	}
}
